// Package domain 是 im-gateway 的纯业务类型。
package domain

import "errors"

var ErrNotFound = errors.New("im: not found")

type Channel struct {
	ID               string
	TenantID         string
	Provider         string
	ProviderTenantID string
	WebhookID        string
	CredentialsJSON  []byte
	Status           string
	UpdatedAt        string
}

type Binding struct {
	MemberID       string `json:"member_id,omitempty"`
	ProviderUserID string `json:"provider_user_id"`
	ChannelID      string `json:"channel_id"`
	DisplayName    string `json:"display_name,omitempty"`
	Provider       string `json:"provider,omitempty"` // 仅「我的 IM 身份」视图填充
}

// ChatGroup 是机器人已加入的群（飞书侧加群后登记，用于通知出口选择）。
type ChatGroup struct {
	ID             string `json:"id"`
	TenantID       string `json:"tenant_id"`
	ChannelID      string `json:"channel_id"`
	ChatID         string `json:"chat_id"`
	Name           string `json:"name"`
	RequireMention bool   `json:"require_mention"`
	// TeamName 是该群绑定的归属部门（空=未绑定，群聊检索回退到提问人团队）。
	TeamName  string `json:"team_name,omitempty"`
	CreatedAt string `json:"created_at"`
}

// RunRoute 是 run_id → 出站渠道上下文的持久化映射（任意副本无状态消费）。
// MemberID 用于「群聊命中受限资料 → 转私聊投递」时定位收件人。
type RunRoute struct {
	RunID           string
	TenantID        string
	ChannelID       string
	Provider        string
	ChatID          string
	ThreadID        string
	ProviderEventID string
	MemberID        string
	// Restricted：本次运行命中过受限资料，后续正文一律不进群（只走私聊）。
	Restricted bool
}

type MessageRef struct {
	ChannelID         string
	ChatID            string
	ThreadID          string
	ProviderMessageID string
	RunID             string
	Kind              string
}
