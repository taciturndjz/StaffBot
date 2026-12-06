// Package domain 是 control-plane 的纯业务类型（不依赖 pgx/grpc/http）。
package domain

import (
	"errors"
	"strings"
)

var ErrNotFound = errors.New("cp: not found")
var ErrConflict = errors.New("cp: conflict")

// 权限键（契约 §3.2 + 架构 §8）。
const (
	PermEmployeeCreate  = "employee.create"
	PermEmployeeEdit    = "employee.edit"
	PermEmployeePublish = "employee.publish"
	PermEmployeeUse     = "employee.use"
	PermEmployeeDelete  = "employee.delete"
	// PermEmployeeChannelBind 控制“直接绑定/变更 IM 渠道”，关闭时走 channel_bind 审批。
	PermEmployeeChannelBind = "employee.channel_bind"
	// 共享范围与 ACL。
	PermEmployeeShareTeam = "employee.share_team"
	PermEmployeeShareOrg  = "employee.share_org"
	PermACLManage         = "acl.manage"
	PermApprovalDecide    = "approval.decide"
	PermRunViewOwn        = "run.view_own"
	PermRunViewAll        = "run.view_all"
	PermRunInspect        = "run.inspect"
	PermChannelManage     = "channel.manage"
	PermMemberManage      = "member.manage"
	PermEmployeeGovern    = "workspace.employee_govern"
	PermAuditView         = "workspace.audit_view"
	PermRoleManage        = "workspace.role_manage"
)

// 内置角色：企业管理员 / 团队管理员（Leader） / 普通成员，三层收敛，没有第四种。
const (
	RoleEnterpriseAdmin = "enterprise_admin"
	RoleAdmin           = "admin"
	RoleMember          = "member"
)

// 员工生命周期（契约 §5.2）。
const (
	StatusDraft           = "draft"
	StatusPendingApproval = "pending_approval"
	StatusPublished       = "published"
	StatusRejected        = "rejected"
	StatusDisabled        = "disabled"
)

type Member struct {
	ID          string
	TenantID    string
	Email       string
	DisplayName string
	Roles       []string
	PermEpoch   int64
	Status      string
	DeptIDs     []string
	ACLSubjects []string
	// ManagerID 是直属管理员（Leadern）；空表示由企业管理员兜底审批。
	ManagerID   string
	ManagerName string
	// AvatarURL 是头像：空 / preset:<name> / http(s):// 图片地址。
	AvatarURL string
	// TeamName 是所属团队展示名；真实姓名改名要走审批，团队名属展示偏好可自助改。
	TeamName string
	// PasswordHash 是 bcrypt 摘要；只在登录校验时读取，禁止序列化进响应/日志/审计（AGENTS §5.13）。
	PasswordHash string
}

func hasAnyRole(roles []string, want ...string) bool {
	for _, r := range roles {
		for _, w := range want {
			if r == w {
				return true
			}
		}
	}
	return false
}

// IsEnterpriseAdmin 判定唯一顶层角色（全部功能恒开）。
func (m Member) IsEnterpriseAdmin() bool { return hasAnyRole(m.Roles, RoleEnterpriseAdmin) }

// IsAdmin 判定「可进入管理后台」：企业管理员或团队管理员。
func (m Member) IsAdmin() bool { return hasAnyRole(m.Roles, RoleEnterpriseAdmin, RoleAdmin) }

// PrimaryRole 按优先级给出展示用主角色。
func (m Member) PrimaryRole() string {
	switch {
	case m.IsEnterpriseAdmin():
		return RoleEnterpriseAdmin
	case hasAnyRole(m.Roles, RoleAdmin):
		return RoleAdmin
	default:
		return RoleMember
	}
}

type Employee struct {
	ID          string
	TenantID    string
	Name        string
	DisplayName string
	// 治理字段：创建人 / 团队 / 渠道数 / 收藏（列表与详情共用）。
	OwnerName        string
	OwnerEmail       string
	OwnerAvatar      string
	TeamLeaderID     string
	TeamName         string
	ChannelCount     int
	CreatedAt        string
	IsFavorited      bool
	FavoritedAt      string
	FavoriteCount    int
	Mode             string
	OwnerID          string
	VisibilityScope  string
	Status           string
	CurrentVersionID string
	BasicConfig      []byte
	DraftDSL         []byte
	DraftDSLHash     string
	UpdatedAt        string
}

type Version struct {
	ID         string
	EmployeeID string
	Version    int64
	DSL        []byte
	Basic      []byte
	DSLHash    string
	CreatedBy  string
	CreatedAt  string
}

type Binding struct {
	ID          string
	EmployeeID  string
	ChannelID   string
	TriggerRule []byte
}

type Approval struct {
	ID       string
	TenantID string
	Kind     string
	// AssigneeID 为空表示路由给企业管理员池；非空表示指派给直属 Leader。
	AssigneeID      string
	AssigneeName    string
	ApplicantID     string
	ApplicantName   string
	ApplicantAvatar string
	TargetType      string
	TargetID        string
	Payload         []byte
	Status          string
	Version         int64
	ReviewerID      string
	ReviewComment   string
	CreatedAt       string
	ReviewedAt      string
}

