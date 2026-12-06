// Package ports 定义 control-plane 依赖的存储与跨服务端口。
package ports

import (
	"context"

	"staffbot/services/control-plane/domain"
)

type Store interface {
	// EmployeeNameTaken 判断成员名下是否已有同名 slug。
	EmployeeNameTaken(ctx context.Context, tenantID, ownerID, name string) (bool, error)

	MemberByEmail(ctx context.Context, tenantID, email string) (*domain.Member, error)
	MemberByID(ctx context.Context, tenantID, memberID string) (*domain.Member, error)
	ListMembers(ctx context.Context, tenantID string) ([]domain.Member, error)
	// ListMembersPage 按 id 游标分页（管理台成员列表）；MemberTeamMap 只取 id→team（知识 ACL 用）。
	ListMembersPage(ctx context.Context, tenantID, afterID string, limit int) ([]domain.Member, error)
	MemberTeamMap(ctx context.Context, tenantID string) (map[string]string, error)
	MemberRoleNames(ctx context.Context, tenantID, memberID string) ([]string, error)
	// CreateMember 单事务写入 cp.member 与 cp.member_role；邮箱冲突返回 domain.ErrConflict。
	CreateMember(ctx context.Context, m *domain.Member, roleNames []string, grantedBy string) error
	UpdateMemberPassword(ctx context.Context, tenantID, memberID, passwordHash string) error
	// UpdateMemberProfile 更新真实姓名与头像（个人资料，无需审批）。
	UpdateMemberProfile(ctx context.Context, tenantID, memberID, displayName, avatarURL, teamName string) error
	// UpdateMemberManager 设置直属管理员（空串置 NULL）。
	UpdateMemberManager(ctx context.Context, tenantID, memberID, managerID string) error
	// UpdateMemberTeam 设置成员所属分组（空串表示未分组）。
	UpdateMemberTeam(ctx context.Context, tenantID, memberID, teamName string) error

	// ---------- 扁平团队（cp.team） ----------
	ListTeams(ctx context.Context, tenantID string) ([]domain.Team, error)
	// CountTenants 统计租户数（公开注册页的团队下拉在多租户下必须关掉）。
	CountTenants(ctx context.Context) (int, error)
	TeamByName(ctx context.Context, tenantID, name string) (*domain.Team, error)
	CreateTeam(ctx context.Context, t *domain.Team) error
	UpdateTeam(ctx context.Context, t *domain.Team) (oldName string, err error)
	// RenameTeamCascade 同一事务内改字典名并级联更新成员归属。
	RenameTeamCascade(ctx context.Context, tenantID, oldName, newName string) error
	DeleteTeam(ctx context.Context, tenantID, id string) error
	CountTeamMembers(ctx context.Context, tenantID, name string) (int, error)
	MoveMembersToTeam(ctx context.Context, tenantID, from, to string) (int64, error)

	// ---------- 知识源（cp.knowledge_source） ----------
	ListKnowledgeSources(ctx context.Context, tenantID string) ([]domain.KnowledgeSource, error)
	GetKnowledgeSource(ctx context.Context, tenantID, id string) (*domain.KnowledgeSource, error)
	KnowledgeSourceByTarget(ctx context.Context, tenantID, provider, target string) (*domain.KnowledgeSource, error)
	// UpsertKnowledgeSource 以 (tenant_id,provider,target) 为幂等键写入快照。
	UpsertKnowledgeSource(ctx context.Context, k *domain.KnowledgeSource) error
	DeleteKnowledgeSource(ctx context.Context, tenantID, id string) error
	// ---------- 知识切片与向量检索（cp.knowledge_chunk） ----------
	ReplaceChunks(ctx context.Context, tenantID, sourceID, createdBy, teamName string, chunks []domain.Chunk, vecs [][]float32) error
	// SearchChunks 是向量腿；SearchChunksBM25 是词法腿。两条腿的 ACL 都下推 SQL。
	// groupScope=true 表示群聊「木桶原则」：只认团队共享，排除任何人的 only_me 文档。
	// groupTeam 是**群绑定的部门**（不是提问人团队）：空=回退提问人团队；与提问人不同部门
	// 时交集为空，只返回租户公开资料（防止 A 部门文档流进 B 部门的群）。
	// allowedTeams 是调用者可见的部门名集合（扁平团队 = 本人团队一个元素）。
	SearchChunks(ctx context.Context, tenantID, memberID string, allowedTeams []string, canGovern bool,
		sourceIDs []string, vec []float32, topK int, groupScope bool, groupTeam string) ([]domain.RetrievedChunk, error)
	SearchChunksBM25(ctx context.Context, tenantID, memberID string, allowedTeams []string, canGovern bool,
		sourceIDs []string, query string, topK int, groupScope bool, groupTeam string) ([]domain.RetrievedChunk, error)
	CountChunks(ctx context.Context, tenantID, sourceID string) (int, error)
	// ---------- IM 通知出口（cp.im_notify_config） ----------
	ListNotifyConfigs(ctx context.Context, tenantID string) ([]domain.IMNotifyConfig, error)
	UpsertNotifyConfig(ctx context.Context, c *domain.IMNotifyConfig) error
	DeleteNotifyConfig(ctx context.Context, tenantID, id string) error

	// CountActiveEnterpriseAdmins 统计激活的企业管理员数（最后一名保护）。
	CountActiveEnterpriseAdmins(ctx context.Context, tenantID string) (int, error)
	// EscalatePendingApprovals 把某人名下的待办审批统一回流企业管理员池，返回条数。
	EscalatePendingApprovals(ctx context.Context, tenantID, fromAssigneeID string) (int64, error)
	// UpdateMemberStatus 更新 status 同时递增 perm_epoch（停用即踢出旧 Token）。
	UpdateMemberStatus(ctx context.Context, tenantID, memberID, status string) (newEpoch int64, err error)
	// SetMemberRoles 事务替换角色并递增 perm_epoch，返回新 epoch。
	SetMemberRoles(ctx context.Context, tenantID, memberID string, roles []string, grantedBy string) (int64, error)
	// BumpMemberEpochs 递增指定成员的 perm_epoch（ACL 变更时让旧 Token/缓存失效）。
	BumpMemberEpochs(ctx context.Context, tenantID string, memberIDs []string) error

	CreateEmployee(ctx context.Context, e *domain.Employee) error
	GetEmployee(ctx context.Context, tenantID, id string) (*domain.Employee, error)
	// ListEmployees: mode=all 管理员全量；visible = owner/公开/ACL；mine = owner/ACL（不含公开）。
	ListEmployees(ctx context.Context, tenantID, memberID, mode string) ([]domain.Employee, error)
	// ListAgents 支持收藏/团队/排序字段（memberID 用于 is_favorited）。
	ListAgents(ctx context.Context, tenantID, memberID, view, sort, order string) ([]domain.Employee, error)
	SetFavorite(ctx context.Context, tenantID, memberID, employeeID string, on bool) (at string, count int, err error)
	SetEmployeeTeamLeader(ctx context.Context, tenantID, id, leaderID string) error
	TransferEmployeeOwner(ctx context.Context, tenantID, id, newOwnerID string) error
	// SaveEmployeeDraft 保存基础配置与草稿 DSL；displayName/mode/basic/dsl 为空时保持原值不覆盖。
	SaveEmployeeDraft(ctx context.Context, id, displayName, mode string, basic, dsl []byte, hash string) error
	UpdateEmployeeStatus(ctx context.Context, id, from, to string) (bool, error)
	SetEmployeePublished(ctx context.Context, id, versionID string) (bool, error)
	SetEmployeeVisibility(ctx context.Context, id, scope string) error
	// DeleteEmployee 单事务删除 Agent 及其绑定/ACL/版本，并把关联 pending 审批置为 cancelled。
	DeleteEmployee(ctx context.Context, tenantID, id string) error
	ReplaceACL(ctx context.Context, tenantID, resourceType, resourceID string, entries []domain.ACLEntry, grantedBy string) error
	ACL(ctx context.Context, tenantID, resourceType, resourceID string) ([]domain.ACLEntry, error)

	CreateVersion(ctx context.Context, v *domain.Version) error
	GetVersion(ctx context.Context, employeeID, versionID string) (*domain.Version, error)
	LatestVersion(ctx context.Context, employeeID string) (*domain.Version, error)
	ReplaceBindings(ctx context.Context, employeeID string, channelIDs []string, rule []byte) error
	Bindings(ctx context.Context, employeeID string) ([]domain.Binding, error)
	// EmployeeByChannel 供 im-gateway 解析"这个渠道绑定的员工"。
	EmployeeByChannel(ctx context.Context, tenantID, channelID string) (*domain.Employee, error)

	CreateApproval(ctx context.Context, a *domain.Approval) error
	GetApproval(ctx context.Context, tenantID, id string) (*domain.Approval, error)
	// ListApprovals 按申请人 / 指定审批人（空=全部）与状态过滤。
	ListApprovals(ctx context.Context, tenantID, applicantID, assigneeID, status string) ([]domain.Approval, error)
	DecideApproval(ctx context.Context, tenantID, id, decision, reviewerID, comment string, version int64) (*domain.Approval, bool, error)
	// ListApprovalsHandledBy 返回该审批人已处理过的单（SQL 侧过滤，避免拉全量再筛）。
	ListApprovalsHandledBy(ctx context.Context, tenantID, reviewerID string, limit int) ([]domain.Approval, error)
	// CancelApproval 申请人撤回：条件更新 pending → cancelled，0 行返回 false。
	CancelApproval(ctx context.Context, tenantID, id, applicantID string) (bool, error)
	AppendAudit(ctx context.Context, tenantID string, a *domain.Audit) error
	ListAudit(ctx context.Context, tenantID string, limit int, action string) ([]domain.Audit, error)

	// 模型路由与加密供应商凭据（cp.model_route + cp.model_provider）。
	ListModelRoutes(ctx context.Context, tenantID string) ([]domain.ModelRoute, error)
	GetModelRoute(ctx context.Context, tenantID, id string) (*domain.ModelRoute, error)
	GetModelRouteByName(ctx context.Context, tenantID, name string) (*domain.ModelRoute, error)
	UpsertModelRoute(ctx context.Context, r *domain.ModelRoute) error
	DeleteModelRoute(ctx context.Context, tenantID, id string) error
	// ---------- 使用者级权限模式（cp.agent_user_mode） ----------
	GetAgentUserMode(ctx context.Context, tenantID, employeeID, memberID string) (string, error)
	SetAgentUserMode(ctx context.Context, tenantID, employeeID, memberID, mode string) error
	DeleteAgentUserMode(ctx context.Context, tenantID, employeeID, memberID string) error
}

