package app

import (
	"context"
	"regexp"
	"sort"
	"strings"

	"staffbot/services/capability-hub/domain"
	"staffbot/services/capability-hub/ports"
)

// skillNameRe 是 Skill 名的唯一约束（也是 URL 路径段，必须保守）。
var skillNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// maxSkillBodyBytes 是 SKILL.md 的上限：正文会被塞进模型上下文，太大会挤掉对话。
const maxSkillBodyBytes = 256 * 1024

// ListSkills 只返回轻量信息（name/description/version），不加载正文。
// names 非空时按白名单过滤（AgentSpec.skills），空表示租户全量（控制台选择器用）。
func (s *Service) ListSkills(ctx context.Context, tenantID string, names []string) ([]ports.Skill, error) {
	if tenantID == "" {
		return nil, domain.Business("缺少 tenant_id")
	}
	return s.Store.ListSkills(ctx, tenantID, names)
}

// GetSkill 取 SKILL.md 正文；tenant/name 不合法或不存在一律 ErrNotFound（不泄露存在性）。
func (s *Service) GetSkill(ctx context.Context, tenantID, name string) (*ports.Skill, error) {
	if tenantID == "" || !skillNameRe.MatchString(name) {
		return nil, domain.ErrNotFound
	}
	sk, err := s.Store.GetSkill(ctx, tenantID, name)
	if err != nil {
		return nil, err
	}
	if len(sk.Body) > maxSkillBodyBytes {
		// 截断而不是拒绝：技能正文是给人/模型看的说明，去掉尾部比「整个读不到」更有用。
		cut := maxSkillBodyBytes
		for cut > 0 && !utf8Start(sk.Body[cut]) {
			cut--
		}
		sk.Body = sk.Body[:cut] + "\n…（SKILL.md 超过 256KB，已截断）"
	}
	return sk, nil
}

// UpsertSkill 校验后落库（name 规则 + 正文上限）。
func (s *Service) UpsertSkill(ctx context.Context, sk *ports.Skill) error {
	if sk == nil || sk.TenantID == "" {
		return domain.Business("缺少 tenant_id")
	}
	if !skillNameRe.MatchString(sk.Name) {
		return domain.Business("技能名只能是小写字母/数字/-/_，且以字母或数字开头（≤64 字符）")
	}
	if strings.TrimSpace(sk.Description) == "" {
		return domain.Business("description 必填：说明什么时候该用这个技能")
	}
	if strings.TrimSpace(sk.Body) == "" {
		return domain.Business("body 必填：SKILL.md 正文")
	}
	if sk.Version == "" {
		sk.Version = "v1"
	}
	return s.Store.UpsertSkill(ctx, sk)
}

func (s *Service) DeleteSkill(ctx context.Context, tenantID, name string) (bool, error) {
	if tenantID == "" {
		return false, domain.Business("缺少 tenant_id")
	}
	return s.Store.DeleteSkill(ctx, tenantID, name)
}

// SearchTools 在「授权清单内」的工具里按关键词打分取 Top-K。
// allowed 为空表示不限（控制台目录用）；非空时先过滤再搜，防止模型探测未授权工具。
func (s *Service) SearchTools(query string, allowed []string, topK int) []domain.Tool {
	if !s.Enabled {
		return nil
	}
	if topK <= 0 {
		topK = 10
	}
	// 目录检索语义：allowed 为空表示「搜全目录」（这是工具发现，不是装配）。
	tools := s.ListTools(allowed)
	if len(allowed) == 0 {
		tools = domain.Tools()
	}
	tokens := strings.Fields(strings.ToLower(strings.TrimSpace(query)))
	type scored struct {
		tool  domain.Tool
		score int
		order int
	}
	list := make([]scored, 0, len(tools))
	for i, t := range tools {
		score := 0
		if len(tokens) == 0 {
			score = 1
		}
		name, desc := strings.ToLower(t.Name), strings.ToLower(t.Description)
		for _, tok := range tokens {
			if strings.Contains(name, tok) {
				score += 3
			}
			if strings.Contains(desc, tok) {
				score++
			}
		}
		if score > 0 {
			list = append(list, scored{tool: t, score: score, order: i})
		}
	}
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].score != list[j].score {
			return list[i].score > list[j].score
		}
		return list[i].order < list[j].order
	})
	if len(list) > topK {
		list = list[:topK]
	}
	out := make([]domain.Tool, 0, len(list))
	for _, it := range list {
		out = append(out, it.tool)
	}
	return out
}

// utf8Start 判断是否是 UTF-8 的起始字节（截断时避免切半个汉字）。
func utf8Start(b byte) bool { return b&0xC0 != 0x80 }
