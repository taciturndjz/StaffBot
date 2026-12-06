// Package ports 定义 capability-hub 依赖的能力（沙箱执行 + 审计持久化）。
package ports

import (
	"context"
	"errors"
	"time"

	"staffbot/services/capability-hub/domain"
)

// ErrSandboxUnavailable 表示沙箱基础设施不可达（socket 不通 / 守护进程不在）。
// 由 adapters 包装返回，app 用 errors.Is 判定 —— app 因此不需要认识 Docker。
var ErrSandboxUnavailable = errors.New("sandbox unavailable")

// ExecRequest 是一次容器内命令执行（argv 语义，不经宿主机 shell）。
type ExecRequest struct {
	Argv    []string
	WorkDir string // 默认 /workspace
	Timeout time.Duration
}

// ExecResult 是执行结果。
type ExecResult struct {
	Stdout   []byte
	Stderr   []byte
	ExitCode int
	TimedOut bool
}

// WorkspaceRef 标识一个会话级沙箱。
type WorkspaceRef struct {
	TenantID    string
	WorkspaceID string
}

// Sandbox 是隔离执行环境（Stage C 的实现是 Docker 容器；测试可用假实现）。
type Sandbox interface {
	// Ensure 保证 workspace 的容器就绪（创建或重启），返回容器 id（写 cap.workspace_session 用）。
	Ensure(ctx context.Context, ref WorkspaceRef) (containerID string, err error)
	// Exec 在容器内执行一次命令。
	Exec(ctx context.Context, ref WorkspaceRef, req ExecRequest) (ExecResult, error)
	// ReadFile 读取工作区内文件（路径已由 app 层做词法 + realpath 校验）。
	ReadFile(ctx context.Context, ref WorkspaceRef, rel string) ([]byte, error)
	// WriteFile 原子写入工作区内文件（父目录自动创建）。
	WriteFile(ctx context.Context, ref WorkspaceRef, rel string, data []byte) error
	// ResolvePath 在容器内解析真实路径，用于挡住符号链接逃逸。
	ResolvePath(ctx context.Context, ref WorkspaceRef, rel string) (string, error)
	// Idle 返回超过 idleFor 未活动的 workspace（Reaper 用）。
	Idle(ctx context.Context, idleFor time.Duration, limit int) ([]WorkspaceRef, error)
	// Stop 停止容器（保留命名卷，下次 Ensure 会重启）。
	Stop(ctx context.Context, ref WorkspaceRef) error
	// Remove 删除容器与命名卷（超过保留期才调用）。
	Remove(ctx context.Context, ref WorkspaceRef) error
}

// Session 是 cap.workspace_session 的一行。
type Session struct {
	ID           string
	TenantID     string
	WorkspaceID  string
	ContainerID  string
	Status       string // creating | ready | stopped | failed
	LastError    string
	LastActiveAt time.Time
	CreatedAt    time.Time
}

// Audit 是 cap.tool_audit 的一行（只存 args_hash，不存明文参数）。
type Audit struct {
	ID          string
	TenantID    string
	RunID       string
	WorkspaceID string
	ToolName    string
	ArgsHash    string
	SubjectID   string
	Decision    string
	ErrorKind   string
	DurationMS  int
	ArtifactRef string
	// Degraded 记录「结果可用但条件降级」——必须可审计。
	Degraded bool
}

// Skill 是 cap.skill 的一行（正文只在 GetSkill 里加载，列表查询不带 body）。
type Skill struct {
	TenantID    string
	Name        string
	Description string
	Version     string
	Body        string
	CreatedBy   string
}

// SkillStore 是 Skill 的读写端口（capability-hub 独占 cap.skill）。
type SkillStore interface {
	ListSkills(ctx context.Context, tenantID string, names []string) ([]Skill, error)
	GetSkill(ctx context.Context, tenantID, name string) (*Skill, error)
	UpsertSkill(ctx context.Context, s *Skill) error
	DeleteSkill(ctx context.Context, tenantID, name string) (bool, error)
}

// MCP 抽象：app 只认这些类型（adapters/mcp 是实现，archtest 禁止 app 直接 import adapters）。

