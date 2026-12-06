package app

import (
	"context"
	"errors"
	"strings"

	"staffbot/kit/idgen"
	"staffbot/services/control-plane/domain"
)

// 企业级治理：共享范围、收藏、资产交接、单步审批决策。

// DecideApproval 是单步审批的处置入口（审批类型只有 3 类）。
//
// 守卫（一条都不能丢）：
//   - 禁止自审（SB-AUTHZ-1007）；
//   - 团队管理员只能批指派给自己的单（企业池 assignee_id 为空 → 不可批）；
//   - 驳回必须填理由；
//   - 批准前 TOCTOU：申请人仍 active、目标 Agent 存在且非 disabled；
//   - 乐观锁：WHERE status='pending' AND version=$N（0 行 → 409）。
func (s *Service) DecideApproval(ctx context.Context, p domain.Principal, id, decision, comment string, version int64) (*domain.Approval, error) {
	if err := s.gate(ctx, p, domain.PermApprovalDecide, "", "", "", ""); err != nil {
		return nil, err
	}
	ap, err := s.Store.GetApproval(ctx, p.TenantID, id)
	if err != nil {
		return nil, ErrNotFound
	}
	if ap.Status != "pending" {
		return nil, Err(409, "SB-CP-1004", "申请单已处理")
	}
	if decision != "approve" && decision != "reject" {
		return nil, Err(422, "SB-CP-1005", "decision 只能是 approve|reject")
	}
	if decision == "reject" && strings.TrimSpace(comment) == "" {
		return nil, Err(422, "SB-REQ-1002", "驳回申请必须填写审批意见")
	}
	if ap.ApplicantID == p.MemberID {
		return nil, Err(409, "SB-AUTHZ-1007", "不能审批本人提交的申请")
	}
	// 企业管理员可批任意 pending 单；团队管理员只能批指派给自己的单（企业池不可批）。
	if !p.IsEnterpriseAdmin() && (ap.AssigneeID == "" || ap.AssigneeID != p.MemberID) {
		return nil, Err(403, "SB-AUTHZ-1002", "无权审批非本人管辖的申请单")
	}
	if decision == "approve" {
		applicant, err := s.Store.MemberByID(ctx, p.TenantID, ap.ApplicantID)
		if err != nil || applicant.Status != "active" {
			return nil, Err(409, "SB-CP-1008", "申请人账号已停用，请驳回该申请")
		}
		if ap.TargetType == "employee" && ap.TargetID != "" {
			emp, err := s.Store.GetEmployee(ctx, p.TenantID, ap.TargetID)
			if err != nil {
				return nil, Err(409, "SB-CP-1008", "目标 Agent 已被删除，请驳回该申请")
			}
			if emp.Status == domain.StatusDisabled {
				return nil, Err(409, "SB-CP-1008", "目标 Agent 已被管理员下线，请驳回该申请")
			}
		}
	}
	out, ok, err := s.Store.DecideApproval(ctx, p.TenantID, id, decision, p.MemberID, comment, version)
	if err != nil {
		if errors.Is(err, domain.ErrConflict) {
			return nil, ErrConflictA
		}
		return nil, err
	}
	if !ok {
		return nil, ErrConflictA
	}
	if decision == "approve" {
		if err := s.applyApproval(ctx, p, ap); err != nil {
			// 主单已经 approved（CAS 成功），副作用却没生效：必须留痕，不能只回一个错误码。
			s.Log.Error("approval approved but side effect failed", "approval", id, "kind", ap.Kind, "err", err)
			s.audit(ctx, p, "approval.apply_failed", "approval", id, "deny",
				map[string]any{"kind": ap.Kind, "reason": err.Error()})
			return nil, Err(422, "SB-CP-1010", "审批已通过，但授权/绑定未生效："+err.Error())
		}
	} else if ap.Kind == kindPublish {
		// 发布审批驳回：Agent 必须退出 pending_approval 以便修改重提（不能吞错）。
		upd, uerr := s.Store.UpdateEmployeeStatus(ctx, ap.TargetID, domain.StatusPendingApproval, domain.StatusRejected)
		if uerr != nil {
			return nil, uerr
		}
		if !upd {
			s.Log.Warn("reject approval: agent status race", "approval", id, "employee", ap.TargetID)
		}
	}
	s.audit(ctx, p, "approval.decide", "approval", id, decision,
		map[string]any{"comment": comment, "kind": ap.Kind})
	s.notifyApprovalAsync(p, out, "decided")
	return out, nil
}

