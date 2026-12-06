package app

import (
	"context"
	"errors"
	"strings"

	"staffbot/kit/idgen"
	"staffbot/services/control-plane/domain"
)

// 分组字典（cp.team）的业务层：
//   - 任何登录成员可读（注册页无 Token 走 AnonymousTeams）；
//   - 只有持有 member.manage 的人能增改；删除仅企业管理员；
//   - 写入一律过 domain.ValidateTeamName + 字典存在性校验，杜绝 test1 这类手敲脏值。

// ListTeams 供任意登录成员读取标准分组（成员编辑、个人资料、成员页筛选）。
func (s *Service) ListTeams(ctx context.Context, p domain.Principal) ([]domain.Team, error) {
	return s.Store.ListTeams(ctx, p.TenantID)
}

// AnonymousTeams 供注册页（未登录）读取标准分组名与描述，只暴露公开字段。
// AnonymousTeams 是注册页（未登录）的团队下拉。
//
// 它没有调用方身份，只能用进程级租户（本部署单租户）。库里一旦真的出现第二个租户，
// 继续按进程租户返回就等于把租户 A 的团队名发给租户 B 的注册者 —— 宁可空着。
func (s *Service) AnonymousTeams(ctx context.Context) ([]DirectoryTeam, error) {
	if n, err := s.Store.CountTenants(ctx); err == nil && n > 1 {
		s.Log.Warn("anonymous teams disabled: multiple tenants detected", "tenants", n)
		return []DirectoryTeam{}, nil
	}
	all, err := s.Store.ListTeams(ctx, s.Tenant)
	if err != nil {
		return nil, err
	}
	out := make([]DirectoryTeam, 0, len(all))
	for _, t := range all {
		out = append(out, DirectoryTeam{Name: t.Name, Description: t.Description, MemberCount: t.MemberCount})
	}
	return out, nil
}

// DirectoryTeam 是注册页可读的最小分组视图（不含负责人等内部信息）。
type DirectoryTeam struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	MemberCount int    `json:"member_count"`
}

type TeamInput struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	LeaderID    string `json:"leader_id"`
}

// CreateTeam：管理员创建标准分组；重名返回 409。
func (s *Service) CreateTeam(ctx context.Context, p domain.Principal, in TeamInput) (*domain.Team, error) {
	if err := s.gate(ctx, p, domain.PermMemberManage, "", "", "", ""); err != nil {
		return nil, err
	}
	name := domain.NormalizeTeamName(in.Name)
	if err := domain.ValidateTeamName(name); err != nil {
		return nil, teamErr(err)
	}
	if in.LeaderID != "" {
		leader, err := s.Store.MemberByID(ctx, p.TenantID, in.LeaderID)
		if err != nil || leader.Status != "active" {
			return nil, Err(422, "SB-REQ-1002", "分组负责人必须是激活成员")
		}
	}
	t := &domain.Team{ID: idgen.New(), TenantID: p.TenantID, Name: name,
		Description: strings.TrimSpace(in.Description), LeaderID: in.LeaderID}
	if err := s.Store.CreateTeam(ctx, t); err != nil {
		if errors.Is(err, domain.ErrConflict) {
			return nil, Err(409, "SB-CP-1002", "同名分组已存在")
		}
		return nil, err
	}
	s.audit(ctx, p, "team.create", "team", t.ID, "allow", map[string]any{"name": name})
	return s.Store.TeamByName(ctx, p.TenantID, name)
}

// UpdateTeam：改描述/负责人；若同时改名则级联更新成员归属。
func (s *Service) UpdateTeam(ctx context.Context, p domain.Principal, id string, in TeamInput) (*domain.Team, error) {
	if err := s.gate(ctx, p, domain.PermMemberManage, "", "", "", ""); err != nil {
		return nil, err
	}
	current, err := s.teamByID(ctx, p.TenantID, id)
	if err != nil {
		return nil, err
	}
	newName := domain.NormalizeTeamName(in.Name)
	if newName == "" {
		newName = current.Name
	}
	if err := domain.ValidateTeamName(newName); err != nil {
		return nil, teamErr(err)
	}
	if in.LeaderID != "" {
		leader, err := s.Store.MemberByID(ctx, p.TenantID, in.LeaderID)
		if err != nil || leader.Status != "active" {
			return nil, Err(422, "SB-REQ-1002", "分组负责人必须是激活成员")
		}
	}
	if newName != current.Name {
		if _, err := s.Store.TeamByName(ctx, p.TenantID, newName); err == nil {
			return nil, Err(409, "SB-CP-1002", "同名分组已存在")
		}
		if err := s.Store.RenameTeamCascade(ctx, p.TenantID, current.Name, newName); err != nil {
			return nil, err
		}
		s.audit(ctx, p, "team.update", "team", id, "allow",
			map[string]any{"before_name": current.Name, "after_name": newName})
	}
	if _, err := s.Store.UpdateTeam(ctx, &domain.Team{ID: id, TenantID: p.TenantID,
		Description: strings.TrimSpace(in.Description), LeaderID: in.LeaderID}); err != nil {
		return nil, err
	}
	return s.Store.TeamByName(ctx, p.TenantID, newName)
}

