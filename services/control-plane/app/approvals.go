package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"staffbot/contracts/dsl"
	"staffbot/kit/idgen"
	"staffbot/services/control-plane/domain"
)

// 审批闭环：只有三类申请（employee_publish / channel_bind / access_share），单步决策。

const (
	kindPublish = "employee_publish"
	kindChannel = "channel_bind"
	kindShare   = "access_share"
)

// SubmitApproval 是发布审批入口：生成不可变版本 → 建申请单 → Agent 进入 pending_approval。
func (s *Service) SubmitApproval(ctx context.Context, p domain.Principal, employeeID, comment string) (*domain.Approval, error) {
	if err := s.canEdit(ctx, p, employeeID); err != nil {
		return nil, err
	}
	emp, err := s.Store.GetEmployee(ctx, p.TenantID, employeeID)
	if err != nil {
		return nil, ErrNotFound
	}
	if emp.Status == domain.StatusPendingApproval {
		return nil, Err(409, "SB-CP-1002", "该 Agent 已提交发布审批")
	}
	if list, err := s.Store.ListApprovals(ctx, p.TenantID, "", "", "pending"); err == nil {
		for _, a := range list {
			if a.TargetID == employeeID && a.Kind == kindPublish {
				return nil, Err(409, "SB-CP-1002", "已有待审批的发布申请")
			}
		}
	}
	v, err := s.CreateVersion(ctx, p, employeeID)
	if err != nil {
		return nil, err
	}
	payload, _ := json.Marshal(map[string]any{
		"version_id": v.ID, "dsl_hash": v.DSLHash, "version": v.Version, "comment": comment,
		"knowledge": knowledgeSummary(v.DSL),
	})
	ap := &domain.Approval{ID: idgen.New(), TenantID: p.TenantID, Kind: kindPublish,
		ApplicantID: p.MemberID, TargetType: "employee", TargetID: employeeID, Payload: payload, Status: "pending"}
	if err := s.assignApprover(ctx, p, ap); err != nil {
		return nil, err
	}
	if err := s.Store.CreateApproval(ctx, ap); err != nil {
		if errors.Is(err, domain.ErrConflict) {
			return nil, Err(409, "SB-CP-1002", "已有待审批的发布申请")
		}
		return nil, err
	}
	if ok, err := s.Store.UpdateEmployeeStatus(ctx, employeeID, emp.Status, domain.StatusPendingApproval); err != nil || !ok {
		return nil, ErrConflictA
	}
	s.audit(ctx, p, "approval.submit", "employee", employeeID, "allow",
		map[string]any{"approval_id": ap.ID, "version": v.Version, "assignee": ap.AssigneeID})
	out, err := s.Store.GetApproval(ctx, p.TenantID, ap.ID)
	if err == nil {
		s.notifyApprovalAsync(p, out, "created")
	}
	return out, err
}

// Publish 直接发布：需要 employee.publish 权限；关闭时返回 SB-AUTHZ-1010 引导走发布审批。
func (s *Service) Publish(ctx context.Context, p domain.Principal, employeeID, dslHash, versionID string) (*domain.Employee, error) {
	if err := s.gate(ctx, p, domain.PermEmployeePublish, kindPublish, "直接发布上线 Agent", "employee", employeeID); err != nil {
		return nil, err
	}
	emp, err := s.Store.GetEmployee(ctx, p.TenantID, employeeID)
	if err != nil {
		return nil, ErrNotFound
	}
	v, err := s.Store.GetVersion(ctx, employeeID, versionID)
	if err != nil {
		return nil, Err(422, "SB-EMP-1006", "版本不存在")
	}
	if dslHash != "" && v.DSLHash != dslHash {
		return nil, Err(409, "SB-DSL-1010", "dsl_hash 与版本不一致")
	}
	if _, err := s.Store.SetEmployeePublished(ctx, employeeID, v.ID); err != nil {
		return nil, err
	}
	s.audit(ctx, p, "employee.publish", "employee", employeeID, "allow", map[string]any{"version_id": v.ID})
	return s.Store.GetEmployee(ctx, p.TenantID, emp.ID)
}