// SetEmployeeAccessV2 是四级共享的唯一入口（only_me / specific / team / all）。
func (s *Service) SetEmployeeAccessV2(ctx context.Context, p domain.Principal, id, scope string, entries []domain.ACLEntry) error {
	if err := domain.ValidateACL(entries); err != nil {
		return Err(422, "SB-REQ-1002", "共享授权条目非法（subject_type/effect/permissions 必须是已知取值）")
	}
	emp, err := s.Store.GetEmployee(ctx, p.TenantID, id)
	if err != nil {
		return ErrNotFound
	}
	if emp.OwnerID != p.MemberID && !s.canGovernAgent(ctx, p, emp) {
		return ErrNotFound
	}
	owner, err := s.Store.MemberByID(ctx, p.TenantID, emp.OwnerID)
	if err != nil {
		return ErrNotFound
	}
	leaderID := ""
	switch scope {
	case "only_me":
		if len(entries) != 0 {
			return Err(422, "SB-REQ-1002", "收回为仅自己可见时不能携带授权条目")
		}
	case "specific":
		if err := s.gate(ctx, p, domain.PermACLManage, "access_share", "指定成员共享", "employee", id); err != nil {
			return err
		}
	case "team":
		if err := s.gate(ctx, p, domain.PermEmployeeShareTeam, "access_share", "本团队共享", "employee", id); err != nil {
			return err
		}
		if owner.IsAdmin() {
			leaderID = owner.ID
		} else {
			leaderID = owner.ManagerID
		}
		if leaderID == "" {
			return Err(422, "SB-REQ-1002", "创建人未配置直属管理员，无法固化团队归属")
		}
	case "all":
		if err := s.gate(ctx, p, domain.PermEmployeeShareOrg, "access_share", "全企业公开", "employee", id); err != nil {
			return err
		}
	default:
		return Err(422, "SB-EMP-1005", "visibility_scope 非法")
	}
	if err := s.Store.SetEmployeeVisibility(ctx, id, scope); err != nil {
		return err
	}
	if err := s.Store.SetEmployeeTeamLeader(ctx, p.TenantID, id, leaderID); err != nil {
		return err
	}
	if err := s.Store.ReplaceACL(ctx, p.TenantID, "employee", id, entries, p.MemberID); err != nil {
		return err
	}
	// specific 授权变更必须让受影响成员旧 Token 失效（秒级撤权）。
	// subject_id 允许自由主体（proj:CORE / dept:PLATFORM）：只有真 uuid 才拿去递增 epoch，
	// 否则 ANY($2::uuid[]) 会整条语句 22P02 —— ACL 已经提交了，却回一个 500。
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
	s.audit(ctx, p, "employee.access.update", "employee", id, "allow",
		map[string]any{"scope": scope, "team_leader_id": leaderID, "acl": len(entries)})
	return nil
}

func (s *Service) SetFavorite(ctx context.Context, p domain.Principal, id string, on bool, tenantID string) (bool, string, int, error) {
	emp, err := s.Store.GetEmployee(ctx, tenantID, id)
	if err != nil || !s.canView(ctx, p, emp) {
		return false, "", 0, ErrNotFound
	}
	at, count, err := s.Store.SetFavorite(ctx, tenantID, p.MemberID, id, on)
	if err != nil {
		return false, "", 0, err
	}
	s.audit(ctx, p, "employee.favorite.update", "employee", id, "allow", map[string]any{"favorited": on})
	return on, at, count, nil
}

// TransferEmployeeOwner 是企业资产交接：EA 全企业可用，Leader 只能交接本团队下属资产。
func (s *Service) TransferEmployeeOwner(ctx context.Context, p domain.Principal, id, newOwnerID string) error {
	emp, err := s.Store.GetEmployee(ctx, p.TenantID, id)
	if err != nil {
		return ErrNotFound
	}
	target, err := s.Store.MemberByID(ctx, p.TenantID, newOwnerID)
	if err != nil || target.Status != "active" {
		return Err(422, "SB-REQ-1002", "新负责人必须是激活成员")
	}
	if !p.IsEnterpriseAdmin() {
		if emp.TeamLeaderID != p.MemberID && emp.OwnerID != p.MemberID && !s.canGovernAgent(ctx, p, emp) {
			return Err(403, "SB-AUTHZ-1002", "仅可交接本团队 Agent")
		}
		if target.ManagerID != p.MemberID && target.ID != p.MemberID {
			return Err(403, "SB-AUTHZ-1002", "新负责人必须是本团队成员")
		}
	}
	if err := s.Store.TransferEmployeeOwner(ctx, p.TenantID, id, newOwnerID); err != nil {
		return err
	}
	s.audit(ctx, p, "employee.owner.transfer", "employee", id, "allow",
		map[string]any{"from": emp.OwnerID, "to": newOwnerID})
	return nil
}
