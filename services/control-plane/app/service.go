// Package app 是 control-plane 的业务层：登录/鉴权、Agent 创建流、审批与审计。
package app

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"staffbot/contracts/dsl"
	"staffbot/kit/idgen"
	jwtkit "staffbot/kit/jwt"
	"staffbot/kit/objstore"
	"staffbot/kit/otelkit"
	kitredis "staffbot/kit/redis"
	"staffbot/kit/secret"
	"staffbot/services/control-plane/domain"
	"staffbot/services/control-plane/ports"
)

type Service struct {
	// TriggerRaw 是 trigger-svc 的通用内网调用口（H2：webhook/logs/preview）。
	TriggerRaw TriggerAdmin
	Store      ports.Store
	Authz      *Authz
	RT         ports.Runtime
	JWT        *jwtkit.Signer
	Secret     *secret.Box
	Log        *slog.Logger
	Tenant     string
	Env        string
	Now        func() time.Time
	// Docs 是外部知识源读取端口（飞书）；为 nil 时知识源接口 fail-closed。
	Docs ports.DocFetcher
	// Notify 是 IM 通知出口；为 nil 时通知跳过（旁路，不影响审批）。
	Notify Notifier
	// Trigger 是定时任务端口（trigger-svc）；为 nil 时接口返回 503，不假装成功。
	Trigger TriggerPort
	// Embed 是知识切片向量化端口（默认本地哈希向量；配 SB_EMBED_* 后换远端模型）。
	Embed domain.Embedder
	// Rerank 是可选精排端口（未注入=不精排；注入后超 800ms 走 fail-open）。
	Rerank Reranker
	// Cool 是「催促审批」的 10 分钟防刷窗口（Redis 跨副本；无 Redis 退化为内存）。
	Cool kitredis.Cooldown
	// Model 是快速创建用的可选模型 client；DryRun 时快速创建直接走确定性路径。
	Model  *ModelClient
	DryRun bool
	// SandboxReady 表示本部署是否接了 capability-hub（能力目录据此翻绿/翻灰）。
	SandboxReady bool
	// Skills 是技能端口（capability-hub SkillService）；为 nil 时读接口返回空、写接口 503。
	Skills Skills
	// MCP 是 MCP 目录端口（capability-hub MCPService）；为 nil 时读接口返回空、写接口 503。
	MCP MCPDirectory

	// Objects 是对象存储（附件/产物/图标）；为 nil 时上传/下载接口 503。
	Objects objstore.Store
	// WorkspaceFiles 是工作区端口（capability-hub WorkspaceService）。
	WorkspaceFiles WorkspaceFiles
}

// SetModel 由装配根注入（与 gRPC ModelGateway 用同一个 client 配置）。
func (s *Service) SetModel(m *ModelClient, dryRun bool) { s.Model, s.DryRun = m, dryRun }

func New(store ports.Store, rt ports.Runtime, jwt *jwtkit.Signer, tenant string, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	return &Service{Store: store, Authz: &Authz{Store: store}, RT: rt, JWT: jwt,
		Log: log, Tenant: tenant, Now: time.Now, Cool: kitredis.NewMemoryCooldown()}
}

// ---------- 登录与会话 ----------

type LoginResult struct {
	Token             string     `json:"token"`
	Member            MemberView `json:"member"`
	PermissionKeys    []string   `json:"permission_keys"`
	IsAdmin           bool       `json:"is_admin"`
	IsEnterpriseAdmin bool       `json:"is_enterprise_admin"`
	PrimaryRole       string     `json:"primary_role"`
	ExpiresAt         int64      `json:"expires_at"`
}

type MemberView struct {
	ID                string   `json:"id"`
	TenantID          string   `json:"tenant_id"`
	Email             string   `json:"email,omitempty"`
	DisplayName       string   `json:"display_name"`
	Roles             []string `json:"roles"`
	PrimaryRole       string   `json:"primary_role"`
	IsAdmin           bool     `json:"is_admin"`
	IsEnterpriseAdmin bool     `json:"is_enterprise_admin"`
	ManagerID         string   `json:"manager_id,omitempty"`
	ManagerName       string   `json:"manager_name,omitempty"`
	AvatarURL         string   `json:"avatar_url"`
	TeamName          string   `json:"team_name"`
	PermEpoch         int64    `json:"perm_epoch"`
	Status            string   `json:"status"`
	// PermissionKeys 仅在成员列表里填充（有效权限键），供控制台展示「已开 N/19」。
	PermissionKeys []string `json:"permission_keys,omitempty"`
}

func viewOfMember(m *domain.Member) MemberView {
	return MemberView{ID: m.ID, TenantID: m.TenantID, Email: m.Email, DisplayName: m.DisplayName,
		Roles: m.Roles, PrimaryRole: m.PrimaryRole(), IsAdmin: m.IsAdmin(), IsEnterpriseAdmin: m.IsEnterpriseAdmin(),
		ManagerID: m.ManagerID, ManagerName: m.ManagerName, AvatarURL: m.AvatarURL, TeamName: m.TeamName,
		PermEpoch: m.PermEpoch, Status: m.Status}
}

