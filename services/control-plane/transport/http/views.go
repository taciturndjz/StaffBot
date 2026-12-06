package http

import (
	"encoding/json"

	"staffbot/services/control-plane/app"
	"staffbot/services/control-plane/domain"
)

// rawJSON 保证 []byte 作为 JSON 透传，而不是 base64。
func rawJSON(b []byte) json.RawMessage {
	if len(b) == 0 || !json.Valid(b) {
		return json.RawMessage(`{}`)
	}
	return json.RawMessage(b)
}

func memberJSON(m app.MemberView) map[string]any {
	return map[string]any{
		"id": m.ID, "tenant_id": m.TenantID, "email": m.Email,
		"display_name": m.DisplayName, "roles": m.Roles, "primary_role": m.PrimaryRole,
		"is_admin": m.IsAdmin, "is_enterprise_admin": m.IsEnterpriseAdmin,
		"manager_id": m.ManagerID, "manager_name": m.ManagerName,
		"avatar_url": m.AvatarURL, "team_name": m.TeamName,
		"perm_epoch": m.PermEpoch, "status": m.Status,
	}
}

func employeeJSON(e domain.Employee) map[string]any {
	return map[string]any{
		"id": e.ID, "tenant_id": e.TenantID, "name": e.Name, "display_name": e.DisplayName,
		"mode": e.Mode, "owner_id": e.OwnerID, "visibility_scope": e.VisibilityScope,
		"status": e.Status, "current_version_id": e.CurrentVersionID, "updated_at": e.UpdatedAt,
		"owner_name": e.OwnerName, "owner_email": e.OwnerEmail, "owner_avatar": e.OwnerAvatar,
		"team_leader_id": e.TeamLeaderID, "team_name": e.TeamName,
		"channel_count": e.ChannelCount, "created_at": e.CreatedAt,
		"is_favorited": e.IsFavorited, "favorited_at": e.FavoritedAt, "favorite_count": e.FavoriteCount,
	}
}

func versionJSON(v domain.Version) map[string]any {
	return map[string]any{"id": v.ID, "employee_id": v.EmployeeID, "version": v.Version,
		"dsl": rawJSON(v.DSL), "basic_config": rawJSON(v.Basic), "dsl_hash": v.DSLHash,
		"created_by": v.CreatedBy, "created_at": v.CreatedAt}
}

func employeeDetailJSON(v *app.EmployeeView) map[string]any {
	out := employeeJSON(v.Employee)
	if v.CurrentVersion != nil {
		out["current_version"] = versionJSON(*v.CurrentVersion)
	}
	out["basic_config"] = rawJSON(v.Basic)
	out["dsl"] = rawJSON(v.DSL)
	out["channels"] = v.Channels
	if v.PendingApproval != nil {
		out["pending_approval"] = approvalJSON(*v.PendingApproval)
	}
	if v.LatestApproval != nil {
		out["latest_approval"] = approvalJSON(*v.LatestApproval)
	}
	return out
}

func approvalJSON(a domain.Approval) map[string]any {
	return map[string]any{
		"id": a.ID, "tenant_id": a.TenantID, "kind": a.Kind, "applicant_id": a.ApplicantID,
		"applicant_name": a.ApplicantName, "applicant_avatar": a.ApplicantAvatar,
		"target_type": a.TargetType, "target_id": a.TargetID,
		"payload": rawJSON(a.Payload), "status": a.Status, "version": a.Version,
		"assignee_id": a.AssigneeID, "assignee_name": a.AssigneeName,
		"reviewer_id": a.ReviewerID, "review_comment": a.ReviewComment,
		"created_at": a.CreatedAt, "reviewed_at": a.ReviewedAt,
	}
}

func pendingJSON(p domain.PendingApproval) map[string]any {
	return map[string]any{"id": p.ID, "run_id": p.RunID, "employee_id": p.EmployeeID,
		"node_id": p.NodeID, "task_id": p.TaskID, "title": p.Title, "body": p.Body,
		"status": p.Status, "deadline": p.Deadline, "created_at": p.CreatedAt,
		"interaction_kind": p.InteractionKind, "payload": rawJSON(p.Payload)}
}

func runJSON(r domain.Run) map[string]any {
	events := make([]map[string]any, 0, len(r.Events))
	for _, e := range r.Events {
		events = append(events, map[string]any{"event_id": e.EventID, "seq": e.Seq, "type": e.Type,
			"data": rawJSON(e.Data), "occurred_at_ms": e.OccurredAtMS})
	}
	return map[string]any{"id": r.ID, "status": r.Status, "version": r.Version, "seq": r.Seq,
		"permission_mode": r.PermissionMode,
		"outputs":         rawJSON(r.Outputs), "error_code": r.ErrorCode, "error_detail": r.ErrorDetail,
		"events": events, "started_at": r.StartedAt, "finished_at": r.FinishedAt}
}

func runJSONPtr(r *domain.Run) any {
	if r == nil {
		return nil
	}
	return runJSON(*r)
}
