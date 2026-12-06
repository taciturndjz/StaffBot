package adapter

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"
)

// Webhook 是通用入站/出站标准协议（X-StaffBot-*），控制台与第三方系统共用。
type Webhook struct{}

func (Webhook) Provider() string { return "webhook" }
func (Webhook) Capabilities() Capabilities {
	return Capabilities{Thread: true, Cards: true, CardPatch: true, Buttons: true, Quote: true}
}

type webhookPayload struct {
	EventID  string  `json:"event_id"`
	UserID   string  `json:"user_id"`
	ChatID   string  `json:"chat_id"`
	ThreadID string  `json:"thread_id"`
	Text     string  `json:"text"`
	Action   *Action `json:"action"`
}

func (Webhook) VerifyAndParse(r *http.Request, body []byte, ch ChannelConfig) (*InboundEvent, error) {
	secret := firstNonEmpty(ch.Credentials["signing_secret"], ch.Credentials["app_secret"])
	if secret == "" {
		return nil, errors.New("webhook: 渠道缺少 signing_secret")
	}
	ts := r.Header.Get("X-StaffBot-Timestamp")
	sig := r.Header.Get("X-StaffBot-Signature")
	if ts == "" || sig == "" {
		return nil, errors.New("webhook: 缺少 X-StaffBot-Timestamp/Signature")
	}
	sec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return nil, errors.New("webhook: 时间戳非法")
	}
	if d := time.Since(time.Unix(sec, 0)); d > window || d < -window {
		return nil, fmt.Errorf("webhook: 时间窗超出 ±5min (%s)", d)
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(ts + "." + string(body)))
	expect := hex.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(expect), []byte(sig)) {
		return nil, errors.New("webhook: 签名不匹配")
	}
	var p webhookPayload
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, fmt.Errorf("webhook: body 解析失败: %w", err)
	}
	if p.Action != nil && p.Action.RunID != "" {
		return &InboundEvent{ProviderEventID: "act:" + p.Action.RunID + ":" + p.Action.TaskID + ":" + p.Action.Decision,
			Kind: "action", UserID: p.UserID, ChatID: p.ChatID, Action: p.Action}, nil
	}
	id := p.EventID
	if id == "" {
		id = fmt.Sprintf("msg:%s:%s:%d", p.ChatID, p.UserID, sec)
	}
	return annotateChat(&InboundEvent{ProviderEventID: id, Kind: "message", UserID: p.UserID,
		ChatID: p.ChatID, ThreadID: p.ThreadID, Text: p.Text}), nil
}

func (Webhook) RenderAndSend(ctx context.Context, ch ChannelConfig, msg OutboundMsg) (MessageRef, error) {
	url := ch.Credentials["reply_url"]
	if url == "" {
		return MessageRef{}, errors.New("webhook: 未配置 reply_url，无法投递")
	}
	payload := map[string]any{"chat_id": msg.ChatID, "thread_id": msg.ThreadID,
		"reply_to_message_id": msg.ReplyTo, "text": msg.Text + msg.Degraded, "card": msg.Card, "degraded": msg.Degraded}
	resp, err := postJSON(ctx, url, payload)
	if err != nil {
		return MessageRef{}, err
	}
	return MessageRef{ProviderMessageID: extractMessageID(resp)}, nil
}

func (Webhook) PatchCard(ctx context.Context, ch ChannelConfig, messageID string, msg OutboundMsg) error {
	url := ch.Credentials["reply_url"]
	if url == "" {
		return errors.New("webhook: 未配置 reply_url，无法 patch 卡片")
	}
	payload := map[string]any{"action": "patch", "message_id": messageID, "chat_id": msg.ChatID,
		"thread_id": msg.ThreadID, "text": msg.Text + msg.Degraded, "card": msg.Card, "degraded": msg.Degraded}
	_, err := postJSON(ctx, url, payload)
	return err
}

func (Webhook) ReplaceCard(ctx context.Context, ch ChannelConfig, messageID string, msg OutboundMsg) (MessageRef, error) {
	url := ch.Credentials["reply_url"]
	if url == "" {
		return MessageRef{}, errors.New("webhook: 未配置 reply_url，无法替换卡片")
	}
	payload := map[string]any{"action": "replace", "replace_message_id": messageID, "chat_id": msg.ChatID,
		"thread_id": msg.ThreadID, "text": msg.Text + msg.Degraded, "card": msg.Card, "degraded": msg.Degraded}
	resp, err := postJSON(ctx, url, payload)
	if err != nil {
		return MessageRef{}, err
	}
	return MessageRef{ProviderMessageID: extractMessageID(resp)}, nil
}