// ListApprovals 四态：mine（我发起）/ todo（待我审批）/ handled（我已处理）/ records（企业管理员全量）。
// 兼容旧 scope=all（映射为 todo）。
func (s *Service) ListApprovals(ctx context.Context, p domain.Principal, status, scope string) ([]domain.Approval, error) {
	if scope == "" {
		scope = "mine"
	}
	if scope == "all" {
		scope = "todo"
	}
	switch scope {
	case "mine":
		return s.Store.ListApprovals(ctx, p.TenantID, p.MemberID, "", status)
	case "todo":
		if err := s.gate(ctx, p, domain.PermApprovalDecide, "", "", "", ""); err != nil {
			return nil, err
		}
		assignee := ""
		if !p.IsEnterpriseAdmin() {
			assignee = p.MemberID
		}
		return s.Store.ListApprovals(ctx, p.TenantID, "", assignee, "pending")
	case "handled":
		if err := s.gate(ctx, p, domain.PermApprovalDecide, "", "", "", ""); err != nil {
			return nil, err
		}
		return s.Store.ListApprovalsHandledBy(ctx, p.TenantID, p.MemberID, 200)
	case "records":
		if !p.IsEnterpriseAdmin() {
			return nil, Err(403, "SB-AUTHZ-1002", "仅企业管理员可查看全企业记录")
		}
		return s.Store.ListApprovals(ctx, p.TenantID, "", "", status)
	}
	return nil, Err(422, "SB-REQ-1002", "scope 只能是 mine|todo|handled|records")
}

type ApprovalCreateInput struct {
	Kind       string         `json:"kind"`
	TargetType string         `json:"target_type"`
	TargetID   string         `json:"target_id"`
	Payload    map[string]any `json:"payload"`
}

// CreateApproval 受理三类申请：发布 / 渠道绑定 / 共享。
func (s *Service) CreateApproval(ctx context.Context, p domain.Principal, in ApprovalCreateInput) (*domain.Approval, error) {
	switch in.Kind {
	case kindPublish:
		comment, _ := in.Payload["comment"].(string)
		return s.SubmitApproval(ctx, p, in.TargetID, comment)
	case kindChannel, kindShare:
	default:
		return nil, Err(422, "SB-CP-1003", "不支持的申请类型："+in.Kind)
	}

	if in.TargetID != "" && !idgen.Valid(in.TargetID) {
		return nil, Err(422, "SB-REQ-1002", "target_id 不是合法 id")
	}
	ap := &domain.Approval{ID: idgen.New(), TenantID: p.TenantID, Kind: in.Kind, ApplicantID: p.MemberID,
		TargetType: in.TargetType, TargetID: in.TargetID, Status: "pending"}

	switch in.Kind {
	case kindChannel:
		if err := s.canEdit(ctx, p, in.TargetID); err != nil {
			return nil, err
		}
		ids, _ := in.Payload["channel_ids"].([]any)
		channels := make([]string, 0, len(ids))
		for _, v := range ids {
			if id, ok := v.(string); ok && id != "" {
				channels = append(channels, id)
			}
		}
		if len(channels) == 0 {
			return nil, Err(422, "SB-REQ-1002", "channel_ids 不能为空")
		}
		for _, cid := range channels {
			if !idgen.Valid(cid) {
				return nil, Err(422, "SB-REQ-1002", "channel_ids 里有非法 id："+cid)
			}
		}
		rule := in.Payload["trigger_rule"]
		raw, _ := json.Marshal(map[string]any{"channel_ids": channels, "trigger_rule": rule})
		ap.TargetType, ap.Payload = "employee", raw

	case kindShare:
		if err := s.canEdit(ctx, p, in.TargetID); err != nil {
			return nil, err
		}
		scope, _ := in.Payload["visibility_scope"].(string)
		if scope != "specific" && scope != "team" && scope != "all" {
			return nil, Err(422, "SB-REQ-1002", "共享审批的 visibility_scope 只能是 specific | team | all")
		}
		if acl := aclFromPayload(in.Payload["acl"]); len(acl) > 0 {
			if err := domain.ValidateACL(acl); err != nil {
				return nil, Err(422, "SB-REQ-1002", "共享授权条目非法（subject_type/effect/permissions 必须是已知取值）")
			}
		}
		payloadMap := map[string]any{"visibility_scope": scope, "acl": in.Payload["acl"]}
		if r, _ := in.Payload["reason"].(string); strings.TrimSpace(r) != "" {
			payloadMap["reason"] = strings.TrimSpace(r)
		}
		if scope == "team" {
			applicant, err := s.Store.MemberByID(ctx, p.TenantID, p.MemberID)
			if err != nil {
				return nil, ErrNotFound
			}
			leaderID := applicant.ManagerID
			if applicant.IsAdmin() {
				leaderID = applicant.ID
			}
			if leaderID == "" {
				return nil, Err(422, "SB-REQ-1002", "您尚未加入任何团队（未分配直属管理员），无法发起团队共享")
			}
			payloadMap["team_leader_id"] = leaderID
			payloadMap["team_name"] = applicant.TeamName
		}
		raw, _ := json.Marshal(payloadMap)
		ap.TargetType, ap.Payload = "employee", raw
	}

	// 企业管理员操作直接放行，不建审批单（副作用当场生效，仍落审计）。
	if p.IsEnterpriseAdmin() {
		if err := s.applyApproval(ctx, p, ap); err != nil {
			return nil, err
		}
		ap.Status, ap.ReviewerID = "approved", p.MemberID
		s.audit(ctx, p, "approval.direct", ap.TargetType, ap.TargetID, "allow", map[string]any{"kind": ap.Kind})
		return ap, nil
	}

	// 防重：同一申请人对同一目标的同类申请只允许一条 pending。
	if dup, err := s.hasPendingDuplicate(ctx, p, ap.Kind, ap.TargetID); err != nil {
		return nil, err
	} else if dup {
		return nil, Err(409, "SB-CP-1002", "已有相同的待审批申请，请勿重复提交")
	}
	if err := s.assignApprover(ctx, p, ap); err != nil {
		return nil, err
	}
	if err := s.Store.CreateApproval(ctx, ap); err != nil {
		if errors.Is(err, domain.ErrConflict) {
			return nil, Err(409, "SB-CP-1002", "已有相同的待审批申请，请勿重复提交")
		}
		return nil, err
	}
	s.audit(ctx, p, "approval.submit", ap.TargetType, ap.TargetID, "allow",
		map[string]any{"kind": ap.Kind, "assignee": ap.AssigneeID})
	out, err := s.Store.GetApproval(ctx, p.TenantID, ap.ID)
	if err == nil {
		s.notifyApprovalAsync(p, out, "created")
	}
	return out, err
}

