package app

import (
	"context"
	"errors"
	"strings"

	"golang.org/x/crypto/bcrypt"

	"staffbot/kit/idgen"
	"staffbot/services/control-plane/domain"
)

// 统一认证：邮箱 + 密码登录、自助注册、修改密码（契约 §3.2）。
// 密码只以 bcrypt 摘要存库，禁止出现在响应、日志、审计与 trace（AGENTS §5.13）。

const (
	passwordMin = 8
	passwordMax = 72 // bcrypt 上限
)

func normalizeEmail(email string) string { return strings.ToLower(strings.TrimSpace(email)) }

func validEmail(email string) bool {
	if email == "" || len(email) > 254 {
		return false
	}
	at := strings.Index(email, "@")
	return at > 0 && at < len(email)-1 && !strings.ContainsAny(email, " \t\r\n")
}

func validPassword(pw string) bool { return len(pw) >= passwordMin && len(pw) <= passwordMax }

// sessionOf 签发 Token 并聚合同一会话所需的身份信息（供前端按 is_admin 渲染导航）。
func (s *Service) sessionOf(ctx context.Context, m *domain.Member) (*LoginResult, error) {
	keys, err := s.Authz.Permissions(ctx, principalOf(m))
	if err != nil {
		return nil, err
	}
	exp := s.Now().Add(s.JWT.TTL).Unix()
	token := s.JWT.Sign(jwtClaims(m, exp))
	return &LoginResult{
		Token: token, Member: viewOfMember(m), PermissionKeys: keys,
		IsAdmin: m.IsAdmin(), IsEnterpriseAdmin: m.IsEnterpriseAdmin(), PrimaryRole: m.PrimaryRole(),
		ExpiresAt: exp,
	}, nil
}

// Login 校验邮箱密码并签发会话；账号不存在与密码错误统一返回 401（防枚举）。
func (s *Service) Login(ctx context.Context, email, password string) (*LoginResult, error) {
	email = normalizeEmail(email)
	if email == "" || password == "" {
		return nil, Err(401, "SB-AUTH-1001", "账号或密码错误")
	}
	m, err := s.Store.MemberByEmail(ctx, s.Tenant, email)
	if err != nil || m.PasswordHash == "" || bcrypt.CompareHashAndPassword([]byte(m.PasswordHash), []byte(password)) != nil {
		return nil, Err(401, "SB-AUTH-1001", "账号或密码错误")
	}
	if m.Status != "active" {
		return nil, Err(403, "SB-AUTH-1004", "账号已被停用，请联系管理员")
	}
	res, err := s.sessionOf(ctx, m)
	if err != nil {
		return nil, err
	}
	s.audit(ctx, principalOf(m), "auth.login", "member", m.ID, "allow", nil)
	return res, nil
}

// Register 自助注册普通用户（默认 member 角色）。
// teamName 为可变参数以保持既有三参调用（单测/E2E）零改动；非空时必须命中 cp.team。
func (s *Service) Register(ctx context.Context, email, password, displayName string, teamName ...string) (*LoginResult, error) {
	email = normalizeEmail(email)
	displayName = strings.TrimSpace(displayName)
	if !validEmail(email) {
		return nil, Err(422, "SB-REQ-1002", "邮箱格式不正确")
	}
	if !validPassword(password) {
		return nil, Err(422, "SB-REQ-1002", "密码长度需为 8~72 位")
	}
	// 企业强实名：注册真实姓名必填（2~30 字），不再用邮箱前缀敷衍。
	if n := len([]rune(displayName)); n < 2 || n > 30 || reservedDisplayName(displayName) {
		return nil, Err(422, "SB-REQ-1002", "请填写 2~30 字的真实姓名，且不能冒充系统角色")
	}
	// 注册只能加入管理员已创建的标准分组（allowCreate=false），杜绝手敲 test1。
	team := ""
	if len(teamName) > 0 {
		team = teamName[0]
	}
	anon := domain.Principal{TenantID: s.Tenant}
	resolvedTeam, err := s.ResolveTeamForWrite(ctx, anon, team, false)
	if err != nil {
		return nil, err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return nil, err
	}
	m := &domain.Member{
		ID: idgen.New(), TenantID: s.Tenant, Email: email, DisplayName: displayName,
		Roles: []string{domain.RoleMember}, PermEpoch: 1, Status: "active", PasswordHash: string(hash),
		TeamName: resolvedTeam,
	}
	if err := s.Store.CreateMember(ctx, m, []string{domain.RoleMember}, ""); err != nil {
		if errors.Is(err, domain.ErrConflict) {
			return nil, Err(409, "SB-AUTH-1006", "该邮箱已被注册")
		}
		return nil, err
	}
	res, err := s.sessionOf(ctx, m)
	if err != nil {
		return nil, err
	}
	s.audit(ctx, principalOf(m), "auth.register", "member", m.ID, "allow", nil)
	return res, nil
}

// ChangePassword 校验原密码后更新摘要；不递增 perm_epoch（沿用当前会话）。
func (s *Service) ChangePassword(ctx context.Context, p domain.Principal, oldPassword, newPassword string) error {
	if !validPassword(newPassword) {
		return Err(422, "SB-REQ-1002", "密码长度需为 8~72 位")
	}
	m, err := s.Store.MemberByID(ctx, p.TenantID, p.MemberID)
	if err != nil {
		return ErrNotFound
	}
	if m.PasswordHash == "" || bcrypt.CompareHashAndPassword([]byte(m.PasswordHash), []byte(oldPassword)) != nil {
		return Err(400, "SB-AUTH-1007", "原密码不正确")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(newPassword), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	if err := s.Store.UpdateMemberPassword(ctx, p.TenantID, p.MemberID, string(hash)); err != nil {
		return err
	}
	s.audit(ctx, p, "auth.password.change", "member", p.MemberID, "allow", nil)
	return nil
}
