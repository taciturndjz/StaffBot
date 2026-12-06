package domain

import "sort"

// 最简三级固定角色权限矩阵（无数据库策略表、无个人开关覆盖）。
//
//	member            普通员工
//	admin             团队管理员（= member + 团队内治理）
//	enterprise_admin  企业管理员（= admin + 企业级治理）
//
// 前端只读 GET /me/permissions 拿 permission_keys，与旧版接口形状一致。
var roleMatrix = map[string][]string{
	RoleMember: {
		PermEmployeeUse, PermEmployeeCreate, PermEmployeeEdit, PermEmployeeDelete, PermRunViewOwn,
	},
	RoleAdmin: {
		PermEmployeeUse, PermEmployeeCreate, PermEmployeeEdit, PermEmployeeDelete, PermRunViewOwn,
		PermEmployeePublish, PermEmployeeChannelBind, PermACLManage, PermEmployeeShareTeam,
		PermApprovalDecide, PermEmployeeGovern, PermMemberManage, PermRunViewAll, PermRunInspect,
	},
	RoleEnterpriseAdmin: {
		PermEmployeeUse, PermEmployeeCreate, PermEmployeeEdit, PermEmployeeDelete, PermRunViewOwn,
		PermEmployeePublish, PermEmployeeChannelBind, PermACLManage, PermEmployeeShareTeam,
		PermApprovalDecide, PermEmployeeGovern, PermMemberManage, PermRunViewAll, PermRunInspect,
		PermEmployeeShareOrg, PermChannelManage, PermAuditView, PermRoleManage,
	},
}

// AllPermissionKeys 返回矩阵中的全部 key（企业管理员恒全开）。
func AllPermissionKeys() []string {
	seen := map[string]bool{}
	var out []string
	for _, keys := range roleMatrix {
		for _, k := range keys {
			if !seen[k] {
				seen[k] = true
				out = append(out, k)
			}
		}
	}
	sort.Strings(out)
	return out
}

// PermissionsForRoles 是唯一的权限计算（纯函数，禁止 IO）：多角色取并集。
func PermissionsForRoles(roles []string) []string {
	seen := map[string]bool{}
	for _, r := range roles {
		for _, k := range roleMatrix[r] {
			seen[k] = true
		}
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// RolesHavePermission 判断角色集合是否覆盖某个权限键。
func RolesHavePermission(roles []string, key string) bool {
	for _, r := range roles {
		for _, k := range roleMatrix[r] {
			if k == key {
				return true
			}
		}
	}
	return false
}