// RunInput 是控制面提交给 runtime 的一次试跑/对话。
type RunInput struct {
	TenantID        string
	EmployeeID      string
	IdempotencyKey  string
	ConversationKey string
	Text            string
	Source          string
	MemberID        string
	TraceID         string
	Variables       map[string]string
	// PermissionMode 是本次运行生效的模式（使用者覆盖 > 创建者默认）。
	PermissionMode string
	// ChatType 是会话类型（p2p|group）：群聊检索走「木桶原则」（Caller ∩ Group Scope）。
	ChatType string
	// Attachments 是本次运行的附件引用（E1；正文在对象存储）。
	Attachments []Attachment
	// WorkspaceID 显式指定工作区（E2 Web 本地挂载复用同一沙箱）。
	WorkspaceID string
	// VersionSelector 指定跑哪个版本（"draft" 或指定 version_id）。
	VersionSelector string
	// ModelRoute 是使用者本次临时换的模型（空=按 DSL）。
	ModelRoute string
}

// Attachment 是对象存储里的附件引用。
type Attachment struct {
	ObjectKey   string
	Filename    string
	ContentType string
	SizeBytes   int64
	SHA256      string
}

type RunOutput struct {
	RunID       string
	Disposition string
	Message     string
}

// UserMemory 是「我的记忆」视图（cp 不跨 schema，读 runtime）。
type UserMemory struct {
	ID          string `json:"id"`
	AgentID     string `json:"agent_id"`
	Category    string `json:"category"`
	Content     string `json:"content"`
	SourceRunID string `json:"source_run_id,omitempty"`
	UpdatedAt   string `json:"updated_at,omitempty"`
}

