// Package ports 定义 runtime 依赖的端口（store / 目录 / 模型网关）。
package ports

import (
	"context"
	"time"

	"staffbot/contracts/dsl"
	"staffbot/services/runtime/domain"
)

type Store interface {
	// CreateRun 幂等插入：若 (tenant_id,idempotency_key) 已存在返回已有 run 且 created=false。
	CreateRun(ctx context.Context, r *domain.Run) (existing *domain.Run, created bool, err error)
	// SetLinkedSpan 记录暂停时刻的 traceparent（恢复段 parent，回归 #6）。
	SetLinkedSpan(ctx context.Context, runID, spanCtx string) error
	GetRun(ctx context.Context, id string) (*domain.Run, error)
	// ConversationRuns 按 (tenant, employee, conversation_key, member) 取本人历史，时间升序。
	// member 必须非空 —— 空主体一律拒绝，避免「传空就拿到别人全部」。
	ConversationRuns(ctx context.Context, tenantID, employeeID, conversationKey, memberID string, limit int) ([]domain.ConversationRun, error)
	// Conversations 列该成员在该 Agent 下的控制台会话（studio| 前缀，最近优先）。
	Conversations(ctx context.Context, tenantID, employeeID, memberID string, limit int) ([]domain.ConversationBrief, error)
	// UpdateStatus 条件更新：WHERE id=$1 AND status = ANY(from) AND version=$2。
	UpdateStatus(ctx context.Context, id string, from []domain.Status, to domain.Status, version int64) (newVersion int64, ok bool, err error)
	// Finish 原子写终态：status/outputs/error_code/error_detail + version+1（条件 status=running）。
	Finish(ctx context.Context, id string, status domain.Status, outputs []byte, errorCode, errorDetail string, version int64) (bool, error)
	// AppendEvents 在同一事务里写 rt.run_event 与 rt.outbox（事务性发件箱）。
	AppendEvents(ctx context.Context, events []domain.Event) (lastSeq int64, err error)
	UnpublishedOutbox(ctx context.Context, limit int) ([]domain.Outbox, error)
	MarkOutboxPublished(ctx context.Context, id string) error
	MarkOutboxFailed(ctx context.Context, id, reason string) error
	// StaleRuns 返回超过 age 未更新的 queued/running run（崩溃补偿）。
	StaleRuns(ctx context.Context, age time.Duration, limit int) ([]domain.Run, error)
	ListEvents(ctx context.Context, runID string, fromSeq int64) ([]domain.Event, error)
	// RecentRunsByWorkspace 找「该成员发起、且 workspace_id 相同」的 run（H3 工作区强归属）。
	RecentRunsByWorkspace(ctx context.Context, tenantID, workspaceID, memberID string, limit int) ([]string, error)
	SaveCheckpoint(ctx context.Context, cp *domain.Checkpoint, stateHash string) error
	LatestCheckpoint(ctx context.Context, runID string) (*domain.Checkpoint, error)
	CreatePending(ctx context.Context, p *domain.PendingApproval) error
	PendingByTask(ctx context.Context, runID, taskID string) (*domain.PendingApproval, error)
	// ExpiredPending 返回已过 deadline 仍处 pending 的待办（超时 sweeper 扫描用）。
	ExpiredPending(ctx context.Context, now time.Time, limit int) ([]domain.PendingApproval, error)
	// DecidePending 条件更新 pending → approved/denied/expired；0 行返回 false。
	// response 是统一 HITL 的答复正文（ask_user/form_input），无答复传 nil。
	DecidePending(ctx context.Context, runID, taskID, status, decision, decidedBy string, response []byte) (bool, error)
	// ListPendingInteractions 返回某 run 挂起中的统一 HITL 交互（按 interaction_kind 分派）。
	ListPendingInteractions(ctx context.Context, runID string) ([]domain.PendingApproval, error)
	ListPending(ctx context.Context, tenantID, employeeID, status string) ([]domain.PendingApproval, error)

	// 多轮会话记忆与自动会话压缩（rt.conversation + rt.run）。
	GetConversationSummary(ctx context.Context, tenantID, employeeID, conversationKey string) (*domain.ConversationSummary, error)
	SaveConversationSummary(ctx context.Context, sum *domain.ConversationSummary) error
	ListCompletedTurns(ctx context.Context, tenantID, employeeID, conversationKey, excludeRunID string, limit int) ([]domain.TurnPair, error)

	// 长期用户记忆（rt.user_memory）：严格按 (tenant, agent, user) 读、写、删。
	ListUserMemories(ctx context.Context, tenantID, agentID, userID, query string, limit int) ([]domain.UserMemory, error)
	ListAllUserMemories(ctx context.Context, tenantID, userID string, limit int) ([]domain.UserMemory, error)
	AddUserMemory(ctx context.Context, m *domain.UserMemory) error
	DeleteUserMemory(ctx context.Context, tenantID, userID, id string) (bool, error)
	ClearUserMemories(ctx context.Context, tenantID, agentID, userID string) (int64, error)
}

