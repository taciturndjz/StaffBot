package app

import (
	"context"
	"errors"
	"strings"

	"golang.org/x/crypto/bcrypt"

	"staffbot/kit/idgen"
	"staffbot/services/control-plane/domain"
	"staffbot/services/control-plane/ports"
)

// 成员与权限开关治理：三层角色（enterprise_admin / admin / member）+ 个人开关覆盖 +
// 直属 Leader 归属。所有写操作都递增 perm_epoch（旧 Token 1 秒内失效）。

// assignableRoles 是唯一允许的角色集合（单角色模型，每次提交应只含 1 个）。
var assignableRoles = map[string]bool{
	domain.RoleEnterpriseAdmin: true,
	domain.RoleAdmin:           true,
	domain.RoleMember:          true,
}

func isAdminRoles(roles []string) bool {
	return hasRole(roles, domain.RoleEnterpriseAdmin) || hasRole(roles, domain.RoleAdmin)
}

// guardLastEnterpriseAdmin 保证系统至少保留一名激活企业管理员。
func (s *Service) guardLastEnterpriseAdmin(ctx context.Context, p domain.Principal) error {
	n, err := s.Store.CountActiveEnterpriseAdmins(ctx, p.TenantID)
	if err != nil {
		return err
	}
	if n <= 1 {
		return Err(409, "SB-AUTHZ-1005", "系统至少需保留一名企业管理员，无法撤销其企业管理员权限")
	}
	return nil
}

// permEnabled 判断有效权限键里是否包含某项。
func permEnabled(keys []string, want string) bool {
	for _, k := range keys {
		if k == want {
			return true
		}
	}
	return false
}

// effectivePerms 返回某个成员当前的有效权限键（静态角色矩阵）。
func (s *Service) effectivePerms(ctx context.Context, m *domain.Member) ([]string, error) {
	return s.Authz.Permissions(ctx, principalOf(m))
}

// ListMembers 按管辖范围返回成员：企业管理员看全员，团队管理员只看自己名下普通用户。
// ListMembers 是管理台成员列表：按 id 游标分页（after 为空 = 第一页），
// 返回下一页游标（空 = 没有更多）。团队管理员仍只看到自己名下的普通成员。
func (s *Service) ListMembers(ctx context.Context, p domain.Principal, after string, limit int) ([]MemberView, string, error) {
	if err := s.gate(ctx, p, domain.PermMemberManage, "", "", "", ""); err != nil {
		return nil, "", err
	}
	all, err := s.Store.ListMembersPage(ctx, p.TenantID, after, limit)
	if err != nil {
		return nil, "", err
	}
	next := ""
	if len(all) == 0 || len(all) == clampLimit(limit) {
		if len(all) > 0 {
			next = all[len(all)-1].ID
		}
	}
	out := make([]MemberView, 0, len(all))
	for i := range all {
		m := &all[i]
		if !p.IsEnterpriseAdmin() {
			// 团队管理员：只看归属自己的普通成员，且不含其他管理员。
			if m.ID != p.MemberID && (m.ManagerID != p.MemberID || m.IsAdmin()) {
				continue
			}
		}
		v := viewOfMember(m)
		v.PermissionKeys = domain.PermissionsForRoles(m.Roles)
		out = append(out, v)
	}
	if len(all) < clampLimit(limit) {
		next = ""
	}
	return out, next, nil
}

// clampLimit 与 Store 的分页上限保持一致（两处口径不同会让"还有下一页"判断失真）。
func clampLimit(limit int) int {
	if limit <= 0 || limit > 500 {
		return 200
	}
	return limit
}

type MemberRolesView struct {
	MemberID  string   `json:"member_id"`
	Roles     []string `json:"roles"`
	Primary   string   `json:"primary_role"`
	PermEpoch int64    `json:"perm_epoch"`
}

// canViewMember 是「谁能看/管这个成员」的唯一判定：
// 企业管理员看全员；其余人只能看自己与直属普通成员（管理员之间互不可见）。
func (s *Service) canViewMember(p domain.Principal, m *domain.Member) bool {
	if p.IsEnterpriseAdmin() || m.ID == p.MemberID {
		return true
	}
	if m.IsAdmin() {
		return false
	}
	return m.ManagerID != "" && m.ManagerID == p.MemberID
}