type Runtime interface {
	SubmitTurn(ctx context.Context, in RunInput) (RunOutput, error)
	GetRun(ctx context.Context, tenantID, runID string) (*domain.Run, error)
	ListPending(ctx context.Context, tenantID, employeeID, status string) ([]domain.PendingApproval, error)
	Resume(ctx context.Context, tenantID, runID, taskID, decision, decidedBy string, force bool) (result, toast string, err error)
	// Trace 返回结构化轨迹（runtime 聚合 + 脱敏；cp 不直连 rt.run_event）。
	Trace(ctx context.Context, tenantID, runID string) (*TraceView, error)
	// Steer 把运行中纠偏入队；status ∈ QUEUED|NOT_RUNNING|QUEUE_FULL|NOT_FOUND。
	Steer(ctx context.Context, tenantID, runID, text, actorID string, isAdmin bool) (status string, depth int, message string, err error)
	// ListUserMemories / DeleteUserMemory 是「我的记忆」（隐私可控，只能操作自己的）。
	// ConversationRuns / Conversations 是控制台会话历史的只读查询。
	// memberID 由 cp 从登录态取（不信任前端）：别人的 run 永远查不到。
	ConversationRuns(ctx context.Context, tenantID, employeeID, conversationKey, memberID string, limit int) ([]ConversationRun, error)
	Conversations(ctx context.Context, tenantID, employeeID, memberID string, limit int) ([]Conversation, error)
	ListUserMemories(ctx context.Context, tenantID, userID, agentID string) ([]UserMemory, error)
	DeleteUserMemory(ctx context.Context, tenantID, userID, id, agentID string) (deleted bool, cleared int64, err error)
}