func (s *Service) DevLogin(ctx context.Context, email, memberID string) (*LoginResult, error) {
	if s.Env != "" && s.Env != "dev" {
		return nil, Err(404, "SB-AUTH-1005", "开发态登录未开启")
	}
	var m *domain.Member
	var err error
	if memberID != "" {
		m, err = s.Store.MemberByID(ctx, s.Tenant, memberID)
	} else {
		m, err = s.Store.MemberByEmail(ctx, s.Tenant, strings.ToLower(strings.TrimSpace(email)))
	}
	if err != nil {
		return nil, Err(401, "SB-AUTH-1001", "成员不存在")
	}
	if m.Status != "active" {
		return nil, Err(403, "SB-AUTH-1004", "成员已停用")
	}
	// dev-login 与真实登录共用同一会话装配（permission_keys + is_admin 一致）。
	return s.sessionOf(ctx, m)
}

// Authenticate 校验 token 并回源 DB：perm_epoch 不一致即拒绝（秒级撤权）。
func (s *Service) Authenticate(ctx context.Context, token string) (domain.Principal, error) {
	c, err := s.JWT.Verify(jwtkit.Bearer(token))
	if err != nil {
		return domain.Principal{}, Err(401, "SB-AUTH-1002", "登录已失效："+err.Error())
	}
	m, err := s.Store.MemberByID(ctx, c.Tid, c.Sub)
	if err != nil {
		return domain.Principal{}, Err(401, "SB-AUTH-1001", "成员不存在")
	}
	if m.PermEpoch != c.Epoch {
		return domain.Principal{}, Err(401, "SB-AUTH-1003", "权限已变更，请重新登录")
	}
	if m.Status != "active" {
		return domain.Principal{}, Err(403, "SB-AUTH-1004", "成员已停用")
	}
	return principalOf(m), nil
}

type PermissionsView struct {
	Member            MemberView `json:"member"`
	PermissionKeys    []string   `json:"permission_keys"`
	IsAdmin           bool       `json:"is_admin"`
	IsEnterpriseAdmin bool       `json:"is_enterprise_admin"`
	PrimaryRole       string     `json:"primary_role"`
}

func (s *Service) MyPermissions(ctx context.Context, p domain.Principal) (*PermissionsView, error) {
	keys, err := s.Authz.Permissions(ctx, p)
	if err != nil {
		return nil, err
	}
	m, err := s.Store.MemberByID(ctx, p.TenantID, p.MemberID)
	if err != nil {
		return nil, err
	}
	return &PermissionsView{Member: viewOfMember(m), PermissionKeys: keys,
		IsAdmin: m.IsAdmin(), IsEnterpriseAdmin: m.IsEnterpriseAdmin(), PrimaryRole: m.PrimaryRole()}, nil
}

// allow 判定并统一映射为 403/404。
func (s *Service) allow(ctx context.Context, p domain.Principal, action, resourceType, resourceID string) error {
	var acl []domain.ACLEntry
	if resourceType != "" && resourceID != "" {
		acl, _ = s.Store.ACL(ctx, p.TenantID, resourceType, resourceID)
	}
	res := s.Authz.Check(ctx, p, action, acl)
	if !res.Allowed {
		s.Log.Info("authz denied", "member", p.MemberID, "action", action, "reason", res.Reason, "resource", resourceID)
		return ErrForbidden
	}
	return nil
}

// gate 校验权限开关：开着就放行；关着且可转审批时返回结构化 403（SB-AUTHZ-1010）。
func (s *Service) gate(ctx context.Context, p domain.Principal, key, approvalKind, label, resType, resID string) error {
	var acl []domain.ACLEntry
	if resType != "" && resID != "" {
		acl, _ = s.Store.ACL(ctx, p.TenantID, resType, resID)
	}
	if s.Authz.Check(ctx, p, key, acl).Allowed {
		return nil
	}
	if approvalKind != "" {
		return ErrRequiresApproval(key, approvalKind, label)
	}
	return ErrForbidden
}

func (s *Service) audit(ctx context.Context, p domain.Principal, action, resType, resID, decision string, detail map[string]any) {
	raw, _ := json.Marshal(detail)
	_ = s.Store.AppendAudit(ctx, p.TenantID, &domain.Audit{
		ActorType: "member", ActorID: p.MemberID, Action: action,
		ResourceType: resType, ResourceID: resID, Decision: decision, Detail: raw,
	})
}

// ---------- Agent（员工） ----------

// BasicInput 是 POST /agents 的创建信封：唯一的文档字段就是 AgentSpec。
type BasicInput struct {
	Name        string          `json:"name,omitempty"`
	Description string          `json:"description,omitempty"`
	Spec        json.RawMessage `json:"spec"`
	// VisibilityScope 可选（only_me|team|all）；非 only_me 需要 acl.manage 权限，否则 403（由前端转审批）。
	VisibilityScope string `json:"visibility_scope,omitempty"`
}