func (s *Service) MemberRoles(ctx context.Context, p domain.Principal, memberID string) (*MemberRolesView, error) {
	if err := s.gate(ctx, p, domain.PermMemberManage, "", "", "", ""); err != nil {
		return nil, err
	}
	m, err := s.Store.MemberByID(ctx, p.TenantID, memberID)
	if err != nil {
		return nil, ErrNotFound
	}
	if !s.canViewMember(p, m) {
		return nil, Err(403, "SB-AUTHZ-1002", "仅可查看归属本人的普通成员")
	}
	return &MemberRolesView{MemberID: m.ID, Roles: m.Roles, Primary: m.PrimaryRole(), PermEpoch: m.PermEpoch}, nil
}

// SetMemberRoles 仅企业管理员可用：白名单三角色、最后一名企业管理员保护、
// 降级时清空旧开关覆盖并把未决待办升级给企业管理员池。
func (s *Service) SetMemberRoles(ctx context.Context, p domain.Principal, memberID string, roles []string) (*MemberRolesView, error) {
	// 角色与组织架构只归企业管理员（企业管理员在 Authz 中恒放行，无需再查开关）。
	if !p.IsEnterpriseAdmin() {
		return nil, Err(403, "SB-AUTHZ-1002", "仅企业管理员可以调整成员角色")
	}
	if !idgen.Valid(memberID) {
		return nil, ErrNotFound
	}
	clean := domain.NormalizeRoles(roles)
	if len(clean) != 1 || !assignableRoles[clean[0]] {
		return nil, Err(422, "SB-REQ-1002", "角色只能是 enterprise_admin | admin | member（单角色）")
	}
	target, err := s.Store.MemberByID(ctx, p.TenantID, memberID)
	if err != nil {
		return nil, ErrNotFound
	}
	if target.IsEnterpriseAdmin() && clean[0] != domain.RoleEnterpriseAdmin {
		if err := s.guardLastEnterpriseAdmin(ctx, p); err != nil {
			return nil, err
		}
	}
	if target.ID == p.MemberID && clean[0] != domain.RoleEnterpriseAdmin {
		return nil, Err(409, "SB-AUTHZ-1006", "不能降级当前登录账号")
	}
	epoch, err := s.Store.SetMemberRoles(ctx, p.TenantID, memberID, clean, p.MemberID)
	if err != nil {
		return nil, err
	}
	if target.IsAdmin() && !isAdminRoles(clean) {
		n, err := s.Store.EscalatePendingApprovals(ctx, p.TenantID, memberID)
		if err != nil {
			return nil, err
		}
		if n > 0 {
			s.audit(ctx, p, "approval.escalated", "member", memberID, "allow",
				map[string]any{"count": n, "reason": "原直属管理员被降级"})
		}
	}
	s.audit(ctx, p, "member.roles.update", "member", memberID, "allow",
		map[string]any{"roles": clean, "perm_epoch": epoch})
	return &MemberRolesView{MemberID: memberID, Roles: clean, Primary: clean[0], PermEpoch: epoch}, nil
}

type CreateMemberInput struct {
	Email       string `json:"email"`
	DisplayName string `json:"display_name"`
	Password    string `json:"password"`
	Role        string `json:"role"`
	ManagerID   string `json:"manager_id"`
	TeamName    string `json:"team_name"`
}

