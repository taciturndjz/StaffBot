package app

import (
	jwtkit "staffbot/kit/jwt"
	"staffbot/services/control-plane/domain"
)

// AppError 携带稳定错误码与 HTTP 状态，供 transport 直接映射。
type AppError struct {
	Status  int
	Code    string
	Message string
	// Details 是结构化补充（如门禁的逐指标 delta）。用 any：数字不能被塞成字符串，
	// 否则前端拿到 "delta":"-0.25" 得自己再解析一遍。
	Details []map[string]any
}

func (e *AppError) Error() string { return e.Code + " " + e.Message }

func Err(status int, code, msg string) *AppError {
	return &AppError{Status: status, Code: code, Message: msg}
}

var (
	ErrForbidden = &AppError{Status: 403, Code: "SB-AUTHZ-1002", Message: "无权执行该操作"}
	ErrNotFound  = &AppError{Status: 404, Code: "SB-AUTHZ-1003", Message: "资源不存在或无权访问"}
	ErrConflictA = &AppError{Status: 409, Code: "SB-CP-1001", Message: "状态已变化，请刷新后重试"}
)

func principalOf(m *domain.Member) domain.Principal {
	return domain.Principal{
		TenantID: m.TenantID, MemberID: m.ID, Roles: m.Roles, DeptIDs: m.DeptIDs,
		ACLSubjects: m.ACLSubjects, PermEpoch: m.PermEpoch, Email: m.Email,
		ManagerID: m.ManagerID,
	}
}

// ErrRequiresApproval 是「开关关闭 → 禁止直接生效 → 引导走审批」的结构化 403，
// 前端据 details 里的 required_permission / approval_kind 直接弹出申请单。
func ErrRequiresApproval(permKey, approvalKind, label string) *AppError {
	e := Err(403, "SB-AUTHZ-1010", "当前账号未开通「"+label+"」权限，请提交审批")
	e.Details = []map[string]any{{
		"requires_approval":   "true",
		"required_permission": permKey,
		"approval_kind":       approvalKind,
	}}
	return e
}

// jwtClaims 把成员身份压进 Token（roles/epoch 用于秒级撤权校验）。
func jwtClaims(m *domain.Member, exp int64) jwtkit.Claims {
	return jwtkit.Claims{Sub: m.ID, Tid: m.TenantID, Roles: m.Roles, Epoch: m.PermEpoch, Exp: exp}
}