// MCPTool 是一个外部工具（名字已带 mcp:<server>. 前缀）。
type MCPTool struct {
	Name        string
	RemoteName  string
	Description string
	Schema      []byte
	// ReadOnly 只在 MCP 明确声明 readOnlyHint 时为真；否则按写工具对待（fail-closed）。
	ReadOnly bool
}

// MCPResult 是一次外部调用结果；Kind 是四分类（""|business|transient|auth|fatal）。
type MCPResult struct {
	Content string
	IsError bool
	Kind    string
}

// MCPServerRef 是调用参数（Token 已解密：绝不落日志/审计）。
type MCPServerRef struct {
	Name      string
	Endpoint  string
	AuthMode  string
	Token     string
	TimeoutMS int
}

// MCPError 是适配器返回的结构化错误（带四分类，app 据此回填/熔断）。
type MCPError struct {
	Kind string
	Msg  string
}

func (e *MCPError) Error() string { return e.Msg }

// MCPClient 是外部 MCP 客户端（实现：adapters/mcp）。
type MCPClient interface {
	ListTools(ctx context.Context, srv MCPServerRef, refresh bool) ([]MCPTool, error)
	CallTool(ctx context.Context, srv MCPServerRef, remoteName string, args []byte) (MCPResult, error)
	// Invalidate 清掉该 server 的工具目录缓存（改了 endpoint/鉴权/凭据后必须调用，
	// 否则 60s 内 Agent 仍看到旧目录——改了配置「没生效」是最难查的一类问题）。
	Invalidate(serverName string)
}

// ErrOutboundBlocked 表示出站目标被 SSRF 策略拒绝（不是网络抖动，不重试）。
var ErrOutboundBlocked = errors.New("outbound blocked")

// OutboundPolicy 是出站策略（SSRF 守卫 + 明文 http 放行判定）。
type OutboundPolicy interface {
	// Check 校验 host 是否允许出站（DNS 解析后逐 IP 判定）。
	Check(ctx context.Context, host string) error
	// AllowPlainHTTP 判断该 host 是否被显式放行明文 http（内网联调/测试桩）。
	AllowPlainHTTP(host string) bool
}

// MCPServer 是 cap.mcp_server 的一行。
// CredentialsEnc 只在装配时解密给适配器，**永不**出现在 gRPC/HTTP 响应里。
type MCPServer struct {
	ID             string
	TenantID       string
	Name           string
	EndpointURL    string
	AuthMode       string // none | bearer
	CredentialsEnc []byte
	Enabled        bool
	TimeoutMS      int
	CreatedBy      string
}

// MCPServerStore 是 MCP Server 目录的读写端口（cap.mcp_server 单 owner）。
type MCPServerStore interface {
	ListMCPServers(ctx context.Context, tenantID string, names []string) ([]MCPServer, error)
	GetMCPServer(ctx context.Context, tenantID, name string) (*MCPServer, error)
	UpsertMCPServer(ctx context.Context, s *MCPServer) error
	DeleteMCPServer(ctx context.Context, tenantID, name string) (bool, error)
}

// Store 是 capability-hub 自己的 schema（cap.*）；只读写自己 schema（AGENTS §5.2）。
type Store interface {
	UpsertSession(ctx context.Context, s *Session) error
	GetSession(ctx context.Context, tenantID, workspaceID string) (*Session, error)
	MarkActive(ctx context.Context, tenantID, workspaceID string) error
	// MarkStopped 只改状态（不动 last_active_at，避免重置 retention 计时）。
	MarkStopped(ctx context.Context, s *Session) error
	// SessionsByStatus 返回指定状态且 last_active_at 早于 before 的会话
	// （ready→停容器，stopped→连卷删除，两段回收共用）。
	SessionsByStatus(ctx context.Context, status string, before time.Time, limit int) ([]Session, error)
	AppendAudit(ctx context.Context, a *Audit) error
	// SkillStore / MCPServerStore 让 cap.* 仍是单 owner：控制面经 gRPC 调这里，绝不直连表。
	SkillStore
	MCPServerStore
}

// 编译期断言：domain 的 ToolError 与 ports 无耦合（仅用于文档性说明）。
var _ = domain.ErrNone