// CreateMemberByAdmin：企业管理员可开三角色并指定直属与分组；团队管理员只能开 member 且强制归属自己。
func (s *Service) CreateMemberByAdmin(ctx context.Context, p domain.Principal, in CreateMemberInput) (*MemberView, error) {
	if err := s.gate(ctx, p, domain.PermMemberManage, "", "", "", ""); err != nil {
		return nil, err
	}
	email := normalizeEmail(in.Email)
	if !validEmail(email) {
		return nil, Err(422, "SB-REQ-1002", "邮箱格式不正确")
	}
	if !validPassword(in.Password) {
		return nil, Err(422, "SB-REQ-1002", "密码长度需为 8~72 位")
	}
	role := strings.TrimSpace(in.Role)
	if role == "" {
		role = domain.RoleMember
	}
	if !assignableRoles[role] {
		return nil, Err(422, "SB-REQ-1002", "角色只能是 enterprise_admin | admin | member")
	}
	managerID := strings.TrimSpace(in.ManagerID)
	if !p.IsEnterpriseAdmin() {
		if role != domain.RoleMember {
			return nil, Err(403, "SB-AUTHZ-1009", "团队管理员只能创建普通成员账号")
		}
		managerID = p.MemberID // 强制归属操作者，杜绝越权开号
	}
	teamName := strings.TrimSpace(in.TeamName)
	if len([]rune(teamName)) > 40 {
		return nil, Err(422, "SB-REQ-1002", "分组/团队名称不能超过 40 个字符")
	}
	var mgr *domain.Member
	if managerID != "" {
		if !idgen.Valid(managerID) {
			return nil, Err(422, "SB-REQ-1002", "直属管理员不存在")
		}
		var err error
		mgr, err = s.Store.MemberByID(ctx, p.TenantID, managerID)
		if err != nil || mgr.Status != "active" || !mgr.IsAdmin() {
			return nil, Err(422, "SB-REQ-1002", "直属管理员必须是激活的团队管理员或企业管理员")
		}
		if teamName == "" {
			teamName = mgr.TeamName
		}
	}
	displayName := strings.TrimSpace(in.DisplayName)
	if n := len([]rune(displayName)); n < 2 || n > 30 || reservedDisplayName(displayName) {
		return nil, Err(422, "SB-REQ-1002", "请填写 2~30 字的真实姓名，且不能冒充系统角色")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(in.Password), bcrypt.DefaultCost)
	if err != nil {
		return nil, err
	}
	m := &domain.Member{
		ID: idgen.New(), TenantID: p.TenantID, Email: email, DisplayName: displayName,
		Roles: []string{role}, PermEpoch: 1, Status: "active", PasswordHash: string(hash),
		ManagerID: managerID, TeamName: teamName,
	}
	if err := s.Store.CreateMember(ctx, m, []string{role}, p.MemberID); err != nil {
		if errors.Is(err, domain.ErrConflict) {
			return nil, Err(409, "SB-AUTH-1006", "该邮箱已被注册")
		}
		return nil, err
	}
	s.audit(ctx, p, "member.create", "member", m.ID, "allow",
		map[string]any{"role": role, "email": email, "manager_id": managerID, "team_name": teamName})
	if mgr != nil {
		m.ManagerName = mgr.DisplayName
	}
	v := viewOfMember(m)
	return &v, nil
}

func (s *Service) managerName(ctx context.Context, tenantID, managerID string) string {
	if managerID == "" {
		return ""
	}
	if m, err := s.Store.MemberByID(ctx, tenantID, managerID); err == nil {
		return m.DisplayName
	}
	return ""
}

// SetMemberStatus：停用立即踢出旧会话；停用有责审批人时把待办升级给企业管理员。
func (s *Service) SetMemberStatus(ctx context.Context, p domain.Principal, memberID, status string) (*MemberView, error) {
	if err := s.gate(ctx, p, domain.PermMemberManage, "", "", "", ""); err != nil {
		return nil, err
	}
	if !idgen.Valid(memberID) {
		return nil, ErrNotFound
	}
	if status != "active" && status != "disabled" {
		return nil, Err(422, "SB-REQ-1002", "status 只能是 active | disabled")
	}
	if memberID == p.MemberID && status == "disabled" {
		return nil, Err(409, "SB-AUTHZ-1006", "不能停用当前登录账号")
	}
	target, err := s.Store.MemberByID(ctx, p.TenantID, memberID)
	if err != nil {
		return nil, ErrNotFound
	}
	if !p.IsEnterpriseAdmin() {
		if target.IsAdmin() || target.ManagerID != p.MemberID {
			return nil, Err(403, "SB-AUTHZ-1002", "仅可停用归属本人的普通成员")
		}
		if status == "active" {
			return nil, Err(403, "SB-AUTHZ-1002", "启用账号需由企业管理员操作")
		}
	}
	if target.IsEnterpriseAdmin() && status == "disabled" {
		if err := s.guardLastEnterpriseAdmin(ctx, p); err != nil {
			return nil, err
		}
	}
	epoch, err := s.Store.UpdateMemberStatus(ctx, p.TenantID, memberID, status)
	if err != nil {
		return nil, err
	}
	if status == "disabled" && target.IsAdmin() {
		n, err := s.Store.EscalatePendingApprovals(ctx, p.TenantID, memberID)
		if err != nil {
			return nil, err
		}
		if n > 0 {
			s.audit(ctx, p, "approval.escalated", "member", memberID, "allow",
				map[string]any{"count": n, "reason": "直属管理员被停用"})
		}
	}
	target.Status, target.PermEpoch = status, epoch
	s.audit(ctx, p, "member.status.update", "member", memberID, "allow",
		map[string]any{"status": status, "perm_epoch": epoch})
	v := viewOfMember(target)
	return &v, nil
}

