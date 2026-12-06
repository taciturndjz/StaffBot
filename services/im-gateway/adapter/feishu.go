package adapter

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const window = 5 * time.Minute

func hmacHex(secret string, payload []byte) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write(payload)
	return hex.EncodeToString(m.Sum(nil))
}

func doJSON(ctx context.Context, method, url string, body any, bearer string) ([]byte, error) {
	raw, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := (&http.Client{Timeout: 8 * time.Second}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusTooManyRequests {
		retryAfter := 500 * time.Millisecond
		if sec, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); err == nil && sec > 0 {
			retryAfter = time.Duration(sec) * time.Second
		}
		return out, &RateLimitError{RetryAfter: retryAfter, Err: fmt.Errorf("send: http 429")}
	}
	if resp.StatusCode >= 300 {
		return out, fmt.Errorf("send: http %d", resp.StatusCode)
	}
	return out, nil
}

func postJSON(ctx context.Context, url string, body any) ([]byte, error) {
	return doJSON(ctx, http.MethodPost, url, body, "")
}

// ---------- Feishu ----------

type Feishu struct{ HTTP *http.Client }

func (Feishu) Provider() string { return "feishu" }
func (Feishu) Capabilities() Capabilities {
	return Capabilities{Thread: true, Cards: true, CardPatch: true, Buttons: true, Quote: true}
}

type feishuPayload struct {
	Type      string `json:"type"`
	Challenge string `json:"challenge"`
	Token     string `json:"token"`
	Header    struct {
		EventID   string `json:"event_id"`
		EventType string `json:"event_type"`
		TenantKey string `json:"tenant_key"`
	} `json:"header"`
	Event struct {
		Sender struct {
			SenderID struct {
				OpenID string `json:"open_id"`
			} `json:"sender_id"`
		} `json:"sender"`
		Message struct {
			ChatID      string `json:"chat_id"`
			MessageID   string `json:"message_id"`
			MessageType string `json:"message_type"`
			Content     string `json:"content"`
			ThreadID    string `json:"thread_id"`
		} `json:"message"`
	} `json:"event"`
	Action struct {
		Value  map[string]string `json:"value"`
		OpenID string            `json:"open_id"`
	} `json:"action"`
}

