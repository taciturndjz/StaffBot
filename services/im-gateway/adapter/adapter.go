// Package adapter 定义平台无关的 ChannelAdapter 端口与三套首批实现。
package adapter

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Capabilities 是渠道能力声明；网关按此自动降级，禁止在流水线里写平台分支。
type Capabilities struct {
	Thread    bool `json:"thread"`
	Cards     bool `json:"cards"`
	CardPatch bool `json:"card_patch"`
	Buttons   bool `json:"buttons"`
	Quote     bool `json:"quote"`
}

// RateLimitError 表示渠道返回 HTTP 429，携带解析后的 Retry-After。
type RateLimitError struct {
	RetryAfter time.Duration
	Err        error
}

func (e *RateLimitError) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("rate limited (retry_after=%s): %v", e.RetryAfter, e.Err)
	}
	return fmt.Sprintf("rate limited (retry_after=%s)", e.RetryAfter)
}

func (e *RateLimitError) Unwrap() error { return e.Err }

// CardUpdater 由支持流式卡片原地更新/替换的渠道适配器可选实现。
type CardUpdater interface {
	PatchCard(ctx context.Context, ch ChannelConfig, messageID string, msg OutboundMsg) error
	ReplaceCard(ctx context.Context, ch ChannelConfig, messageID string, msg OutboundMsg) (MessageRef, error)
}

type Button struct {
	ID    string            `json:"id"`
	Text  string            `json:"text"`
	Value map[string]string `json:"value,omitempty"`
}

type Card struct {
	Title   string   `json:"title"`
	Body    string   `json:"body"`
	Buttons []Button `json:"buttons,omitempty"`
	// Color 是卡片语义色（red=failed / orange=expired）；渠道按自身能力映射，不支持则忽略。
	Color string `json:"color,omitempty"`
}

type OutboundMsg struct {
	ChatID   string `json:"chat_id"`
	ThreadID string `json:"thread_id"`
	ReplyTo  string `json:"reply_to_message_id"`
	Text     string `json:"text"`
	Card     *Card  `json:"card,omitempty"`
	// Degraded 记录能力降级说明（必须用户可见，禁止静默）。
	Degraded string `json:"degraded,omitempty"`
	// ReceiveIDType 是定向私聊的 id 口径（如飞书 open_id）；空=按 chat_id。
	ReceiveIDType string `json:"receive_id_type,omitempty"`
}

type MessageRef struct {
	ProviderMessageID string
}

type Action struct {
	RunID    string `json:"run_id"`
	TaskID   string `json:"task_id"`
	Decision string `json:"decision"`
}

// InboundEvent 是归一化后的入站事件。
type InboundEvent struct {
	ProviderEventID  string
	Kind             string // message | action | challenge
	ProviderTenantID string
	UserID           string
	ChatID           string
	ThreadID         string
	Text             string
	Challenge        string
	Action           *Action
	// ChatType 是会话类型："p2p" | "group"（空视为私聊）；Mentioned 表示 @ 了机器人或是 / 命令。
	ChatType  string
	Mentioned bool
}

type ChannelConfig struct {
	ChannelID   string
	TenantID    string
	Provider    string
	Credentials map[string]string
}

// Adapter 是唯一允许出现平台差异的边界。
type Adapter interface {
	Provider() string
	Capabilities() Capabilities
	// VerifyAndParse 完成验签 + 时间窗 + 归一化；任何失败都返回 error（fail-closed）。
	VerifyAndParse(r *http.Request, body []byte, ch ChannelConfig) (*InboundEvent, error)
	RenderAndSend(ctx context.Context, ch ChannelConfig, msg OutboundMsg) (MessageRef, error)
}

// annotateChat 补齐群聊/提及标记：三个适配器共用，避免在网关流水线里散落平台分支。
func annotateChat(ev *InboundEvent) *InboundEvent {
	if ev == nil {
		return nil
	}
	text := strings.TrimSpace(ev.Text)
	if strings.Contains(text, "@") || strings.HasPrefix(text, "/") {
		ev.Mentioned = true
	}
	if ev.ChatType == "" && strings.Contains(ev.ChatID, "group") {
		ev.ChatType = "group"
	}
	return ev
}

// GroupJoiner 由能「把机器人拉进群」的适配器可选实现（飞书 im:chat 写权限）。
// 未实现的渠道显式返回不支持，绝不假装成功。
type GroupJoiner interface {
	JoinGroup(ctx context.Context, ch ChannelConfig, chatID string) error
}

// Registry 是 provider → adapter 的注册表。
type Registry struct {
	m map[string]Adapter
}

func NewRegistry(adapters ...Adapter) *Registry {
	r := &Registry{m: map[string]Adapter{}}
	for _, a := range adapters {
		r.m[a.Provider()] = a
	}
	return r
}

func (r *Registry) Get(provider string) (Adapter, bool) {
	a, ok := r.m[provider]
	return a, ok
}

// DecodeCredentials 把信封解密后的 JSON 转成 map。
func DecodeCredentials(raw []byte) map[string]string {
	m := map[string]string{}
	var any map[string]any
	if err := json.Unmarshal(raw, &any); err != nil {
		return m
	}
	for k, v := range any {
		if s, ok := v.(string); ok {
			m[k] = s
		}
	}
	return m
}
