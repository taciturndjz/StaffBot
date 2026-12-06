// Package domain 是 runtime 的纯业务类型与状态机（不依赖 pgx/grpc/http）。
package domain

import "errors"

type Status string

const (
	Queued     Status = "queued"
	Running    Status = "running"
	Paused     Status = "paused"
	Resumable  Status = "resumable"
	Cancelling Status = "cancelling"
	Succeeded  Status = "succeeded"
	Failed     Status = "failed"
	Cancelled  Status = "cancelled"
)

var ErrNotFound = errors.New("rt: not found")

// Terminal 表示 run 已不可再推进。
func Terminal(s Status) bool {
	return s == Succeeded || s == Failed || s == Cancelled
}

type Run struct {
	ID                string
	TenantID          string
	EmployeeID        string
	EmployeeVersionID string
	DSLHash           string
	Source            string
	// PermissionMode 是本次 run 钉死的权限模式（使用者覆盖 > 创建者默认）；空=按 DSL。
	PermissionMode string
	// Env 隔離 Studio 试跑（draft）与线上运行（prod）。
	Env string
	// AgentOwner 是 Agent 创建者：模型撤权与个人 BYOK 判定按它，不按调用人。
	AgentOwner string
	// ChatType 是会话类型（p2p|group）：群聊检索走「木桶原则」（Caller ∩ Group Scope）。
	ChatType string
	// GroupTeam 是群绑定的归属部门（群聊木桶作用域）。空 = 未绑定，按提问人团队回退。
	GroupTeam string
	// WorkspaceID 是显式工作区（H3）：prod: 归属判定靠它，不靠字符串巧合。
	WorkspaceID    string
	Status         Status
	IdempotencyKey string
	Version        int64
	Inputs         []byte
	Principal      []byte
	Budget         []byte
	Usage          []byte
	Outputs        []byte
	ErrorCode      string
	ErrorDetail    string
	LastSeq        int64
	// TraceID 是本 run 全链路统一 id（W3C trace-id 段，32 hex）。
	TraceID string
	// LinkedSpanCtx 是「暂停时刻的 traceparent」：恢复段以它为 parent（回归 #6）。
	LinkedSpanCtx string
	StartedAt     *string
	FinishedAt    *string
	CreatedAt     string
}

type Event struct {
	RunID        string
	TenantID     string
	Seq          int64
	EventID      string
	Type         string
	Data         []byte
	TraceID      string
	OccurredAtMS int64
}

// Outbox 是待投递的事件信封（与 run_event 同事务写入）。
type Outbox struct {
	ID          string
	Topic       string
	Tag         string
	ShardingKey string
	Payload     []byte
	Attempts    int
}

type Checkpoint struct {
	ID    string
	RunID string
	Seq   int64
	State []byte
}

type PendingApproval struct {
	ID         string
	RunID      string
	EmployeeID string
	NodeID     string
	TaskID     string
	Title      string
	Body       string
	Status     string
	ChannelID  string
	ChatID     string
	ThreadID   string
	CardState  []byte
	// InteractionKind: approval | ask_user | form_input；PayloadJSON 是卡片原始结构。
	InteractionKind string
	PayloadJSON     []byte
	ResponseJSON    []byte
	Deadline        string
	CreatedAt       string
	Decision        string
	DecidedBy       string
	OccurredAt      string
}

// ConversationSummary 对应 rt.conversation 的自动会话压缩摘要。
type ConversationSummary struct {
	ID              string
	TenantID        string
	EmployeeID      string
	ConversationKey string
	Summary         string
	CompactedTurns  int64
}

// TurnPair 是一轮已完成对话（用户输入 + 助手回复），供滑动窗口记忆与自动压缩使用。
type TurnPair struct {
	RunID     string
	UserText  string
	Assistant string
}

// UserMemory 是一条长期用户记忆（严格按 (tenant, agent, user) 隔离）。
type UserMemory struct {
	ID          string `json:"id"`
	TenantID    string `json:"tenant_id"`
	AgentID     string `json:"agent_id"`
	UserID      string `json:"user_id"`
	Category    string `json:"category"`
	Content     string `json:"content"`
	SourceRunID string `json:"source_run_id,omitempty"`
	UpdatedAt   string `json:"updated_at,omitempty"`
}

// ConversationRun 是「会话历史」里的一轮：只带回放需要的字段（不搬整行 run）。
// Answer 来自 run.outputs.answer；未成功的 run 为空，由前端按 status 显示。
type ConversationRun struct {
	RunID       string
	Status      string
	Question    string
	Answer      string
	ErrorCode   string
	CreatedAtMS int64
}

// ConversationBrief 是控制台会话列表的一行（标题=首条提问）。
type ConversationBrief struct {
	Key      string
	Title    string
	Runs     int
	LastAtMS int64
}