// DeleteTeam：仅企业管理员；非空分组必须带 transfer_to 一起迁移。
func (s *Service) DeleteTeam(ctx context.Context, p domain.Principal, id, transferTo string) error {
	if !p.IsEnterpriseAdmin() {
		return Err(403, "SB-AUTHZ-1002", "仅企业管理员可以删除分组")
	}
	current, err := s.teamByID(ctx, p.TenantID, id)
	if err != nil {
		return err
	}
	n, err := s.Store.CountTeamMembers(ctx, p.TenantID, current.Name)
	if err != nil {
		return err
	}
	moved := int64(0)
	if n > 0 {
		target := domain.NormalizeTeamName(transferTo)
		if target == "" {
			return Err(409, "SB-CP-1009", "该分组下仍有成员，请先迁移成员")
		}
		if _, err := s.Store.TeamByName(ctx, p.TenantID, target); err != nil {
			return Err(422, "SB-REQ-1002", "迁移目标分组不存在")
		}
		if moved, err = s.Store.MoveMembersToTeam(ctx, p.TenantID, current.Name, target); err != nil {
			return err
		}
	}
	if err := s.Store.DeleteTeam(ctx, p.TenantID, id); err != nil {
		// 预检与删除之间夹了并发写入时，事务里的复查会返回 ErrConflict：
		// 这里必须给出与预检一致的 409，而不是让 FK/唯一键错误冒成 500。
		if errors.Is(err, domain.ErrConflict) {
			return Err(409, "SB-CP-1009", "该分组下仍有成员，请先迁移后再试")
		}
		return err
	}
	s.audit(ctx, p, "team.delete", "team", id, "allow",
		map[string]any{"name": current.Name, "moved": moved, "to": transferTo})
	return nil
}

func (s *Service) teamByID(ctx context.Context, tenantID, id string) (*domain.Team, error) {
	all, err := s.Store.ListTeams(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	for i := range all {
		if all[i].ID == id {
			return &all[i], nil
		}
	}
	return nil, ErrNotFound
}

// ResolveTeamForWrite 是「写成员分组」的唯一入口：
// 已存在 → 返回规范名；管理员勾了「新建」且不存在 → 建组；其余 → 422 引导去选标准分组。
func (s *Service) ResolveTeamForWrite(ctx context.Context, p domain.Principal, raw string, allowCreate bool) (string, error) {
	name := domain.NormalizeTeamName(raw)
	if name == "" {
		return "", nil
	}
	if err := domain.ValidateTeamName(name); err != nil {
		return "", teamErr(err)
	}
	if _, err := s.Store.TeamByName(ctx, p.TenantID, name); err == nil {
		return name, nil
	}
	if !allowCreate {
		return "", teamErr(domain.ErrTeamUnknown)
	}
	t := &domain.Team{ID: idgen.New(), TenantID: p.TenantID, Name: name}
	if err := s.Store.CreateTeam(ctx, t); err != nil {
		if errors.Is(err, domain.ErrConflict) {
			return name, nil
		}
		return "", err
	}
	s.audit(ctx, p, "team.create", "team", t.ID, "allow", map[string]any{"name": name, "inline": true})
	return name, nil
}

// SetMemberTeam 管理员调整成员分组（成员编辑抽屉 / 「改组」接口）。
func (s *Service) SetMemberTeam(ctx context.Context, p domain.Principal, memberID, teamName string, createTeam bool) (*MemberView, error) {
	if err := s.gate(ctx, p, domain.PermMemberManage, "", "", "", ""); err != nil {
		return nil, err
	}
	if !idgen.Valid(memberID) {
		return nil, ErrNotFound
	}
	target, err := s.Store.MemberByID(ctx, p.TenantID, memberID)
	if err != nil {
		return nil, ErrNotFound
	}
	if !p.IsEnterpriseAdmin() {
		if !s.canViewMember(p, target) || target.IsAdmin() {
			return nil, Err(403, "SB-AUTHZ-1002", "仅可调整归属本人的普通成员分组")
		}
	}
	name, err := s.ResolveTeamForWrite(ctx, p, teamName, createTeam)
	if err != nil {
		return nil, err
	}
	if err := s.Store.UpdateMemberTeam(ctx, p.TenantID, memberID, name); err != nil {
		return nil, err
	}
	target.TeamName = name
	s.audit(ctx, p, "member.team.update", "member", memberID, "allow", map[string]any{"team_name": name})
	v := viewOfMember(target)
	return &v, nil
}

// teamErr 把 domain.TeamError 映射成稳定 AppError（保留原错误码）。
func teamErr(err error) error {
	var te *domain.TeamError
	if errors.As(err, &te) {
		status := 422
		if te.Code == "SB-CP-1009" {
			status = 409
		}
		return Err(status, te.Code, te.Message)
	}
	return err
}