func (f Feishu) VerifyAndParse(r *http.Request, body []byte, ch ChannelConfig) (*InboundEvent, error) {
	ts := r.Header.Get("X-Lark-Request-Timestamp")
	nonce := r.Header.Get("X-Lark-Request-Nonce")
	sig := r.Header.Get("X-Lark-Signature")
	if sig == "" {
		sig = r.Header.Get("X-Feishu-Signature")
	}
	secret := firstNonEmpty(ch.Credentials["encrypt_key"], ch.Credentials["verification_token"])
	if secret == "" {
		return nil, errors.New("feishu: 渠道缺少 encrypt_key/verification_token")
	}
	if sig == "" || ts == "" {
		return nil, errors.New("feishu: 缺少签名头")
	}
	sec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return nil, errors.New("feishu: 时间戳非法")
	}
	if d := time.Since(time.Unix(sec, 0)); d > window || d < -window {
		return nil, fmt.Errorf("feishu: 时间窗超出 ±5min (%s)", d)
	}
	expect := sha256Hex(ts + nonce + secret + string(body))
	if !hmac.Equal([]byte(expect), []byte(strings.ToLower(sig))) {
		return nil, errors.New("feishu: 签名不匹配")
	}
	var p feishuPayload
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, fmt.Errorf("feishu: body 解析失败: %w", err)
	}
	if p.Type == "url_verification" || p.Challenge != "" {
		return &InboundEvent{Kind: "challenge", Challenge: p.Challenge, ProviderEventID: "challenge:" + ts}, nil
	}
	if p.Header.EventType == "im.message.receive_v1" {
		var content struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal([]byte(p.Event.Message.Content), &content)
		return annotateChat(&InboundEvent{
			ProviderEventID: p.Header.EventID, Kind: "message", ProviderTenantID: p.Header.TenantKey,
			UserID: p.Event.Sender.SenderID.OpenID, ChatID: p.Event.Message.ChatID,
			ThreadID: p.Event.Message.ThreadID, Text: strings.TrimSpace(content.Text),
		}), nil
	}
	if p.Action.Value != nil || p.Action.OpenID != "" {
		return &InboundEvent{
			ProviderEventID: "act:" + p.Action.Value["run_id"] + ":" + p.Action.Value["task_id"] + ":" + p.Action.Value["decision"],
			Kind:            "action", UserID: p.Action.OpenID,
			Action: &Action{RunID: p.Action.Value["run_id"], TaskID: p.Action.Value["task_id"], Decision: p.Action.Value["decision"]},
		}, nil
	}
	return &InboundEvent{ProviderEventID: "unknown:" + ts, Kind: "unknown"}, nil
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func (f Feishu) RenderAndSend(ctx context.Context, ch ChannelConfig, msg OutboundMsg) (MessageRef, error) {
	url := ch.Credentials["reply_url"]
	if url == "" && ch.Credentials["app_id"] != "" {
		token, err := f.tenantToken(ctx, ch.Credentials)
		if err != nil {
			return MessageRef{}, err
		}
		receiveIDType := "chat_id"
		if msg.ReceiveIDType != "" {
			receiveIDType = msg.ReceiveIDType
		}
		url = "https://open.feishu.cn/open-apis/im/v1/messages?receive_id_type=" + receiveIDType
		body := map[string]any{"receive_id": msg.ChatID, "msg_type": "text"}
		if msg.Card != nil {
			body["msg_type"] = "interactive"
			card := map[string]any{"config": map[string]any{"wide_screen_mode": true},
				"header": map[string]any{"title": map[string]any{"tag": "plain_text", "content": msg.Card.Title}},
				"elements": []any{
					map[string]any{"tag": "div", "text": map[string]any{"tag": "lark_md", "content": markdownForIM(msg.Card.Body) + msg.Degraded}},
					map[string]any{"tag": "action", "actions": cardActions(msg.Card.Buttons)},
				}}
			if msg.Card.Color != "" {
				card["header"].(map[string]any)["template"] = msg.Card.Color
			}
			raw, _ := json.Marshal(card)
			body["content"] = string(raw)
		} else {
			text := msg.Text + msg.Degraded
			raw, _ := json.Marshal(map[string]string{"text": text})
			body["content"] = string(raw)
		}
		resp, err := postJSONWithAuth(ctx, url, body, token)
		if err != nil {
			return MessageRef{}, err
		}
		return MessageRef{ProviderMessageID: extractMessageID(resp)}, nil
	}
	if url == "" {
		return MessageRef{}, errors.New("feishu: 未配置 reply_url，无法投递")
	}
	payload := map[string]any{"receive_id": msg.ChatID, "msg_type": "text", "chat_id": msg.ChatID,
		"text": msg.Text + msg.Degraded, "content": map[string]string{"text": msg.Text + msg.Degraded}}
	if msg.Card != nil {
		payload["msg_type"] = "interactive"
		payload["card"] = msg.Card
		payload["text"] = msg.Card.Title + " " + msg.Card.Body + msg.Degraded
	}
	if msg.ThreadID != "" {
		payload["thread_id"] = msg.ThreadID
	}
	resp, err := postJSON(ctx, url, payload)
	if err != nil {
		return MessageRef{}, err
	}
	return MessageRef{ProviderMessageID: extractMessageID(resp)}, nil
}

func cardActions(buttons []Button) []any {
	out := make([]any, 0, len(buttons))
	for _, b := range buttons {
		value := map[string]string{"action": b.ID}
		for k, v := range b.Value {
			value[k] = v
		}
		out = append(out, map[string]any{"tag": "button", "text": map[string]any{"tag": "plain_text", "content": b.Text},
			"type": "default", "value": value})
	}
	return out
}

func (Feishu) tenantToken(ctx context.Context, cred map[string]string) (string, error) {
	resp, err := postJSON(ctx, "https://open.feishu.cn/open-apis/auth/v3/tenant_access_token/internal",
		map[string]string{"app_id": cred["app_id"], "app_secret": cred["app_secret"]})
	if err != nil {
		return "", err
	}
	var out struct {
		Token string `json:"tenant_access_token"`
	}
	_ = json.Unmarshal(resp, &out)
	if out.Token == "" {
		return "", errors.New("feishu: tenant_access_token 为空")
	}
	return out.Token, nil
}