// aclFromPayload 把 HTTP JSON（[]any）里的 ACL 条目解成强类型，非法条目直接被 ValidateACL 拦下。
func aclFromPayload(raw any) []domain.ACLEntry {
	list, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]domain.ACLEntry, 0, len(list))
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			return []domain.ACLEntry{{}} // 结构非法：交给 ValidateACL 拒绝
		}
		e := domain.ACLEntry{}
		e.SubjectType, _ = m["subject_type"].(string)
		e.SubjectID, _ = m["subject_id"].(string)
		e.Effect, _ = m["effect"].(string)
		if perms, ok := m["permissions"].([]any); ok {
			for _, p := range perms {
				if s2, ok := p.(string); ok {
					e.Permissions = append(e.Permissions, s2)
				}
			}
		}
		out = append(out, e)
	}
	return out
}

// hasPendingDuplicate 判断是否已有同申请人/同目标/同类型的待办。
func (s *Service) hasPendingDuplicate(ctx context.Context, p domain.Principal, kind, targetID string) (bool, error) {
	list, err := s.Store.ListApprovals(ctx, p.TenantID, p.MemberID, "", "pending")
	if err != nil {
		return false, err
	}
	for _, a := range list {
		if a.Kind == kind && a.TargetID == targetID {
			return true, nil
		}
	}
	return false, nil
}

// assignApprover 计算审批人并把兜底原因写进 payload.routing_note（禁止静默升级）。
func (s *Service) assignApprover(ctx context.Context, p domain.Principal, ap *domain.Approval) error {
	applicant, err := s.Store.MemberByID(ctx, p.TenantID, p.MemberID)
	if err != nil {
		return ErrNotFound
	}
	assignee, note := s.resolveApprover(ctx, applicant, ap)
	ap.AssigneeID = assignee
	if note != "" {
		var payload map[string]any
		_ = json.Unmarshal(ap.Payload, &payload)
		if payload == nil {
			payload = map[string]any{}
		}
		payload["routing_note"] = note
		ap.Payload, _ = json.Marshal(payload)
	}
	return nil
}

// resolveApprover 是审批路由算法（单步）：
//
//	access_share + all            → 企业管理员池
//	admin 提交                     → 企业管理员池
//	member 提交                    → 团队 leader_id（活跃且 admin）→ manager_id（活跃且 admin）→ 企业池
func (s *Service) resolveApprover(ctx context.Context, applicant *domain.Member, ap *domain.Approval) (string, string) {
	if ap.Kind == kindShare {
		var payload struct {
			VisibilityScope string `json:"visibility_scope"`
		}
		_ = json.Unmarshal(ap.Payload, &payload)
		if payload.VisibilityScope == "all" {
			return "", "全企业共享自动路由至企业管理员审批"
		}
	}
	if applicant.IsAdmin() {
		return "", "管理员申请自动路由至企业管理员审批"
	}
	if leader := s.teamLeaderOf(ctx, applicant); leader != "" {
		return leader, ""
	}
	if mgr := s.activeAdminManager(ctx, applicant.TenantID, applicant.ManagerID); mgr != "" {
		return mgr, ""
	}
	if applicant.ManagerID != "" {
		return "", "直属管理员不可用或非管理员，自动升级至企业管理员审批"
	}
	return "", "未配置直属管理员，自动路由至企业管理员审批"
}