// Snapshot 是控制面下发的员工版本快照。
type Snapshot struct {
	EmployeeID string
	VersionID  string
	Version    int64
	DSLHash    string
	DSL        []byte
	// OwnerID 是 Agent 创建者：模型撤权与个人 BYOK 判定按它（不按调用人）。
	OwnerID string
}

type Directory interface {
	// GetVersion versionID 为空时返回已发布版本。
	GetVersion(ctx context.Context, employeeID, versionID string) (*Snapshot, error)
}

// KnowledgeResult 是一次检索的结果与可观测信号。
// ACLFiltered > 0 表示「群聊里被木桶原则挡掉的、提问人本人可见的命中数」，
// 上层据此把完整回答转私聊（禁止把受限资料发进群）。
type KnowledgeResult struct {
	Text        string
	ACLFiltered int
	Degraded    bool
}

// Knowledge 是知识检索端口（control-plane KnowledgeService.Retrieve）。
// refs 是知识源 ID；chatType（p2p|group）决定是否走群聊「木桶原则」收紧 ACL。
type Knowledge interface {
	// groupTeam 是群绑定的部门（群聊木桶原则用；空=回退提问人团队）。
	Retrieve(ctx context.Context, principal []byte, sourceIDs []string, query string, topK int,
		chatType, groupTeam string) (KnowledgeResult, error)
}

type ModelGateway interface {
	Chat(ctx context.Context, req dsl.LLMRequest) (dsl.LLMResult, error)
}

// CapTool 是 capability-hub 下发的工具声明（ReadOnly/Write/Untrusted 是并行与注入边界的唯一事实源）。
type CapTool struct {
	Name        string
	Description string
	Schema      []byte
	ReadOnly    bool
	Write       bool
	Untrusted   bool
	// Category ∈ sandbox | mcp（决定路由到沙箱还是 MCP 客户端）。
	Category string
}

// WorkspaceFile 是对象存储里的文件引用（附件/产物）。
type WorkspaceFile struct {
	ObjectKey   string
	Filename    string
	ContentType string
	SizeBytes   int64
	SHA256      string
}

// CapSkill 是一个技能的轻量信息（列表只带 name/description/version）。
type CapSkill struct {
	Name        string
	Description string
	Version     string
	Body        string
}

// Capability 是沙箱工具执行端口（capability-hub ToolService）。
// 权限判定在 runtime 的 PreToolUse，本端口只管「列工具 + 执行并拿回结果」。
type Capability interface {
	// ListTools 按白名单拉工具声明。
	//   names 为空 = 不返回任何沙箱工具（最小暴露）；
	//   mcpServers 为空 = 不返回任何 MCP 工具（避免默认放开全部外部系统）。
	// tenantID 必传：MCP 目录按租户隔离（漏传会让 MCP 工具静默消失）。
	ListTools(ctx context.Context, tenantID string, names, mcpServers []string) ([]CapTool, error)
	// SearchTools 在授权清单内做关键词检索（tool_search 的服务端实现；D1 用 runtime 本地打分，
	// 这里保留给 MCP 目录规模变大后切换）。
	SearchTools(ctx context.Context, tenantID, query string, allowed []string, topK int) ([]CapTool, error)
	// ListSkills 只取轻量信息（不加载正文）。
	ListSkills(ctx context.Context, tenantID string, names []string) ([]CapSkill, error)
	// GetSkill 取 SKILL.md 正文（跨租户不存在 = 错误，调用方按 fail-closed 处理）。
	GetSkill(ctx context.Context, tenantID, name string) (*CapSkill, error)
	// SyncInputs 把附件从对象存储写进沙箱 /workspace/inputs/（E1）。
	SyncInputs(ctx context.Context, tenantID, workspaceID string, files []WorkspaceFile) ([]string, []string, error)
	// CollectOutputs 把 /workspace/outputs/ 的产物上传对象存储（E1）。
	CollectOutputs(ctx context.Context, tenantID, workspaceID, runID string) ([]WorkspaceFile, []string, error)
	// Call 返回 (content, isErr, errorKind, artifactRef, degraded, err)。
	// errorKind ∈ ""|business|transient|auth|fatal：决定重试/熔断/回填原文。
	// degraded=true 表示「结果可用但条件降级」（如 OBO 不可用降级服务账号）：必须上报而非静默。
	Call(ctx context.Context, in CapToolCall) (string, bool, string, string, bool, error)
}

// CapToolCall 是一次沙箱工具调用。
type CapToolCall struct {
	TenantID       string
	RunID          string
	CallID         string
	NodeID         string
	WorkspaceID    string
	Tool           string
	Args           []byte
	Principal      []byte
	PermissionMode string
	Timeout        time.Duration
}