// TraceView 是一次 run 的结构化轨迹（由 runtime 聚合并脱敏后返回）。
type TraceView struct {
	RunID           string      `json:"run_id"`
	TraceID         string      `json:"trace_id"`
	LinkedSpanCtx   string      `json:"linked_span_ctx"`
	Status          string      `json:"status"`
	TotalDurationMS int64       `json:"total_duration_ms"`
	TotalTokens     int64       `json:"total_tokens"`
	Truncated       bool        `json:"truncated"`
	Steps           []TraceStep `json:"steps"`
}

// TraceStep 是轨迹里的一行（字段与 proto TraceStep 一一对应）。
type TraceStep struct {
	Seq         int64  `json:"seq"`
	Type        string `json:"type"`
	Label       string `json:"label"`
	StartedAtMS int64  `json:"started_at_ms"`
	DurationMS  int64  `json:"duration_ms"`
	Tokens      int64  `json:"tokens"`
	Tool        string `json:"tool,omitempty"`
	ArgsHash    string `json:"args_hash,omitempty"`
	Decision    string `json:"decision,omitempty"`
	Degraded    bool   `json:"degraded"`
	Truncated   bool   `json:"truncated"`
	Detail      string `json:"detail,omitempty"`
}

// Conversation 是「我的会话」列表的一行。
type Conversation struct {
	Key      string `json:"conversation_key"`
	Title    string `json:"title"`
	Runs     int    `json:"runs"`
	LastAtMS int64  `json:"last_at_ms"`
}

// ConversationRun 是会话里的一轮（回放用；answer 只来自 run.outputs）。
type ConversationRun struct {
	RunID       string `json:"run_id"`
	Status      string `json:"status"`
	Question    string `json:"question"`
	Answer      string `json:"answer"`
	ErrorCode   string `json:"error_code"`
	CreatedAtMS int64  `json:"created_at_ms"`
}