// SetMemberManager：仅企业管理员可调整直属汇报关系。
func (s *Service) SetMemberManager(ctx context.Context, p domain.Principal, memberID, managerID string) (*MemberView, error) {
	if !p.IsEnterpriseAdmin() {
		return nil, Err(403, "SB-AUTHZ-1002", "仅企业管理员可以调整直属归属")
	}
	if !idgen.Valid(memberID) {
		return nil, ErrNotFound
	}
	if memberID == strings.TrimSpace(managerID) {
		return nil, Err(422, "SB-REQ-1002", "直属管理员不能是本人")
	}
	target, err := s.Store.MemberByID(ctx, p.TenantID, memberID)
	if err != nil {
		return nil, ErrNotFound
	}
	if managerID != "" {
		if !idgen.Valid(managerID) {
			return nil, Err(422, "SB-REQ-1002", "直属管理员不存在")
		}
		mgr, err := s.Store.MemberByID(ctx, p.TenantID, managerID)
		if err != nil || mgr.Status != "active" || !mgr.IsAdmin() {
			return nil, Err(422, "SB-REQ-1002", "直属管理员必须是激活的管理员")
		}
	}
	if err := s.Store.UpdateMemberManager(ctx, p.TenantID, memberID, managerID); err != nil {
		return nil, err
	}
	target.ManagerID = managerID
	target.ManagerName = s.managerName(ctx, p.TenantID, managerID)
	s.audit(ctx, p, "member.manager.update", "member", memberID, "allow", map[string]any{"manager_id": managerID})
	v := viewOfMember(target)
	return &v, nil
}

// ---------- 个人资料 ----------

// UpdateMyProfile 是个人资料入口：真实姓名/头像/团队名（仅管理员）都直接生效，不再走审批。
func (s *Service) UpdateMyProfile(ctx context.Context, p domain.Principal, in ProfileUpdateInput) (*MemberView, error) {
	current, err := s.Store.MemberByID(ctx, p.TenantID, p.MemberID)
	if err != nil {
		return nil, ErrNotFound
	}
	name := strings.TrimSpace(in.DisplayName)
	if name == "" {
		name = current.DisplayName
	}
	// 只改头像/团队名时传当前姓名即可；这里按「trim 后是否真的变化」判定。
	renaming := name != current.DisplayName
	if n := len([]rune(name)); n < 2 || n > 30 || reservedDisplayName(name) {
		return nil, Err(422, "SB-REQ-1002", "真实姓名需为 2~30 个字符，且不能冒充系统角色")
	}
	avatar := strings.TrimSpace(in.AvatarURL)
	if avatar != "" && !validAvatar(avatar) {
		return nil, Err(422, "SB-REQ-1002", "头像只支持预设标识（preset:xxx）或 http(s) 图片地址")
	}
	team := strings.TrimSpace(in.TeamName)
	if team != "" && !p.IsAdmin() {
		return nil, Err(403, "SB-AUTHZ-1002", "仅管理员可修改所属团队")
	}
	if team != "" && team != current.TeamName {
		// 团队名是审批路由与知识 ACL 的键：必须存在于权威字典，不能靠手敲。
		resolved, terr := s.ResolveTeamForWrite(ctx, p, team, false)
		if terr != nil {
			return nil, terr
		}
		team = resolved
	}
	if len([]rune(team)) > 40 {
		return nil, Err(422, "SB-REQ-1002", "团队名称不能超过 40 个字符")
	}

	if err := s.Store.UpdateMemberProfile(ctx, p.TenantID, p.MemberID, name, avatar, team); err != nil {
		return nil, ErrNotFound
	}
	updated, err := s.Store.MemberByID(ctx, p.TenantID, p.MemberID)
	if err != nil {
		return nil, ErrNotFound
	}
	action := "member.profile.update"
	detail := map[string]any{"display_name": name, "avatar_url": avatar, "team_name": team}
	if renaming {
		action = "member.name.update"
		detail["before_name"], detail["after_name"] = current.DisplayName, name
	}
	s.audit(ctx, p, action, "member", p.MemberID, "allow", detail)
	v := viewOfMember(updated)
	return &v, nil
}