// checkPermissionMode：只校验取值合法（422）。
// 四档模式是「创建者/使用者自己的执行偏好」，任何成员都能自由选择（含 bypass），不需要治理权也不走审批；
// 人工审批不靠「禁用某个模式」实现，而是靠 AgentSpec.guardrails.approval_rules（deny / require_approval）
// 与发布上线、渠道绑定、共享等控制面动作的审批。
func checkPermissionMode(mode string) error {
	if !dsl.ValidPermissionMode(mode) {
		return Err(422, "SB-EMP-1010", "permission_mode 只能是 plan | default | accept_edits | bypass")
	}
	return nil
}

type EmployeeView struct {
	domain.Employee
	CurrentVersion  *domain.Version      `json:"current_version,omitempty"`
	Basic           json.RawMessage      `json:"basic_config,omitempty"`
	DSL             json.RawMessage      `json:"dsl,omitempty"`
	Channels        []ChannelBindingView `json:"channels"`
	PendingApproval *domain.Approval     `json:"pending_approval,omitempty"`
	LatestApproval  *domain.Approval     `json:"latest_approval,omitempty"`
}

type ChannelBindingView struct {
	ID               string          `json:"id"`
	ChannelID        string          `json:"channel_id"`
	Provider         string          `json:"provider"`
	ProviderTenantID string          `json:"provider_tenant_id"`
	WebhookURL       string          `json:"webhook_url"`
	Status           string          `json:"status"`
	TriggerRule      json.RawMessage `json:"trigger_rule"`
}

// ListAgents 是控制台列表的统一入口（作用域 + 收藏 + 排序）。
func (s *Service) ListAgents(ctx context.Context, p domain.Principal, view, sortKey, order string) ([]domain.Employee, error) {
	if view == "all" && !s.CanGovernAll(ctx, p) {
		view = "available"
	}
	// 企业管理员浏览「广场」应看到全租户已上线 Agent（不含他人草稿）。
	if view == "available" && s.CanGovernAll(ctx, p) {
		view = "org"
	}
	return s.Store.ListAgents(ctx, p.TenantID, p.MemberID, view, sortKey, order)
}

func (s *Service) ListEmployees(ctx context.Context, p domain.Principal, view string) ([]domain.Employee, error) {
	mode := "visible"
	if view == "mine" {
		mode = "mine"
	} else if s.CanGovernAll(ctx, p) {
		mode = "all" // 全租户视图只归企业管理员
	} else if err := s.allow(ctx, p, "employee.view", "", ""); err != nil {
		return nil, err
	}
	return s.Store.ListEmployees(ctx, p.TenantID, p.MemberID, mode)
}

func slugify(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	var b strings.Builder
	dash := false
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r >= 0x4e00 && r <= 0x9fff:
			b.WriteRune(r)
			dash = false
		default:
			if !dash && b.Len() > 0 {
				b.WriteByte('-')
				dash = true
			}
		}
	}
	return strings.Trim(b.String(), "-")
}

func (s *Service) CreateEmployee(ctx context.Context, p domain.Principal, in BasicInput) (*domain.Employee, error) {
	if err := s.gate(ctx, p, domain.PermEmployeeCreate, "", "", "", ""); err != nil {
		return nil, err
	}
	return s.createEmployeeFromSpec(ctx, p, in)
}

// createEmployeeFromSpec 建一个草稿：draft_dsl 直接就是规范化 AgentSpec（运行期由 Agent Harness 接管）。
func (s *Service) createEmployeeFromSpec(ctx context.Context, p domain.Principal, in BasicInput) (*domain.Employee, error) {
	if len(in.Spec) == 0 || string(in.Spec) == "null" {
		return nil, Err(422, "SB-DSL-0001", "spec 必填：POST /agents 只接收标准 AgentSpec")
	}
	spec, err := dsl.ParseAgentSpec(in.Spec)
	if err != nil {
		return nil, Err(422, "SB-DSL-0001", "AgentSpec 解析失败："+err.Error())
	}
	// 权限模式先单独判：非法取值必须是 SB-EMP-1010，不能被笼统的 DSL 校验错误吃掉。
	if err := checkPermissionMode(spec.Guardrails.DefaultPermissionMode); err != nil {
		return nil, err
	}
	if issues := dsl.ValidateAgentSpec(spec); len(issues) > 0 {
		return nil, validationError(issues)
	}
	// 模型路由与知识源可见性：与保存走完全相同的校验（不另开一条捷径）。
	if err := s.checkModelRefUsable(ctx, p, spec.Model.Route); err != nil {
		return nil, err
	}
	if err := s.checkKnowledgeSources(ctx, p, spec.Knowledge.SourceIDs); err != nil {
		return nil, err
	}
	// 可见范围：显式要求共享时当场判定；没权限就拒绝，由前端转「共享审批」（不做静默降级）。
	scope := strings.TrimSpace(in.VisibilityScope)
	if scope == "" {
		scope = "only_me"
	}
	switch scope {
	case "only_me", "team", "all":
	default:
		return nil, Err(422, "SB-EMP-1005", "visibility_scope 非法")
	}
	if scope != "only_me" {
		if err := s.gate(ctx, p, domain.PermACLManage, "access_share", "直接配置 Agent 公开与共享范围", "", ""); err != nil {
			return nil, err
		}
	}

	// 显式请求的 name 优先（模板实例化靠它做唯一化），否则由展示名派生。
	// 注意不能优先用 spec.Identity.name：多个 Agent 共用同一个 slug 名是常态
	// （display_name 才是唯一性来源），那样会让「同名 Agent」变成默认 409。
	name := firstNonEmpty(slugify(in.Name), slugify(spec.Identity.DisplayName))
	if name == "" {
		name = "agent-" + idgen.Short(8)
	}
	normalized, _ := json.Marshal(spec)
	basic, _ := json.Marshal(map[string]any{
		"display_name": spec.Identity.DisplayName, "description": in.Description,
		"avatar": spec.Identity.Avatar, "model_ref": spec.Model.Route,
	})
	emp := &domain.Employee{ID: idgen.New(), TenantID: p.TenantID, Name: name,
		DisplayName: spec.Identity.DisplayName, Mode: "advanced", OwnerID: p.MemberID,
		VisibilityScope: scope, Status: domain.StatusDraft}
	emp.BasicConfig, emp.DraftDSL, emp.DraftDSLHash = basic, normalized, spec.Hash()
	if err := s.Store.CreateEmployee(ctx, emp); err != nil {
		if strings.Contains(err.Error(), "duplicate") || strings.Contains(err.Error(), "23505") {
			return nil, Err(409, "SB-EMP-1002", "你已有一个同名 Agent（不同成员之间可以同名，请换一个名字或改名）")
		}
		return nil, err
	}
	s.audit(ctx, p, "employee.create", "employee", emp.ID, "allow",
		map[string]any{"name": emp.Name, "dsl_hash": spec.Hash(), "scope": scope})
	return emp, nil
}