// ValidateACL 校验 ACL 条目白名单：subject 类型、effect、权限键都必须已知。
// 不校验的话，一条 effect=deny 的自由条目会让「批准共享」变成把同事锁在门外。
func ValidateACL(entries []ACLEntry) error {
	for _, e := range entries {
		switch e.SubjectType {
		case "user", "dept", "role":
		default:
			return ErrACLInvalid
		}
		if strings.TrimSpace(e.SubjectID) == "" {
			return ErrACLInvalid
		}
		if e.Effect != "allow" && e.Effect != "deny" {
			return ErrACLInvalid
		}
		for _, p := range e.Permissions {
			if !RolesHavePermission([]string{RoleEnterpriseAdmin}, p) {
				return ErrACLInvalid
			}
		}
	}
	return nil
}

var ErrACLInvalid = errors.New("cp: acl entry invalid")

type ACLEntry struct {
	ID          string   `json:"id,omitempty"`
	SubjectType string   `json:"subject_type"`
	SubjectID   string   `json:"subject_id"`
	Effect      string   `json:"effect"`
	Permissions []string `json:"permissions"`
}

type Audit struct {
	ID           string
	ActorType    string
	ActorID      string
	ActorName    string
	Action       string
	ResourceType string
	ResourceID   string
	Decision     string
	Detail       []byte
	TraceID      string
	OccurredAt   string
}

type Run struct {
	ID       string
	TenantID string
	// EmployeeID 是发起这次运行的 Agent（Badcase 回收要校验归属）。
	EmployeeID string
	// Question 是原始提问（事件流里没有，只能从 run.inputs 取）。
	Question string
	// WorkspaceID 是显式工作区（H3 的强归属判定依据）。
	WorkspaceID string
	// PermissionMode 是本次运行实际生效的权限模式（Workflow read_only 强制为 plan）。
	PermissionMode string
	Status         string
	Version        int64
	Seq            int64
	Outputs        []byte
	ErrorCode      string
	ErrorDetail    string
	Events         []RunEvent
	StartedAt      string
	FinishedAt     string
}

type RunEvent struct {
	EventID      string
	Seq          int64
	Type         string
	Data         []byte
	OccurredAtMS int64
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
	Deadline   string
	CreatedAt  string
	// 统一 HITL：approval | ask_user | form_input；Payload 是卡片原始结构（form_input 时为 FormSchema）。
	InteractionKind string
	Payload         []byte
}

// ModelRoute 是租户模型路由与加密供应商凭据的组合视图。
type ModelRoute struct {
	ID            string
	TenantID      string
	OwnerID       string // 空=组织级（管理员配置）；非空=个人 BYOK
	OwnerName     string
	Name          string
	DisplayName   string
	Description   string
	ProviderID    string
	Provider      string
	ModelName     string
	BaseURL       string
	APIKeyEnc     []byte // 仅内部加解密使用，严禁序列化到响应或日志（AGENTS §5.13）
	HasAPIKey     bool
	FallbackModel string
	IsDefault     bool
	DryRun        bool
	Status        string // active | disabled
	UpdatedAt     string
	// Usable 由 app 层按「当前查看者」计算，不落库。
	Usable bool
}

// CheckResult 是鉴权判定（含可审计原因）。
type CheckResult struct {
	Allowed bool
	Reason  string
}

// SubjectMatches 判断 ACL subject 是否命中主体（user/dept/role；Deny-Overrides 的前置）。
func SubjectMatches(subjectType, subjectID string, p Principal) bool {
	switch subjectType {
	case "user":
		if subjectID == p.MemberID || subjectID == "user:"+p.MemberID {
			return true
		}
	case "dept":
		for _, d := range p.DeptIDs {
			if subjectID == d || subjectID == "dept:"+d {
				return true
			}
		}
	case "role":
		for _, r := range p.Roles {
			if subjectID == r {
				return true
			}
		}
	}
	// cp.member.acl_subjects 是自由主体集合（proj:CORE / dept:PLATFORM …）。
	for _, s := range p.ACLSubjects {
		if subjectID == s || subjectID == strings.TrimPrefix(s, "user:") {
			return true
		}
	}
	return false
}

// Principal 是鉴权主体（只放 trace/principal/deadline 进 ctx，AGENTS §6）。
type Principal struct {
	TenantID    string
	MemberID    string
	Roles       []string
	DeptIDs     []string
	ACLSubjects []string // cp.member.acl_subjects（dept:PLATFORM / proj:CORE / user:u_123）
	PermEpoch   int64
	Email       string
	ManagerID   string
}

func (p Principal) HasRole(role string) bool {
	for _, r := range p.Roles {
		if r == role {
			return true
		}
	}
	return false
}

func (p Principal) IsEnterpriseAdmin() bool { return p.HasRole(RoleEnterpriseAdmin) }

func (p Principal) IsAdmin() bool { return p.HasRole(RoleEnterpriseAdmin) || p.HasRole(RoleAdmin) }

// PrimaryRole 与 Member.PrimaryRole 对齐。
func (p Principal) PrimaryRole() string {
	switch {
	case p.IsEnterpriseAdmin():
		return RoleEnterpriseAdmin
	case p.HasRole(RoleAdmin):
		return RoleAdmin
	default:
		return RoleMember
	}
}

// NormalizeRoles 去重并保持稳定顺序（写入/签名可复现）。
func NormalizeRoles(roles []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(roles))
	for _, r := range roles {
		r = strings.TrimSpace(r)
		if r != "" && !seen[r] {
			seen[r] = true
			out = append(out, r)
		}
	}
	return out
}