type ProfileUpdateInput struct {
	DisplayName string `json:"display_name"`
	AvatarURL   string `json:"avatar_url"`
	TeamName    string `json:"team_name"`
}

// reservedDisplayName 拦截冒充系统角色的保留词（强实名防社工）。
func reservedDisplayName(name string) bool {
	for _, bad := range []string{"企业管理员", "团队管理员", "系统管理员", "超级管理员", "系统", "admin", "root"} {
		if strings.EqualFold(strings.TrimSpace(name), bad) {
			return true
		}
	}
	return false
}

// validAvatar 只放行预设标识与 http(s) 地址，明确拒绝 javascript:/data: 等可执行协议。
func validAvatar(v string) bool {
	if len(v) > 512 {
		return false
	}
	if strings.HasPrefix(v, "preset:") {
		name := strings.TrimPrefix(v, "preset:")
		if name == "" || len(name) > 32 {
			return false
		}
		for _, r := range name {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
				return false
			}
		}
		return true
	}
	low := strings.ToLower(v)
	if !strings.HasPrefix(low, "http://") && !strings.HasPrefix(low, "https://") {
		return false
	}
	return !strings.ContainsAny(v, " \t\r\n\"<>")
}

// DirectoryMember 是通讯录对外暴露的最小字段集（绝不含权限/密码/epoch）。
type DirectoryMember struct {
	ID          string   `json:"id"`
	DisplayName string   `json:"display_name"`
	Email       string   `json:"email,omitempty"`
	AvatarURL   string   `json:"avatar_url"`
	PrimaryRole string   `json:"primary_role"`
	TeamName    string   `json:"team_name"`
	ManagerID   string   `json:"manager_id,omitempty"`
	DeptIDs     []string `json:"dept_ids"`
}

// DirectoryMembers 供「指定成员共享」与审计页姓名翻译使用：任意登录成员可读。
func (s *Service) DirectoryMembers(ctx context.Context, p domain.Principal) ([]DirectoryMember, error) {
	all, err := s.Store.ListMembers(ctx, p.TenantID)
	if err != nil {
		return nil, err
	}
	out := make([]DirectoryMember, 0, len(all))
	for i := range all {
		m := &all[i]
		if m.Status != "active" {
			continue
		}
		out = append(out, DirectoryMember{ID: m.ID, DisplayName: m.DisplayName, Email: m.Email,
			AvatarURL: m.AvatarURL, PrimaryRole: m.PrimaryRole(), TeamName: m.TeamName,
			ManagerID: m.ManagerID, DeptIDs: m.DeptIDs})
	}
	return out, nil
}

// ---------- Agent 删除 ----------

