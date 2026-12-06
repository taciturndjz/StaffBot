package app

import (
	"context"
	"strings"

	"staffbot/services/control-plane/domain"
	"staffbot/services/control-plane/ports"
)

// Authz 是 RBAC + 资源 ACL 的判定器（Deny-Overrides，契约 §3.2）。
type Authz struct {
	Store ports.Store
}

// Permissions 返回主体最终有效权限键：三级固定角色矩阵（纯函数，不查库）。
func (a *Authz) Permissions(_ context.Context, p domain.Principal) ([]string, error) {
	return domain.PermissionsForRoles(p.Roles), nil
}

// implied 把"查看"类动作映射到可授予它的权限键。
func implied(action string) []string {
	switch action {
	case "employee.view":
		return []string{domain.PermEmployeeUse, domain.PermEmployeeEdit, domain.PermEmployeePublish, domain.PermEmployeeGovern}
	case "run.view":
		return []string{domain.PermRunViewOwn, domain.PermRunViewAll, domain.PermRunInspect}
	}
	return []string{action}
}

// Check 的判定顺序（每条都可审计）：
//  1. 命中 deny ACL → 拒绝（Deny-Overrides，永不降级放行）
//  2. 内置 owner → 放行
//  3. 角色权限键（含个人开关覆盖）覆盖 action → 放行
//  4. 命中 allow ACL 且 permissions 覆盖 action → 放行
//  5. 其余拒绝
func (a *Authz) Check(ctx context.Context, p domain.Principal, action string, acl []domain.ACLEntry) domain.CheckResult {
	for _, e := range acl {
		if !domain.SubjectMatches(e.SubjectType, e.SubjectID, p) {
			continue
		}
		if e.Effect == "deny" && covers(e.Permissions, action) {
			return domain.CheckResult{Reason: "deny_overrides_acl"}
		}
	}
	if p.IsEnterpriseAdmin() {
		return domain.CheckResult{Allowed: true, Reason: "role:enterprise_admin"}
	}
	keys, err := a.Permissions(ctx, p)
	if err == nil {
		for _, k := range keys {
			if covers([]string{k}, action) {
				return domain.CheckResult{Allowed: true, Reason: "rbac:" + k}
			}
		}
	}
	for _, e := range acl {
		if e.Effect != "deny" && domain.SubjectMatches(e.SubjectType, e.SubjectID, p) && covers(e.Permissions, action) {
			return domain.CheckResult{Allowed: true, Reason: "acl_allow"}
		}
	}
	return domain.CheckResult{Reason: "no_grant"}
}

func covers(perms []string, action string) bool {
	want := implied(action)
	for _, p := range perms {
		for _, w := range want {
			if strings.TrimSpace(p) == w {
				return true
			}
		}
	}
	return false
}
