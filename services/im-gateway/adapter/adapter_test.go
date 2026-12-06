package adapter

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

func feishuReq(body string, secret string, ts int64) *http.Request {
	nonce := "n1"
	sig := sha256Hex(strconv.FormatInt(ts, 10) + nonce + secret + body)
	r := httptest.NewRequest(http.MethodPost, "/im/v1/webhook/feishu/w1", strings.NewReader(body))
	r.Header.Set("X-Lark-Request-Timestamp", strconv.FormatInt(ts, 10))
	r.Header.Set("X-Lark-Request-Nonce", nonce)
	r.Header.Set("X-Lark-Signature", sig)
	return r
}

func TestFeishuVerifyAndParse(t *testing.T) {
	body := `{"header":{"event_id":"ev1","event_type":"im.message.receive_v1","tenant_key":"tk"},
"event":{"sender":{"sender_id":{"open_id":"ou_1"}},"message":{"chat_id":"oc_1","message_id":"om_1","message_type":"text","content":"{\"text\":\"你好\"}"}}}`
	ch := ChannelConfig{Provider: "feishu", Credentials: map[string]string{"encrypt_key": "k"}}
	now := time.Now().Unix()
	ev, err := Feishu{}.VerifyAndParse(feishuReq(body, "k", now), []byte(body), ch)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if ev.Kind != "message" || ev.Text != "你好" || ev.ChatID != "oc_1" || ev.UserID != "ou_1" {
		t.Fatalf("parse: %+v", ev)
	}
	// 负例：签名错误。
	if _, err := (Feishu{}).VerifyAndParse(feishuReq(body, "wrong", now), []byte(body), ch); err == nil {
		t.Fatal("want signature error")
	}
	// 负例：时间窗。
	if _, err := (Feishu{}).VerifyAndParse(feishuReq(body, "k", now-301), []byte(body), ch); err == nil {
		t.Fatal("want timestamp window error")
	}
}

func TestFeishuChallenge(t *testing.T) {
	body := `{"type":"url_verification","challenge":"abc123","token":"t"}`
	ch := ChannelConfig{Credentials: map[string]string{"verification_token": "k"}}
	ev, err := Feishu{}.VerifyAndParse(feishuReq(body, "k", time.Now().Unix()), []byte(body), ch)
	if err != nil || ev.Challenge != "abc123" {
		t.Fatalf("challenge: %v %+v", err, ev)
	}
}

func TestDingTalkVerifyAndParse(t *testing.T) {
	secret := "s3cret"
	ts := time.Now().UnixMilli()
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(strconv.FormatInt(ts, 10) + "\n" + secret))
	sign := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	body := `{"msgId":"m1","senderStaffId":"u1","conversationId":"c1","text":{"content":" 建个单 "}}`
	q := url.Values{"timestamp": {strconv.FormatInt(ts, 10)}, "sign": {sign}}
	r := httptest.NewRequest(http.MethodPost, "/im/v1/webhook/dingtalk/w1?"+q.Encode(), strings.NewReader(body))
	ch := ChannelConfig{Credentials: map[string]string{"app_secret": secret}}
	ev, err := DingTalk{}.VerifyAndParse(r, []byte(body), ch)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if ev.Text != "建个单" || ev.ChatID != "c1" {
		t.Fatalf("parse: %+v", ev)
	}
	// 负例。
	q.Set("sign", "bad")
	r2 := httptest.NewRequest(http.MethodPost, "/im/v1/webhook/dingtalk/w1?"+q.Encode(), strings.NewReader(body))
	if _, err := (DingTalk{}).VerifyAndParse(r2, []byte(body), ch); err == nil {
		t.Fatal("want signature error")
	}
}

func TestWebhookVerifyAndParse(t *testing.T) {
	secret := "whsec"
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	body := `{"event_id":"e1","user_id":"u1","chat_id":"c1","thread_id":"t1","text":"hi"}`
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(ts + "." + body))
	r := httptest.NewRequest(http.MethodPost, "/im/v1/webhook/webhook/w1", strings.NewReader(body))
	r.Header.Set("X-StaffBot-Timestamp", ts)
	r.Header.Set("X-StaffBot-Signature", hex.EncodeToString(mac.Sum(nil)))
	ev, err := Webhook{}.VerifyAndParse(r, []byte(body), ChannelConfig{Credentials: map[string]string{"signing_secret": secret}})
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if ev.ThreadID != "t1" || ev.Text != "hi" {
		t.Fatalf("parse: %+v", ev)
	}
}

func TestCapabilitiesDeclareThreadGap(t *testing.T) {
	if (DingTalk{}).Capabilities().Thread {
		t.Fatal("钉钉必须声明不支持 thread，才能触发网关降级")
	}
	if !(Webhook{}).Capabilities().Thread {
		t.Fatal("webhook 支持 thread")
	}
	_ = context.Background()
}

// W2.5：适配器必须归一化群聊与 @ 标记，网关流水线才能按平台无关规则分支。
func TestWebhookParseAnnotatesGroupAndMention(t *testing.T) {
	secret := "whsec"
	mk := func(chatID, text string) *InboundEvent {
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		body := `{"event_id":"e-` + chatID + `","user_id":"u1","chat_id":"` + chatID + `","text":"` + text + `"}`
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(ts + "." + body))
		r := httptest.NewRequest(http.MethodPost, "/im/v1/webhook/webhook/w1", strings.NewReader(body))
		r.Header.Set("X-StaffBot-Timestamp", ts)
		r.Header.Set("X-StaffBot-Signature", hex.EncodeToString(mac.Sum(nil)))
		ev, err := (Webhook{}).VerifyAndParse(r, []byte(body), ChannelConfig{Credentials: map[string]string{"signing_secret": secret}})
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		return ev
	}

	if ev := mk("group:g1", "@bot 帮我查温度"); ev.ChatType != "group" || !ev.Mentioned {
		t.Fatalf("群聊 @ 未标注: %+v", ev)
	}
	if ev := mk("/help", "x"); ev.ChatType != "" { // 私聊不加群聊标记
		t.Fatalf("私聊不应标记 group: %+v", ev)
	}
	if ev := mk("c1", "普通提问"); ev.ChatType != "" || ev.Mentioned {
		t.Fatalf("普通私聊被误标: %+v", ev)
	}
}