// GetEmployee 返回详情；无权访问一律 404（不泄露存在性）。
func (s *Service) GetEmployee(ctx context.Context, p domain.Principal, id string) (*EmployeeView, error) {
	emp, err := s.Store.GetEmployee(ctx, p.TenantID, id)
	if err != nil {
		return nil, ErrNotFound
	}
	if !s.canView(ctx, p, emp) {
		return nil, ErrNotFound
	}
	out := &EmployeeView{Employee: *emp, Channels: []ChannelBindingView{}}
	if emp.BasicConfig != nil {
		out.Basic = emp.BasicConfig
	}
	if emp.DraftDSL != nil && string(emp.DraftDSL) != "null" {
		out.DSL = emp.DraftDSL
	}
	if v, err := s.Store.LatestVersion(ctx, id); err == nil {
		out.CurrentVersion = v
		if v.DSL != nil {
			out.DSL = v.DSL
		}
		if v.Basic != nil {
			out.Basic = v.Basic
		}
	}
	// 渠道元数据归 im-gateway（解环：cp 不再调用 im）；控制台用 /channels/catalog 自行 join。
	bindings, _ := s.Store.Bindings(ctx, id)
	for _, b := range bindings {
		out.Channels = append(out.Channels, ChannelBindingView{ID: b.ID, ChannelID: b.ChannelID, TriggerRule: b.TriggerRule})
	}
	approvals, _ := s.Store.ListApprovals(ctx, p.TenantID, "", "", "")
	for i := range approvals {
		if approvals[i].TargetID != id || approvals[i].Kind != "employee_publish" {
			continue
		}
		if out.LatestApproval == nil {
			out.LatestApproval = &approvals[i]
		}
		if approvals[i].Status == "pending" && out.PendingApproval == nil {
			out.PendingApproval = &approvals[i]
		}
	}
	return out, nil
}

// canView 是可见性判定：owner/admin 全量；all 全量；specific 只认显式 ACL allow。
// 注意：RBAC 的 employee.use 表示"可用"，不等于"可见"，不能单独放行。
// CanGovern 表示「能治理 Agent」（企业管理员或团队管理员）。
// 它**只是入场券**，不代表能看全租户：单个 Agent 的归属判定用 canGovernAgent，
// 全租户视图用 CanGovernAll。
func (s *Service) CanGovern(ctx context.Context, p domain.Principal) bool {
	return s.Authz.Check(ctx, p, domain.PermEmployeeGovern, nil).Allowed
}

// CanGovernAll 是「全租户巡检」的唯一判定：只有企业管理员。
//
// 权限矩阵里 admin 也持有 workspace.employee_govern，语义是「治理本团队」；
// 用它当全租户开关会让团队管理员读到别的团队的私有 Agent 与私有知识切片。
func (s *Service) CanGovernAll(_ context.Context, p domain.Principal) bool {
	return p.IsEnterpriseAdmin()
}

func (s *Service) canView(ctx context.Context, p domain.Principal, emp *domain.Employee) bool {
	if emp == nil {
		return false
	}
	if emp.OwnerID == p.MemberID || s.canGovernAgent(ctx, p, emp) {
		return true
	}
	if emp.VisibilityScope == "all" {
		return true
	}
	if emp.VisibilityScope == "team" && emp.TeamLeaderID != "" &&
		(p.MemberID == emp.TeamLeaderID || p.ManagerID == emp.TeamLeaderID) {
		return true
	}
	acl, err := s.Store.ACL(ctx, p.TenantID, "employee", emp.ID)
	if err != nil {
		return false
	}
	for _, e := range acl {
		if e.Effect != "deny" && domain.SubjectMatches(e.SubjectType, e.SubjectID, p) {
			for _, perm := range e.Permissions {
				if perm == domain.PermEmployeeUse || perm == "employee.view" || perm == domain.PermEmployeeEdit {
					return true
				}
			}
		}
	}
	return false
}

