package app

import (
	"context"
	"strings"

	"staffbot/services/control-plane/domain"
)

// Skills 是控制面的技能端口（实现在 adapters/capclient，装配根注入）。
type Skills interface {
	ListSkills(ctx context.Context, tenantID string, names []string) ([]SkillView, error)
	GetSkill(ctx context.Context, tenantID, name string) (*SkillView, error)
	UpsertSkill(ctx context.Context, tenantID string, sk SkillView, actorID string) error
	DeleteSkill(ctx context.Context, tenantID, name, actorID string) (bool, error)
}

// SkillView 是控制台视图（列表不带 body）。
type SkillView struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Version     string `json:"version,omitempty"`
	Body        string `json:"body,omitempty"`
}

// ListSkills：读接口对所有登录成员开放（选 Agent 时要能挑技能）。
func (s *Service) ListSkills(ctx context.Context, p domain.Principal) ([]SkillView, error) {
	if s.Skills == nil {
		return []SkillView{}, nil
	}
	return s.Skills.ListSkills(ctx, p.TenantID, nil)
}

func (s *Service) GetSkill(ctx context.Context, p domain.Principal, name string) (*SkillView, error) {
	if s.Skills == nil {
		return nil, Err(503, "SB-CAP-1001", "技能服务未启用（未配置 capability-hub）")
	}
	sk, err := s.Skills.GetSkill(ctx, p.TenantID, name)
	if err != nil {
		return nil, Err(404, "SB-CAP-1002", "技能不存在")
	}
	return sk, nil
}

// UpsertSkill：写接口必须持 workspace.employee_govern（技能是租户级共享资产）。
func (s *Service) UpsertSkill(ctx context.Context, p domain.Principal, sk SkillView) error {
	if err := s.gate(ctx, p, domain.PermEmployeeGovern, "", "", "", ""); err != nil {
		return err
	}
	if s.Skills == nil {
		return Err(503, "SB-CAP-1001", "技能服务未启用（未配置 capability-hub）")
	}
	if strings.TrimSpace(sk.Name) == "" || strings.TrimSpace(sk.Description) == "" || strings.TrimSpace(sk.Body) == "" {
		return Err(422, "SB-CAP-1003", "name / description / body 都必填")
	}
	if err := s.Skills.UpsertSkill(ctx, p.TenantID, sk, p.MemberID); err != nil {
		return Err(422, "SB-CAP-1004", "技能保存失败："+err.Error())
	}
	s.audit(ctx, p, "skill.upsert", "skill", sk.Name, "allow", map[string]any{"version": sk.Version})
	return nil
}

func (s *Service) DeleteSkill(ctx context.Context, p domain.Principal, name string) (bool, error) {
	if err := s.gate(ctx, p, domain.PermEmployeeGovern, "", "", "", ""); err != nil {
		return false, err
	}
	if s.Skills == nil {
		return false, Err(503, "SB-CAP-1001", "技能服务未启用（未配置 capability-hub）")
	}
	ok, err := s.Skills.DeleteSkill(ctx, p.TenantID, name, p.MemberID)
	if err != nil {
		return false, Err(503, "SB-CAP-1005", "技能删除失败："+err.Error())
	}
	s.audit(ctx, p, "skill.delete", "skill", name, "allow", nil)
	return ok, nil
}
