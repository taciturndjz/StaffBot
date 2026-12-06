// Package ports 定义 im-gateway 的存储与跨服务端口。
package ports

import (
	"context"

	"staffbot/services/im-gateway/domain"
)

type Store interface {
	UpsertChannel(ctx context.Context, ch *domain.Channel) error
	GetChannelByWebhookID(ctx context.Context, webhookID string) (*domain.Channel, error)
	GetChannel(ctx context.Context, id string) (*domain.Channel, error)
	ListChannels(ctx context.Context, tenantID string) ([]domain.Channel, error)
	SetChannelStatus(ctx context.Context, tenantID, id, status string) (*domain.Channel, error)
	// DeleteChannel 删除渠道及其派生数据（binding / run_route / 会话 / 消息映射 / 去重），单事务。
	DeleteChannel(ctx context.Context, tenantID, id string) error
	// MarkDedup 返回 true 表示首次到达。
	MarkDedup(ctx context.Context, channelID, eventID string) (bool, error)
	BindMember(ctx context.Context, tenantID, channelID, providerUserID, memberID, displayName string) error
	MemberByProvider(ctx context.Context, channelID, providerUserID string) (*domain.Binding, error)
	// MemberByID 用于「按成员找 provider_user_id」发定向通知（未绑定返回 domain.ErrNotFound）。
	MemberByID(ctx context.Context, tenantID, channelID, memberID string) (*domain.Binding, error)
	// AnyBindingByMember 跨渠道找该成员任意一条有效绑定（催办这类「不知道该走哪个渠道」的通知用）。
	AnyBindingByMember(ctx context.Context, tenantID, memberID string) (*domain.Binding, error)
	// BoundMembers 批量查谁绑了 IM（催办候选列表要如实标注「未绑定」，不能靠猜）。
	BoundMembers(ctx context.Context, tenantID string, memberIDs []string) ([]string, error)
	ListChatGroups(ctx context.Context, tenantID, channelID string) ([]domain.ChatGroup, error)
	// GroupTeam 返回群绑定的部门（空=未绑定，入站按提问人团队回退）。
	GroupTeam(ctx context.Context, tenantID, channelID, chatID string) (string, error)
	// BindGroupTeam 绑定/解绑群的归属部门（team="" 即解绑）。
	BindGroupTeam(ctx context.Context, tenantID, channelID, chatID, team, actorID string) error
	UpsertChatGroup(ctx context.Context, g *domain.ChatGroup) error
	DeleteChatGroup(ctx context.Context, tenantID, id string) error
	UpsertChatSession(ctx context.Context, tenantID, channelID, chatID, threadID, employeeID string) (string, error)
	SaveMessageRef(ctx context.Context, ref domain.MessageRef) error
	// SaveRunRoute / GetRunRoute 支撑 MQ 消费侧找回出站渠道上下文。
	SaveRunRoute(ctx context.Context, r *domain.RunRoute) error
	GetRunRoute(ctx context.Context, runID string) (*domain.RunRoute, error)
	// LatestRunIDByChat 查该会话最近一次 run：`/steer` 需要它（多副本下不能靠进程内 Map）。
	// 只返回 id —— 是否还在 running 由 runtime 判定（cp 不跨 schema 读 rt.run）。
	LatestRunIDByChat(ctx context.Context, tenantID, chatID, memberID string) (string, error)
	// IsDelivered 只读判重：投递成功后才写 MarkDelivered，崩溃重投时这里必须是 false。
	IsDelivered(ctx context.Context, runID string, seq int64) (bool, error)
	// MarkRunRestricted 标记「命中受限资料」：之后该 run 的正文不再投递到群里。
	MarkRunRestricted(ctx context.Context, runID string) error
	// MarkDelivered 消费幂等：返回 true 表示首次投递。只能在 send/Finalize 成功之后调用。
	MarkDelivered(ctx context.Context, runID string, seq int64) (bool, error)
}

type Snapshot struct {
	EmployeeID string
	VersionID  string
	DSL        []byte
}

type Directory interface {
	ResolveByChannel(ctx context.Context, tenantID, channelID string) (*Snapshot, error)
	// 使用者级权限模式：IM 里 `/mode <plan|default|accept_edits|bypass>` 用。
	GetUserMode(ctx context.Context, employeeID, memberID string) (mode, creatorDefault string, overridden bool, err error)
	SetUserMode(ctx context.Context, employeeID, memberID, mode string) (string, error)
	// SteerRun 把运行中纠偏转给控制面（判权 + 审计都在 cp；status: QUEUED|NOT_RUNNING|QUEUE_FULL|NOT_FOUND）。
	SteerRun(ctx context.Context, memberID, runID, text string) (status string, err error)
	// TeamNames 返回租户权威分组字典（绑定群↔部门时校验拼写，防手敲脏值）。
	TeamNames(ctx context.Context, tenantID string) ([]string, error)
}

// TurnInput 是一次 IM 入站 turn 的全部上下文（chat_type 决定群聊检索的 ACL 口径）。
type TurnInput struct {
	TenantID        string
	MemberID        string
	EmployeeID      string
	IdempotencyKey  string
	ConversationKey string
	Text            string
	PermissionMode  string
	ChatType        string
	// GroupTeam 是群绑定的归属部门（群聊木桶作用域）；空=未绑定。
	GroupTeam string
}

type RunOutput struct {
	RunID       string
	Disposition string
}

type Runtime interface {
	SubmitTurn(ctx context.Context, in TurnInput) (RunOutput, error)
	Resume(ctx context.Context, tenantID, runID, taskID, decision, decidedBy string) (string, string, error)
}

// Principal 是控制台 Token 解析后的最小身份（与 cp.AuthzService 的 Principal 对齐）。
type Principal struct {
	TenantID  string
	MemberID  string
	Roles     []string
	PermEpoch int64
}

// Authorizer 是到 control-plane 的单向鉴权端口（im → cp）。
type Authorizer interface {
	Check(ctx context.Context, p Principal, action, resourceType, resourceID string) (allowed bool, reason string, err error)
}

type ChannelUpsert struct {
	TenantID         string
	ChannelID        string
	Provider         string
	ProviderTenantID string
	Status           string
	CredentialsJSON  string
}
