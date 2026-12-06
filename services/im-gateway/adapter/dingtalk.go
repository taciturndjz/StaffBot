package adapter

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// DingTalk 不支持 thread：Capabilities.Thread=false 时由网关自动降级为引用回复。
type DingTalk struct{}

func (DingTalk) Provider() string { return "dingtalk" }
func (DingTalk) Capabilities() Capabilities {
	return Capabilities{Thread: false, Cards: true, Buttons: true, Quote: true}
}

type dingtalkPayload struct {
	MsgID          string `json:"msgId"`
	SenderStaffID  string `json:"senderStaffId"`
	ConversationID string `json:"conversationId"`
	ThreadID       string `json:"threadId"`
	Text           struct {
		Content string `json:"content"`
	} `json:"text"`
	Action *Action `json:"action"`
}

func (DingTalk) VerifyAndParse(r *http.Request, body []byte, ch ChannelConfig) (*InboundEvent, error) {
	secret := ch.Credentials["app_secret"]
	if secret == "" {
		return nil, errors.New("dingtalk: 渠道缺少 app_secret")
	}
	q := r.URL.Query()
	ts := q.Get("timestamp")
	sign := q.Get("sign")
	if ts == "" || sign == "" {
		return nil, errors.New("dingtalk: 缺少 timestamp/sign")
	}
	ms, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return nil, errors.New("dingtalk: timestamp 非法")
	}
	if d := time.Since(time.UnixMilli(ms)); d > window || d < -window {
		return nil, fmt.Errorf("dingtalk: 时间窗超出 ±5min (%s)", d)
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(ts + "\n" + secret))
	expect := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(expect), []byte(sign)) {
		return nil, errors.New("dingtalk: 签名不匹配")
	}
	var p dingtalkPayload
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, fmt.Errorf("dingtalk: body 解析失败: %w", err)
	}
	if p.Action != nil && p.Action.RunID != "" {
		return &InboundEvent{ProviderEventID: "act:" + p.Action.RunID + ":" + p.Action.TaskID + ":" + p.Action.Decision,
			Kind: "action", UserID: p.SenderStaffID, ChatID: p.ConversationID, Action: p.Action}, nil
	}
	if p.Text.Content != "" {
		id := p.MsgID
		if id == "" {
			id = fmt.Sprintf("msg:%s:%s:%d", p.ConversationID, p.SenderStaffID, ms)
		}
		return annotateChat(&InboundEvent{ProviderEventID: id, Kind: "message", UserID: p.SenderStaffID,
			ChatID: p.ConversationID, ThreadID: p.ThreadID, Text: strings.TrimSpace(p.Text.Content)}), nil
	}
	return &InboundEvent{ProviderEventID: "unknown:" + ts, Kind: "unknown"}, nil
}

func (DingTalk) RenderAndSend(ctx context.Context, ch ChannelConfig, msg OutboundMsg) (MessageRef, error) {
	url := ch.Credentials["reply_url"]
	if url == "" {
		return MessageRef{}, errors.New("dingtalk: 未配置 reply_url，无法投递")
	}
	payload := map[string]any{"conversationId": msg.ChatID, "at": map[string]any{"atUserIds": []string{}}}
	if msg.Card != nil {
		btns := make([]any, 0, len(msg.Card.Buttons))
		for _, b := range msg.Card.Buttons {
			btns = append(btns, map[string]any{"title": b.Text, "actionURL": b.ID, "value": b.Value})
		}
		payload["msgtype"] = "actionCard"
		payload["actionCard"] = map[string]any{"title": msg.Card.Title,
			"text": markdownForIM(msg.Card.Body) + msg.Degraded, "btns": btns}
		if msg.ReplyTo != "" {
			payload["quoteMessageId"] = msg.ReplyTo
		}
	} else {
		payload["msgtype"] = "text"
		payload["text"] = map[string]any{"content": msg.Text + msg.Degraded}
		if msg.ReplyTo != "" {
			payload["quoteMessageId"] = msg.ReplyTo
		}
	}
	resp, err := postJSON(ctx, url, payload)
	if err != nil {
		return MessageRef{}, err
	}
	return MessageRef{ProviderMessageID: extractMessageID(resp)}, nil
}