// JoinGroup 把本应用（机器人）加进指定群：POST /im/v1/chats/{chat_id}/members?member_id_type=app_id。
// 需要应用具备 im:chat 写权限并由租户管理员通过审核；失败按飞书返回的 code/msg 原样上报。
func (f Feishu) JoinGroup(ctx context.Context, ch ChannelConfig, chatID string) error {
	appID := ch.Credentials["app_id"]
	if appID == "" {
		return errors.New("feishu: 渠道未配置 app_id，无法以应用身份入群")
	}
	if chatID == "" {
		return errors.New("feishu: chat_id 必填")
	}
	token, err := f.tenantToken(ctx, ch.Credentials)
	if err != nil {
		return err
	}
	url := "https://open.feishu.cn/open-apis/im/v1/chats/" + chatID + "/members?member_id_type=app_id&succeed_type=1"
	resp, err := postJSONWithAuth(ctx, url, map[string]any{"id_list": []string{appID}}, token)
	if err != nil {
		return err
	}
	var out struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
	}
	_ = json.Unmarshal(resp, &out)
	if out.Code != 0 {
		return fmt.Errorf("feishu: 入群失败 code=%d %s（需 im:chat 写权限与管理员审核）", out.Code, out.Msg)
	}
	return nil
}

func postJSONWithAuth(ctx context.Context, url string, body any, token string) ([]byte, error) {
	return doJSON(ctx, http.MethodPost, url, body, token)
}

func (f Feishu) PatchCard(ctx context.Context, ch ChannelConfig, messageID string, msg OutboundMsg) error {
	if url := ch.Credentials["reply_url"]; url != "" {
		payload := map[string]any{"action": "patch", "message_id": messageID, "chat_id": msg.ChatID,
			"text": msg.Text + msg.Degraded, "card": msg.Card, "degraded": msg.Degraded}
		_, err := postJSON(ctx, url, payload)
		return err
	}
	if ch.Credentials["app_id"] != "" && messageID != "" {
		token, err := f.tenantToken(ctx, ch.Credentials)
		if err != nil {
			return err
		}
		cardText := msg.Text + msg.Degraded
		title := "回复"
		if msg.Card != nil {
			title = msg.Card.Title
			cardText = markdownForIM(msg.Card.Body) + msg.Degraded
		}
		card := map[string]any{
			"config":   map[string]any{"wide_screen_mode": true},
			"header":   map[string]any{"title": map[string]any{"tag": "plain_text", "content": title}},
			"elements": []any{map[string]any{"tag": "div", "text": map[string]any{"tag": "lark_md", "content": cardText}}},
		}
		raw, _ := json.Marshal(card)
		_, err = doJSON(ctx, http.MethodPatch, "https://open.feishu.cn/open-apis/im/v1/messages/"+messageID,
			map[string]any{"content": string(raw)}, token)
		return err
	}
	return errors.New("feishu: 缺少 reply_url 或 app_id，无法 patch 卡片")
}

func (f Feishu) ReplaceCard(ctx context.Context, ch ChannelConfig, messageID string, msg OutboundMsg) (MessageRef, error) {
	if url := ch.Credentials["reply_url"]; url != "" {
		payload := map[string]any{"action": "replace", "replace_message_id": messageID, "chat_id": msg.ChatID,
			"text": msg.Text + msg.Degraded, "card": msg.Card, "degraded": msg.Degraded}
		resp, err := postJSON(ctx, url, payload)
		if err != nil {
			return MessageRef{}, err
		}
		return MessageRef{ProviderMessageID: extractMessageID(resp)}, nil
	}
	return f.RenderAndSend(ctx, ch, msg)
}

func extractMessageID(resp []byte) string {
	var m map[string]any
	_ = json.Unmarshal(resp, &m)
	for _, k := range []string{"message_id", "msg_id", "id"} {
		if v, ok := m[k].(string); ok && v != "" {
			return v
		}
	}
	if data, ok := m["data"].(map[string]any); ok {
		for _, k := range []string{"message_id", "msg_id"} {
			if v, ok := data[k].(string); ok && v != "" {
				return v
			}
		}
	}
	return ""
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