// canEdit 做两层校验：先确认「这个 Agent 归你管/你能看」，再确认 employee.edit 开关。
// 归属不符一律 404（不泄露他人私有 Agent 是否存在），开关关闭一律 403（编辑不走转审批）。
func (s *Service) canEdit(ctx context.Context, p domain.Principal, id string) error {
	emp, err := s.Store.GetEmployee(ctx, p.TenantID, id)
	if err != nil {
		return ErrNotFound
	}
	if !p.IsEnterpriseAdmin() && emp.OwnerID != p.MemberID && !s.canGovernAgent(ctx, p, emp) {
		acl, _ := s.Store.ACL(ctx, p.TenantID, "employee", emp.ID)
		if !aclGrants(acl, p, domain.PermEmployeeEdit) {
			return ErrNotFound
		}
	}
	if !s.Authz.Check(ctx, p, domain.PermEmployeeEdit, nil).Allowed {
		return ErrForbidden
	}
	return nil
}

// aclGrants 判断资源 ACL 是否对主体显式授予某个权限（deny 优先）。
func aclGrants(acl []domain.ACLEntry, p domain.Principal, perm string) bool {
	for _, e := range acl {
		if e.Effect != "deny" || !domain.SubjectMatches(e.SubjectType, e.SubjectID, p) {
			continue
		}
		for _, x := range e.Permissions {
			if x == perm {
				return false
			}
		}
	}
	for _, e := range acl {
		if e.Effect == "deny" || !domain.SubjectMatches(e.SubjectType, e.SubjectID, p) {
			continue
		}
		for _, x := range e.Permissions {
			if x == perm {
				return true
			}
		}
	}
	return false
}

// SaveAgentSpec 保存 AgentSpec：同一份草稿列，发布时按 spec_hash 冻结。
func (s *Service) SaveAgentSpec(ctx context.Context, p domain.Principal, id string, raw []byte) (*dsl.AgentSpec, string, []dsl.Issue, error) {
	if err := s.canEdit(ctx, p, id); err != nil {
		return nil, "", nil, err
	}
	spec, err := dsl.ParseAgentSpec(raw)
	if err != nil {
		return nil, "", []dsl.Issue{{Code: "SB-DSL-0001", Message: err.Error()}}, Err(422, "SB-DSL-0001", err.Error())
	}
	if issues := dsl.ValidateAgentSpec(spec); len(issues) > 0 {
		return spec, "", issues, validationError(issues)
	}
	if err := s.checkModelRefUsable(ctx, p, spec.Model.Route); err != nil {
		return spec, "", nil, err
	}
	// 规范化后再落库：hash 必须基于规范 JSON，否则「同内容不同写法」会得到不同版本。
	normalized, _ := json.Marshal(spec)
	hash := spec.Hash()
	// 唯一文档类型：列表展示名必须跟着 spec 走，否则改名永远不生效（没有第二套表单可改）。
	if err := s.Store.SaveEmployeeDraft(ctx, id, strings.TrimSpace(spec.Identity.DisplayName), "advanced", nil, normalized, hash); err != nil {
		return nil, "", nil, err
	}
	s.audit(ctx, p, "employee.spec.save", "employee", id, "allow", map[string]any{"hash": hash})
	return spec, hash, nil, nil
}

func validationError(issues []dsl.Issue) *AppError {
	details := make([]map[string]any, 0, len(issues))
	for _, is := range issues {
		details = append(details, map[string]any{"field": is.NodeID, "reason": is.Code + " " + is.Message})
	}
	e := Err(422, "SB-DSL-0001", "DSL 校验未通过")
	e.Details = details
	return e
}

func (s *Service) CreateVersion(ctx context.Context, p domain.Principal, id string) (*domain.Version, error) {
	if err := s.canEdit(ctx, p, id); err != nil {
		return nil, err
	}
	emp, err := s.Store.GetEmployee(ctx, p.TenantID, id)
	if err != nil {
		return nil, ErrNotFound
	}
	if len(emp.DraftDSL) == 0 || string(emp.DraftDSL) == "null" {
		return nil, Err(422, "SB-EMP-1003", "请先保存基础配置或 DSL")
	}
	spec, err := dsl.ParseAgentSpec(emp.DraftDSL)
	if err != nil {
		return nil, Err(422, "SB-DSL-0001", "AgentSpec 解析失败: "+err.Error())
	}
	if issues := dsl.ValidateAgentSpec(spec); len(issues) > 0 {
		return nil, validationError(issues)
	}
	hash := spec.Hash()
	v := &domain.Version{ID: idgen.New(), EmployeeID: id, DSL: emp.DraftDSL, Basic: emp.BasicConfig,
		DSLHash: hash, CreatedBy: p.MemberID}
	if err := s.Store.CreateVersion(ctx, v); err != nil {
		return nil, err
	}
	return v, nil
}