// teamLeaderOf 返回成员所属团队的负责人（必须活跃且为 admin）。
func (s *Service) teamLeaderOf(ctx context.Context, m *domain.Member) string {
	if strings.TrimSpace(m.TeamName) == "" {
		return ""
	}
	team, err := s.Store.TeamByName(ctx, m.TenantID, m.TeamName)
	if err != nil || team == nil || team.LeaderID == "" {
		return ""
	}
	return s.activeAdminManager(ctx, m.TenantID, team.LeaderID)
}

// activeAdminManager 校验候选审批人：存在、active、且是 admin。
func (s *Service) activeAdminManager(ctx context.Context, tenantID, id string) string {
	if id == "" {
		return ""
	}
	m, err := s.Store.MemberByID(ctx, tenantID, id)
	if err != nil || m.Status != "active" || !m.IsAdmin() {
		return ""
	}
	return m.ID
}

// applyApproval 把审批通过变成真实生效的三类副作用。
func (s *Service) applyApproval(ctx context.Context, p domain.Principal, ap *domain.Approval) error {
	var payload struct {
		VersionID       string            `json:"version_id"`
		ChannelIDs      []string          `json:"channel_ids"`
		TriggerRule     json.RawMessage   `json:"trigger_rule"`
		VisibilityScope string            `json:"visibility_scope"`
		ACL             []domain.ACLEntry `json:"acl"`
		TeamLeaderID    string            `json:"team_leader_id"`
	}
	_ = json.Unmarshal(ap.Payload, &payload)

	switch ap.Kind {
	case kindPublish:
		if payload.VersionID != "" {
			if ok, err := s.Store.SetEmployeePublished(ctx, ap.TargetID, payload.VersionID); err != nil {
				return err
			} else if !ok {
				return Err(409, "SB-CP-1002", "Agent 不存在或已被删除，无法发布")
			}
		} else if ok, err := s.Store.UpdateEmployeeStatus(ctx, ap.TargetID, domain.StatusPendingApproval, domain.StatusPublished); err != nil {
			return err
		} else if !ok {
			return Err(409, "SB-CP-1002", "Agent 状态已变化，无法发布")
		}
	case kindChannel:
		rule := payload.TriggerRule
		if len(rule) == 0 || string(rule) == "null" {
			rule = json.RawMessage(`{"require_mention":true}`)
		}
		if err := s.Store.ReplaceBindings(ctx, ap.TargetID, payload.ChannelIDs, rule); err != nil {
			return err
		}
	case kindShare:
		// 申请人提交时固化的负责人优先：审批人看到的那一份就是生效的那一份。
		leaderID := payload.TeamLeaderID
		if payload.VisibilityScope == "team" && leaderID == "" {
			emp, err := s.Store.GetEmployee(ctx, ap.TenantID, ap.TargetID)
			if err != nil {
				return err
			}
			owner, err := s.Store.MemberByID(ctx, ap.TenantID, emp.OwnerID)
			if err != nil {
				return err
			}
			if owner.IsAdmin() {
				leaderID = owner.ID
			} else {
				leaderID = owner.ManagerID
			}
		}
		if err := s.Store.SetEmployeeVisibility(ctx, ap.TargetID, payload.VisibilityScope); err != nil {
			return err
		}
		if err := s.Store.SetEmployeeTeamLeader(ctx, ap.TenantID, ap.TargetID, leaderID); err != nil {
			return err
		}
		if err := s.Store.ReplaceACL(ctx, ap.TenantID, "employee", ap.TargetID, payload.ACL, ap.ApplicantID); err != nil {
			return err
		}
		var touched []string
		for _, e := range payload.ACL {
			uid := strings.TrimPrefix(e.SubjectID, "user:")
			if e.SubjectType == "user" && idgen.Valid(uid) {
				touched = append(touched, uid)
			}
		}
		if err := s.Store.BumpMemberEpochs(ctx, ap.TenantID, touched); err != nil {
			return err
		}
	}
	s.audit(ctx, p, "approval.applied", ap.TargetType, ap.TargetID, "allow",
		map[string]any{"kind": ap.Kind, "approval_id": ap.ID})
	return nil
}