// DeleteAgent：本人草稿/被驳回可直删；已上线/审批中需要 employee.delete 开关，否则转审批。
func (s *Service) DeleteAgent(ctx context.Context, p domain.Principal, id string) error {
	emp, err := s.Store.GetEmployee(ctx, p.TenantID, id)
	if err != nil {
		return ErrNotFound
	}
	orphan := emp.OwnerID == p.MemberID || s.canGovernAgent(ctx, p, emp)
	if !orphan {
		return ErrNotFound
	}
	draftLike := emp.Status == domain.StatusDraft || emp.Status == domain.StatusRejected
	if !draftLike && !s.Authz.Check(ctx, p, domain.PermEmployeeDelete, nil).Allowed {
		return ErrRequiresApproval(domain.PermEmployeeDelete, "", "删除或下线 Agent")
	}
	if err := s.Store.DeleteEmployee(ctx, p.TenantID, id); err != nil {
		return err
	}
	s.audit(ctx, p, "employee.delete", "employee", id, "allow",
		map[string]any{"name": emp.Name, "status": emp.Status, "owner_id": emp.OwnerID})
	return nil
}

// ---------- 撤回申请 ----------

// CancelApproval 仅申请人可撤回；发布申请撤回后 Agent 退回草稿。
func (s *Service) CancelApproval(ctx context.Context, p domain.Principal, id string) (*domain.Approval, error) {
	ap, err := s.Store.GetApproval(ctx, p.TenantID, id)
	if err != nil {
		return nil, ErrNotFound
	}
	if ap.ApplicantID != p.MemberID {
		return nil, ErrNotFound
	}
	ok, err := s.Store.CancelApproval(ctx, p.TenantID, id, p.MemberID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, Err(409, "SB-CP-1004", "申请单已处理，无法撤回")
	}
	if ap.Kind == kindPublish {
		// 撤回后 Agent 必须退出 pending_approval，否则用户改完也提不了新申请（不能吞错）。
		ok, err := s.Store.UpdateEmployeeStatus(ctx, ap.TargetID, domain.StatusPendingApproval, domain.StatusDraft)
		if err != nil {
			return nil, err
		}
		if !ok {
			s.Log.Warn("cancel approval: agent status race", "approval", id, "employee", ap.TargetID)
		}
	}
	s.audit(ctx, p, "approval.cancel", ap.TargetType, ap.TargetID, "allow", map[string]any{"approval_id": id, "kind": ap.Kind})
	return s.Store.GetApproval(ctx, p.TenantID, id)
}

// ---------- 我的记忆（长期用户记忆） ----------

// MyMemories 返回我自己的长期记忆（跨 Agent 或指定 Agent）。
// 只按 p.MemberID 过滤：任何人都不可能看到别人的记忆。
func (s *Service) MyMemories(ctx context.Context, p domain.Principal, agentID string) ([]ports.UserMemory, error) {
	if p.MemberID == "" {
		return nil, Err(403, "SB-AUTHZ-1001", "缺少成员身份")
	}
	if s.RT == nil {
		return nil, Err(503, "SB-RUN-1001", "运行服务不可用")
	}
	list, err := s.RT.ListUserMemories(ctx, p.TenantID, p.MemberID, agentID)
	if err != nil {
		return nil, Err(503, "SB-RUN-1001", "读取记忆失败："+err.Error())
	}
	return list, nil
}

// DeleteMyMemory 删一条（id 非空）或清空某 Agent 下自己的全部记忆。
func (s *Service) DeleteMyMemory(ctx context.Context, p domain.Principal, id, agentID string) (bool, int64, error) {
	if p.MemberID == "" {
		return false, 0, Err(403, "SB-AUTHZ-1001", "缺少成员身份")
	}
	// `id=all` 是「清空该 Agent 下我的全部记忆」的显式写法（与 OpenAPI 文档一致）。
	if id == "all" {
		id = ""
	}
	if id == "" && agentID == "" {
		return false, 0, Err(422, "SB-REQ-1001", "id 与 agent_id 至少要有一个")
	}
	if s.RT == nil {
		return false, 0, Err(503, "SB-RUN-1001", "运行服务不可用")
	}
	deleted, cleared, err := s.RT.DeleteUserMemory(ctx, p.TenantID, p.MemberID, id, agentID)
	if err != nil {
		return false, 0, Err(503, "SB-RUN-1001", "删除记忆失败："+err.Error())
	}
	s.audit(ctx, p, "memory.delete", "user_memory", id, "allow", map[string]any{"agent_id": agentID, "cleared": cleared})
	return deleted, cleared, nil
}