func (s *Service) BindChannels(ctx context.Context, p domain.Principal, id string, channelIDs []string, rule json.RawMessage) ([]domain.Binding, error) {
	if err := s.canEdit(ctx, p, id); err != nil {
		return nil, err
	}
	if err := s.gate(ctx, p, domain.PermEmployeeChannelBind, "channel_bind", "直接绑定与变更 IM 渠道", "employee", id); err != nil {
		return nil, err
	}
	for _, cid := range channelIDs {
		if !idgen.Valid(cid) {
			return nil, Err(422, "SB-REQ-1002", "channel_id 不是合法 id："+cid)
		}
	}
	if len(rule) == 0 || string(rule) == "null" {
		rule = []byte(`{"require_mention":true}`)
	}
	// 渠道存在性归 im-gateway（目录由 /channels/catalog 提供），cp 只负责绑定关系本身。
	if err := s.Store.ReplaceBindings(ctx, id, channelIDs, rule); err != nil {
		return nil, err
	}
	s.audit(ctx, p, "employee.channels.bind", "employee", id, "allow", map[string]any{"channels": channelIDs})
	return s.Store.Bindings(ctx, id)
}

type SimulateInput struct {
	Text              string            `json:"text"`
	ConversationKey   string            `json:"conversation_key"`
	ResetConversation bool              `json:"reset_conversation"`
	Variables         map[string]string `json:"variables"`
	// Attachments 是本次试跑的附件引用（E1）。
	Attachments []WorkspaceFileRef `json:"attachments,omitempty"`
	// WorkspaceID 显式指定工作区（E2 本地挂载复用同一沙箱）。
	WorkspaceID string `json:"workspace_id,omitempty"`
	// ModelRoute 是使用者本次临时换的模型（route:xxx）；空 = 用 Agent 设定的模型。
	// 可用性在这里校验（路由表 + 归属人撤权都在 cp），runtime 只按结果跑。
	ModelRoute string `json:"model_route,omitempty"`
	// Async 为 true 时提交后立刻返回（status=queued/running），由前端轮询到终态。
	// 运行中纠偏（/steer）只有在能拿到 run_id 的前提下才可用 —— 同步阻塞到终态
	// 会让「插话」这个功能在控制台里根本不可达。
	Async bool `json:"async,omitempty"`
}

func (s *Service) Simulate(ctx context.Context, p domain.Principal, id, text string) (*domain.Run, error) {
	return s.SimulateEx(ctx, p, id, SimulateInput{Text: text})
}

func (s *Service) SimulateEx(ctx context.Context, p domain.Principal, id string, in SimulateInput) (*domain.Run, error) {
	emp, err := s.Store.GetEmployee(ctx, p.TenantID, id)
	if err != nil {
		return nil, ErrNotFound
	}
	source := "console"
	if emp.Status != domain.StatusPublished {
		// 未上线只允许本人或全局治理者做草稿试跑，他人草稿一律 404。
		if emp.OwnerID != p.MemberID && !s.canGovernAgent(ctx, p, emp) {
			return nil, ErrNotFound
		}
		source = "console_draft"
	} else if !s.canView(ctx, p, emp) {
		return nil, ErrNotFound
	}
	text := in.Text
	if strings.TrimSpace(text) == "" {
		text = "你好"
	}
	convKey := strings.TrimSpace(in.ConversationKey)
	if convKey == "" || in.ResetConversation {
		convKey = "console|" + p.MemberID + "|" + id
		if in.ResetConversation {
			convKey += "|" + idgen.Short(8)
		}
	}
	mode, _, _ := s.EffectiveMode(ctx, p.TenantID, id, p.MemberID)
	// 附件只允许引用本人租户的对象（UploadWorkspaceFile 已写入 tenants/<tid>/uploads/）。
	atts := make([]ports.Attachment, 0, len(in.Attachments))
	for _, a := range in.Attachments {
		if !strings.HasPrefix(a.ObjectKey, "tenants/"+p.TenantID+"/") {
			continue // 静默丢弃别租户的 key 是危险的：这里显式跳过并审计式失败更合适
		}
		atts = append(atts, ports.Attachment{
			ObjectKey: a.ObjectKey, Filename: a.Filename, ContentType: a.ContentType,
			SizeBytes: a.SizeBytes, SHA256: a.SHA256,
		})
	}
	// 使用者临时换模型：必须在 cp 校验可用性（不能把「他自己的 BYOK 路由」换成别人的）。
	if mr := strings.TrimSpace(in.ModelRoute); mr != "" {
		if err := s.checkModelRefUsable(ctx, p, mr); err != nil {
			return nil, err
		}
	}

	out, err := s.RT.SubmitTurn(ctx, ports.RunInput{
		TenantID: p.TenantID, EmployeeID: id, IdempotencyKey: idgen.New(),
		ConversationKey: convKey, Text: text, Source: source,
		MemberID: p.MemberID, Variables: in.Variables, PermissionMode: mode,
		Attachments: atts, WorkspaceID: in.WorkspaceID,
		// trace_id 从入站请求继承：控制台带 traceparent 打开一次调试时，
		// run 的事件与轨迹必须挂在同一条 trace 下（否则排障时对不上）。
		TraceID: otelkit.TraceID(ctx),
	})
	if err != nil {
		return nil, Err(503, "SB-RUN-1001", "运行服务不可用: "+err.Error())
	}
	if out.RunID == "" {
		return nil, Err(409, "SB-RUN-1007", "Agent 尚未上线，无法试跑："+out.Message)
	}
	if in.Async {
		run, err := s.RT.GetRun(ctx, p.TenantID, out.RunID)
		if err != nil {
			return nil, err
		}
		return run, nil
	}
	// 轮询到暂停/终态，最多 20s；超时返回当前状态由前端继续轮询。
	deadline := s.Now().Add(20 * time.Second)
	for {
		run, err := s.RT.GetRun(ctx, p.TenantID, out.RunID)
		if err != nil {
			return nil, err
		}
		if run.Status == "paused" || run.Status == "succeeded" || run.Status == "failed" || run.Status == "cancelled" {
			return run, nil
		}
		if s.Now().After(deadline) {
			return run, nil
		}
		time.Sleep(150 * time.Millisecond)
	}
}