// AdminEmployees 是管理员巡检：企业管理员/全企业巡检可看全量；团队管理员默认可看本团队。
func (s *Service) AdminEmployees(ctx context.Context, p domain.Principal, status, q, scope string) ([]domain.Employee, error) {
	canAll := s.CanGovernAll(ctx, p)
	if !canAll && !p.IsAdmin() {
		return nil, ErrForbidden
	}
	view := "team"
	if canAll && scope != "team" {
		view = "all"
	}
	list, err := s.Store.ListAgents(ctx, p.TenantID, p.MemberID, view, "", "desc")
	if err != nil {
		return nil, err
	}
	out := make([]domain.Employee, 0, len(list))
	needle := strings.ToLower(q)
	for _, e := range list {
		if status != "" && e.Status != status {
			continue
		}
		if needle != "" && !strings.Contains(strings.ToLower(e.Name), needle) &&
			!strings.Contains(strings.ToLower(e.DisplayName), needle) &&
			!strings.Contains(strings.ToLower(e.OwnerName), needle) {
			continue
		}
		out = append(out, e)
	}
	return out, nil
}

// canGovernAgent 判断操作者是否有权治理目标 Agent（全企业巡检，或团队管理员治理本团队 Agent）。
func (s *Service) canGovernAgent(ctx context.Context, p domain.Principal, emp *domain.Employee) bool {
	if s.CanGovernAll(ctx, p) { // 全租户巡检只归企业管理员
		return true
	}
	if !p.IsAdmin() {
		return false
	}
	if emp.OwnerID == p.MemberID || emp.TeamLeaderID == p.MemberID {
		return true
	}
	if owner, err := s.Store.MemberByID(ctx, p.TenantID, emp.OwnerID); err == nil && owner.ManagerID == p.MemberID {
		return true
	}
	return false
}

// DisableEmployee 是 Kill Switch：紧急下线目标 Agent。
func (s *Service) DisableEmployee(ctx context.Context, p domain.Principal, id, reason string) error {
	emp, err := s.Store.GetEmployee(ctx, p.TenantID, id)
	if err != nil {
		return ErrNotFound
	}
	if !s.canGovernAgent(ctx, p, emp) {
		return ErrForbidden
	}
	if _, err := s.Store.UpdateEmployeeStatus(ctx, id, emp.Status, domain.StatusDisabled); err != nil {
		return err
	}
	s.audit(ctx, p, "employee.disable", "employee", id, "deny", map[string]any{"reason": reason})
	return nil
}

// RestoreEmployee 将紧急下线（disabled）的 Agent 恢复为草稿，避免误操作永久报废。
func (s *Service) RestoreEmployee(ctx context.Context, p domain.Principal, id string) error {
	emp, err := s.Store.GetEmployee(ctx, p.TenantID, id)
	if err != nil {
		return ErrNotFound
	}
	if !s.canGovernAgent(ctx, p, emp) {
		return ErrForbidden
	}
	if emp.Status != domain.StatusDisabled {
		return Err(409, "SB-CP-1002", "仅已下线的 Agent 可恢复为草稿")
	}
	if ok, err := s.Store.UpdateEmployeeStatus(ctx, id, domain.StatusDisabled, domain.StatusDraft); err != nil || !ok {
		return ErrConflictA
	}
	s.audit(ctx, p, "employee.restore", "employee", id, "allow", map[string]any{"from": emp.Status, "to": domain.StatusDraft})
	return nil
}

func (s *Service) ListAudit(ctx context.Context, p domain.Principal, limit int, action string) ([]domain.Audit, error) {
	if err := s.gate(ctx, p, domain.PermAuditView, "", "", "", ""); err != nil {
		return nil, err
	}
	return s.Store.ListAudit(ctx, p.TenantID, limit, action)
}

func hasRole(roles []string, want string) bool {
	for _, r := range roles {
		if r == want {
			return true
		}
	}
	return false
}

// knowledgeSummary 把 AgentSpec 的知识源引用压成审批摘要，让审批人知道
// 这个 Agent 会引用哪些资料；只放 source_id 不放正文，避免审批单体积失控。
func knowledgeSummary(raw json.RawMessage) []map[string]any {
	if len(raw) == 0 {
		return nil
	}
	spec, err := dsl.ParseAgentSpec(raw)
	if err != nil || len(spec.Knowledge.SourceIDs) == 0 {
		return nil
	}
	out := make([]map[string]any, 0, len(spec.Knowledge.SourceIDs))
	for i, id := range spec.Knowledge.SourceIDs {
		out = append(out, map[string]any{"name": fmt.Sprintf("知识源 %d", i+1), "source_id": id})
	}
	return out
}