func (s *Service) Access(ctx context.Context, p domain.Principal, id string) (string, []domain.ACLEntry, error) {
	emp, err := s.Store.GetEmployee(ctx, p.TenantID, id)
	if err != nil {
		return "", nil, ErrNotFound
	}
	if err := s.allow(ctx, p, domain.PermACLManage, "employee", id); err != nil && emp.OwnerID != p.MemberID {
		return "", nil, ErrForbidden
	}
	acl, err := s.Store.ACL(ctx, p.TenantID, "employee", id)
	return emp.VisibilityScope, acl, err
}

func (s *Service) SetAccess(ctx context.Context, p domain.Principal, id, scope string, entries []domain.ACLEntry) error {
	emp, err := s.Store.GetEmployee(ctx, p.TenantID, id)
	if err != nil {
		return ErrNotFound
	}
	if emp.OwnerID != p.MemberID && !s.canGovernAgent(ctx, p, emp) {
		if err := s.allow(ctx, p, domain.PermACLManage, "employee", id); err != nil {
			return ErrForbidden
		}
	}
	// 收回为「仅自己可见」是降权操作，创建者可随时执行；其余共享动作必须持有 acl.manage。
	if !(scope == "only_me" && len(entries) == 0 && emp.OwnerID == p.MemberID) {
		if err := s.gate(ctx, p, domain.PermACLManage, "access_share", "直接配置 Agent 公开与共享范围", "employee", id); err != nil {
			return err
		}
	}
	switch scope {
	case "only_me", "specific", "all":
	default:
		return Err(422, "SB-EMP-1005", "visibility_scope 非法")
	}
	if err := s.Store.SetEmployeeVisibility(ctx, id, scope); err != nil {
		return err
	}
	if err := s.Store.ReplaceACL(ctx, p.TenantID, "employee", id, entries, p.MemberID); err != nil {
		return err
	}
	// 直接授予/撤销的对象成员立刻失效旧 Token（部门/角色变更走 SetMemberRoles 自己递增）。
	var touched []string
	for _, e := range entries {
		uid := strings.TrimPrefix(e.SubjectID, "user:")
		if e.SubjectType == "user" && idgen.Valid(uid) {
			touched = append(touched, uid)
		}
	}
	if err := s.Store.BumpMemberEpochs(ctx, p.TenantID, touched); err != nil {
		return err
	}
	s.audit(ctx, p, "employee.access.update", "employee", id, "allow", map[string]any{"scope": scope, "acl": len(entries)})
	return nil
}

// ResolveSnapshot 供 gRPC EmployeeService.GetVersion/ResolveByChannel 使用。
func (s *Service) ResolveSnapshot(ctx context.Context, tenantID, employeeID, versionID string) (*domain.Employee, *domain.Version, []string, error) {
	emp, err := s.Store.GetEmployee(ctx, tenantID, employeeID)
	if err != nil {
		return nil, nil, nil, err
	}
	bindings, _ := s.Store.Bindings(ctx, employeeID)
	ids := make([]string, 0, len(bindings))
	for _, b := range bindings {
		ids = append(ids, b.ChannelID)
	}

	// 控制台草稿试跑：仅 versionID == "draft" 这一个哨兵值放行未发布 Agent，
	// 生产 IM 渠道永远传 ""，因此仍然严格只跑已上线版本。
	if versionID == "draft" {
		if len(emp.DraftDSL) == 0 || string(emp.DraftDSL) == "null" {
			return nil, nil, nil, fmt.Errorf("草稿为空，请先保存基础配置或 DSL")
		}
		if _, err := dsl.ParseAgentSpec(emp.DraftDSL); err != nil {
			return nil, nil, nil, fmt.Errorf("草稿 AgentSpec 解析失败: %w", err)
		}
		draftID := emp.CurrentVersionID
		if draftID == "" {
			draftID = emp.ID
		}
		return emp, &domain.Version{ID: draftID, EmployeeID: emp.ID, DSL: emp.DraftDSL, DSLHash: emp.DraftDSLHash}, ids, nil
	}

	// 「必须已上线」只约束**未指定版本**的调用（生产 IM 渠道永远传 ""）：
	// 指定具体 version_id 的是内部调用（强发布门禁要评测待发布的草稿版本），
	// 允许它跑未上线 Agent 的某个版本 —— 否则门禁永远只能评已上线版本，发布流程死锁。
	if versionID == "" {
		if emp.Status != domain.StatusPublished {
			return nil, nil, nil, fmt.Errorf("Agent 尚未上线: %s", emp.Status)
		}
		versionID = emp.CurrentVersionID
	}
	v, err := s.Store.GetVersion(ctx, employeeID, versionID)
	if err != nil {
		return nil, nil, nil, err
	}
	return emp, v, ids, nil
}

func (s *Service) EmployeeByChannel(ctx context.Context, tenantID, channelID string) (*domain.Employee, error) {
	return s.Store.EmployeeByChannel(ctx, tenantID, channelID)
}

// ---------- 使用者级权限模式（创建者设默认，使用者各自覆盖） ----------

type MyModeView struct {
	EmployeeID     string `json:"employee_id"`
	Mode           string `json:"mode"`            // 生效模式
	CreatorDefault string `json:"creator_default"` // 创建者在 DSL 里给的默认
	Overridden     bool   `json:"overridden"`      // 是否使用者自己覆盖过
}

// creatorModeOf 从 Agent 的（草稿或已发布）DSL 里读创建者默认模式。
func (s *Service) creatorModeOf(ctx context.Context, tenantID, employeeID string) string {
	emp, err := s.Store.GetEmployee(ctx, tenantID, employeeID)
	if err != nil {
		return "default"
	}
	raw := emp.DraftDSL
	if emp.CurrentVersionID != "" {
		if v, verr := s.Store.GetVersion(ctx, employeeID, emp.CurrentVersionID); verr == nil && len(v.DSL) > 0 {
			raw = v.DSL
		}
	}
	if len(raw) == 0 {
		return "default"
	}
	if spec, err := dsl.ParseAgentSpec(raw); err == nil {
		return spec.Guardrails.DefaultPermissionMode
	}
	return "default"
}

// EffectiveMode 返回某成员对某 Agent 实际生效的权限模式（用户覆盖 > 创建者默认）。
// runtime 与 IM 都用这一条规则，避免两处各判一次。
func (s *Service) EffectiveMode(ctx context.Context, tenantID, employeeID, memberID string) (mode, creatorDefault string, overridden bool) {
	creatorDefault = s.creatorModeOf(ctx, tenantID, employeeID)
	if memberID != "" {
		if m, err := s.Store.GetAgentUserMode(ctx, tenantID, employeeID, memberID); err == nil && m != "" {
			return m, creatorDefault, true
		}
	}
	return creatorDefault, creatorDefault, false
}

// MyAgentMode 给我自己的模式（网站「使用与测试」的切换器初值）。
func (s *Service) MyAgentMode(ctx context.Context, p domain.Principal, employeeID string) (*MyModeView, error) {
	emp, err := s.Store.GetEmployee(ctx, p.TenantID, employeeID)
	if err != nil {
		return nil, ErrNotFound
	}
	if !s.canView(ctx, p, emp) {
		return nil, ErrNotFound
	}
	mode, def, overridden := s.EffectiveMode(ctx, p.TenantID, employeeID, p.MemberID)
	return &MyModeView{EmployeeID: employeeID, Mode: mode, CreatorDefault: def, Overridden: overridden}, nil
}

// SetMyAgentMode 只改「我自己」的模式；别人（包括创建者）不受影响。
// 四档（含 bypass）都由使用者自由切换：模式是个人执行偏好，砍掉强制确认不等于绕过控制面审批。
func (s *Service) SetMyAgentMode(ctx context.Context, p domain.Principal, employeeID, mode string) (*MyModeView, error) {
	if mode == "" || mode == "reset" {
		if err := s.Store.DeleteAgentUserMode(ctx, p.TenantID, employeeID, p.MemberID); err != nil {
			return nil, err
		}
		s.audit(ctx, p, "agent.mode.reset", "employee", employeeID, "allow", nil)
		return s.MyAgentMode(ctx, p, employeeID)
	}
	if !dsl.ValidPermissionMode(mode) || mode == "" {
		return nil, Err(422, "SB-EMP-1010", "permission_mode 只能是 plan | default | accept_edits | bypass")
	}
	emp, err := s.Store.GetEmployee(ctx, p.TenantID, employeeID)
	if err != nil {
		return nil, ErrNotFound
	}
	if !s.canView(ctx, p, emp) {
		return nil, ErrNotFound
	}
	if err := s.Store.SetAgentUserMode(ctx, p.TenantID, employeeID, p.MemberID, mode); err != nil {
		return nil, err
	}
	s.audit(ctx, p, "agent.mode.set", "employee", employeeID, "allow", map[string]any{"mode": mode})
	return s.MyAgentMode(ctx, p, employeeID)
}
