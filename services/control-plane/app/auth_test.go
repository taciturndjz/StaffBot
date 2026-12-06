package app

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"staffbot/services/control-plane/domain"
)

// 测试成员使用合法 UUID（业务层对 memberID 做 idgen.Valid 校验）。
const (
	idAdmin  = "01930000-0000-7000-8000-0000000000a1"
	idLeader = "01930000-0000-7000-8000-0000000000a2"
	idMember = "01930000-0000-7000-8000-0000000000a3"
	idOther  = "01930000-0000-7000-8000-0000000000a4"
	idGone   = "01930000-0000-7000-8000-0000000000a5"
)

func asAppError(t *testing.T, err error) *AppError {
	t.Helper()
	var ae *AppError
	if !errors.As(err, &ae) {
		t.Fatalf("want *AppError, got %v", err)
	}
	return ae
}

// 登录：正确密码返回会话（含 permission_keys / is_admin / is_enterprise_admin），
// 错密码与不存在账号统一 401，停用 403。
func TestLoginSuccessAndWrongPassword(t *testing.T) {
	store := newMemStore()
	store.addMember(idAdmin, "admin@staffbot.dev", "Admin@123456", domain.RoleEnterpriseAdmin)
	store.addMember(idGone, "off@staffbot.dev", "Off@123456", domain.RoleMember)
	store.members[idGone].Status = "disabled"
	svc := newAuthSvc(store)

	res, p := mustLogin(t, svc, " Admin@staffbot.dev ", "Admin@123456")
	if res.Token == "" || p.MemberID != idAdmin {
		t.Fatalf("login result: %+v / %+v", res, p)
	}
	if !res.IsAdmin || !res.IsEnterpriseAdmin || res.PrimaryRole != domain.RoleEnterpriseAdmin {
		t.Fatalf("企业管理员会话标记错误: %+v", res)
	}
	if len(res.PermissionKeys) != len(domain.AllPermissionKeys()) {
		t.Fatalf("企业管理员应恒全开: %d", len(res.PermissionKeys))
	}
	raw, _ := json.Marshal(res)
	if strings.Contains(strings.ToLower(string(raw)), "password") || strings.Contains(string(raw), "$2a$") {
		t.Fatalf("登录响应泄露了密码字段: %s", raw)
	}

	if _, err := svc.Login(context.Background(), "admin@staffbot.dev", "wrong-password"); err == nil {
		t.Fatal("错密码应失败")
	} else if ae := asAppError(t, err); ae.Status != 401 || ae.Code != "SB-AUTH-1001" {
		t.Fatalf("错密码应 401 SB-AUTH-1001: %+v", ae)
	}
	if _, err := svc.Login(context.Background(), "nobody@staffbot.dev", "Admin@123456"); err == nil {
		t.Fatal("不存在账号应失败")
	} else if ae := asAppError(t, err); ae.Status != 401 || ae.Code != "SB-AUTH-1001" {
		t.Fatalf("不存在账号必须与错密码同码（防枚举）: %+v", ae)
	}
	if _, err := svc.Login(context.Background(), "off@staffbot.dev", "Off@123456"); err == nil {
		t.Fatal("停用账号应失败")
	} else if ae := asAppError(t, err); ae.Status != 403 || ae.Code != "SB-AUTH-1004" {
		t.Fatalf("停用账号应 403 SB-AUTH-1004: %+v", ae)
	}
	if len(store.audits) == 0 || store.audits[len(store.audits)-1].Action != "auth.login" {
		t.Fatalf("登录应落审计: %+v", store.audits)
	}
}

// 注册：默认普通成员（可建 Agent、无发布/审批），重复邮箱 409，非法参数 422。
func TestRegisterDefaultMemberAndDuplicateEmail(t *testing.T) {
	store := newMemStore()
	svc := newAuthSvc(store)

	res, err := svc.Register(context.Background(), "New.User@staffbot.dev", "Passw0rd!", "测试成员")
	if err != nil {
		t.Fatal(err)
	}
	if res.IsAdmin || res.IsEnterpriseAdmin || res.PrimaryRole != domain.RoleMember {
		t.Fatalf("自助注册应为普通成员: %+v", res)
	}
	if !contains(res.PermissionKeys, domain.PermEmployeeCreate) {
		t.Fatalf("普通成员必须能创建 Agent: %v", res.PermissionKeys)
	}
	if contains(res.PermissionKeys, domain.PermEmployeePublish) || contains(res.PermissionKeys, domain.PermApprovalDecide) {
		t.Fatalf("普通成员默认不得直接发布/审批: %v", res.PermissionKeys)
	}
	if res.Member.Email != "new.user@staffbot.dev" || res.Member.DisplayName != "测试成员" {
		t.Fatalf("邮箱应归一、真实姓名必填: %+v", res.Member)
	}

	p, _ := svc.Authenticate(context.Background(), "Bearer "+res.Token)
	emp, err := svc.CreateEmployee(context.Background(), p, specInput("自建 Agent"))
	if err != nil || emp.OwnerID != p.MemberID || emp.Status != domain.StatusDraft {
		t.Fatalf("普通成员应能创建 Agent: %+v err=%v", emp, err)
	}

	if _, err := svc.Register(context.Background(), "new.user@staffbot.dev", "Passw0rd!", "测试成员"); err == nil {
		t.Fatal("重复邮箱应失败")
	} else if ae := asAppError(t, err); ae.Status != 409 || ae.Code != "SB-AUTH-1006" {
		t.Fatalf("重复邮箱应 409 SB-AUTH-1006: %+v", ae)
	}
	for _, bad := range []struct{ email, pw string }{
		{"not-an-email", "Passw0rd!"}, {"a@b", "short"}, {"a@b.c", strings.Repeat("x", 73)},
	} {
		if _, err := svc.Register(context.Background(), bad.email, bad.pw, "测试成员"); err == nil {
			t.Fatalf("非法注册参数应被拒: %+v", bad)
		} else if ae := asAppError(t, err); ae.Status != 422 || ae.Code != "SB-REQ-1002" {
			t.Fatalf("非法参数应 422 SB-REQ-1002: %+v", ae)
		}
	}
}

// 修改密码：原密码错 400；改后新密码可登录、旧密码失效。
func TestChangePassword(t *testing.T) {
	store := newMemStore()
	store.addMember(idMember, "member@staffbot.dev", "Member@123456", domain.RoleMember)
	svc := newAuthSvc(store)
	_, p := mustLogin(t, svc, "member@staffbot.dev", "Member@123456")

	if err := svc.ChangePassword(context.Background(), p, "wrong-old", "NewPassw0rd!"); err == nil {
		t.Fatal("原密码错误应失败")
	} else if ae := asAppError(t, err); ae.Status != 400 || ae.Code != "SB-AUTH-1007" {
		t.Fatalf("应 400 SB-AUTH-1007: %+v", ae)
	}
	if err := svc.ChangePassword(context.Background(), p, "Member@123456", "short"); err == nil {
		t.Fatal("新密码过短应失败")
	} else if ae := asAppError(t, err); ae.Status != 422 {
		t.Fatalf("短密码应 422: %+v", ae)
	}
	if err := svc.ChangePassword(context.Background(), p, "Member@123456", "NewPassw0rd!"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Login(context.Background(), "member@staffbot.dev", "NewPassw0rd!"); err != nil {
		t.Fatalf("新密码应可登录: %v", err)
	}
	if _, err := svc.Login(context.Background(), "member@staffbot.dev", "Member@123456"); err == nil {
		t.Fatal("旧密码必须失效")
	}
}

// helper：建一个「企业管理员 + 团队管理员 + 普通成员（manager=团队管理员）」的租户。
func seedTeam(t *testing.T) (*memStore, *Service, domain.Principal, domain.Principal, domain.Principal) {
	t.Helper()
	store := newMemStore()
	store.addMember(idAdmin, "admin@staffbot.dev", "Admin@123456", domain.RoleEnterpriseAdmin)
	store.addMember(idLeader, "leader@staffbot.dev", "Leader@123456", domain.RoleAdmin)
	store.addMember(idMember, "member@staffbot.dev", "Member@123456", domain.RoleMember)
	store.members[idLeader].ManagerID = idAdmin
	store.members[idMember].ManagerID = idLeader
	store.addMember(idOther, "other@staffbot.dev", "Other@123456", domain.RoleMember)
	store.members[idOther].ManagerID = "" // 无直属 → 兜底升级
	svc := newAuthSvc(store)
	_, admin := mustLogin(t, svc, "admin@staffbot.dev", "Admin@123456")
	_, leader := mustLogin(t, svc, "leader@staffbot.dev", "Leader@123456")
	_, member := mustLogin(t, svc, "member@staffbot.dev", "Member@123456")
	return store, svc, admin, leader, member
}

func TestStaticRoleMatrix(t *testing.T) {
	all := domain.AllPermissionKeys()
	if got := domain.PermissionsForRoles([]string{domain.RoleEnterpriseAdmin}); len(got) != len(all) {
		t.Fatalf("enterprise_admin 必须全开: %d/%d", len(got), len(all))
	}
	member := domain.PermissionsForRoles([]string{domain.RoleMember})
	if contains(member, domain.PermEmployeePublish) || !contains(member, domain.PermEmployeeUse) {
		t.Fatalf("member 矩阵错误: %v", member)
	}
	admin := domain.PermissionsForRoles([]string{domain.RoleAdmin})
	if !contains(admin, domain.PermEmployeePublish) || contains(admin, domain.PermChannelManage) {
		t.Fatalf("admin 矩阵错误: %v", admin)
	}
	if got := domain.PermissionsForRoles([]string{domain.RoleMember, domain.RoleAdmin}); len(got) != len(admin) {
		t.Fatalf("多角色应取并集: %v", got)
	}
}

func TestNoPermissionReturnsStructuredApprovalHint(t *testing.T) {
	_, svc, _, _, member := seedTeam(t)

	emp, err := svc.CreateEmployee(context.Background(), member, specInput("无权限 Agent"))
	if err != nil {
		t.Fatal(err)
	}
	// 普通成员默认没有 employee.publish → 结构化 403
	if _, err := svc.Publish(context.Background(), member, emp.ID, "", ""); err == nil {
		t.Fatal("无 publish 开关应拒绝直接发布")
	} else if ae := asAppError(t, err); ae.Code != "SB-AUTHZ-1010" {
		t.Fatalf("应 SB-AUTHZ-1010: %+v", ae)
	} else if len(ae.Details) == 0 || ae.Details[0]["approval_kind"] != kindPublish {
		t.Fatalf("应带 requires_approval 详情: %+v", ae.Details)
	}

	// 渠道绑定的开关关闭
	if _, err := svc.BindChannels(context.Background(), member, emp.ID, []string{"ch1"}, nil); err == nil {
		t.Fatal("无 channel_bind 开关应拒绝直接绑定")
	} else if ae := asAppError(t, err); ae.Code != "SB-AUTHZ-1010" || ae.Details[0]["approval_kind"] != kindChannel {
		t.Fatalf("应 1010 + channel_bind: %+v", ae)
	}

	// 公开共享需要 acl.manage
	if err := svc.SetAccess(context.Background(), member, emp.ID, "all", nil); err == nil {
		t.Fatal("无 acl.manage 应拒绝公开共享")
	} else if ae := asAppError(t, err); ae.Code != "SB-AUTHZ-1010" || ae.Details[0]["approval_kind"] != kindShare {
		t.Fatalf("应 1010 + access_share: %+v", ae)
	}
	// 收回为仅自己可见是降权操作，允许直接执行
	if err := svc.SetAccess(context.Background(), member, emp.ID, "only_me", nil); err != nil {
		t.Fatalf("创建者收回仅自己可见应允许: %v", err)
	}
}

func TestMemberApprovalRoutesToDirectLeader(t *testing.T) {
	store, svc, _, leader, member := seedTeam(t)
	emp, _ := svc.CreateEmployee(context.Background(), member, specInput("路由 Agent"))

	ap, err := svc.SubmitApproval(context.Background(), member, emp.ID, "请上线")
	if err != nil {
		t.Fatal(err)
	}
	if ap.AssigneeID != idLeader {
		t.Fatalf("发布审批应路由给直属 Leader，实际 %q", ap.AssigneeID)
	}
	if strings.Contains(string(ap.Payload), "routing_note") {
		t.Fatalf("精准路由不应写兜底原因: %s", ap.Payload)
	}

	// 其他管理员（同租户但非 assignee）看不到、也不能批
	if list, err := svc.ListApprovals(context.Background(), leader, "pending", "all"); err != nil || len(list) != 1 {
		t.Fatalf("Leader 应看到自己名下待办: %v %v", list, err)
	}
	leader2 := domain.Principal{TenantID: "t1", MemberID: idOther, Roles: []string{domain.RoleAdmin}}
	if list, _ := svc.ListApprovals(context.Background(), leader2, "pending", "all"); len(list) != 0 {
		t.Fatalf("非指派管理员不应看到该待办: %v", list)
	}
	if _, err := svc.DecideApproval(context.Background(), leader2, ap.ID, "approve", "ok", ap.Version); err == nil {
		t.Fatal("非指派管理员不得审批")
	} else if ae := asAppError(t, err); ae.Status != 403 {
		t.Fatalf("应 403: %+v", ae)
	}
	// 普通成员没有审批开关 → 连审批入口都进不去
	if _, err := svc.DecideApproval(context.Background(), member, ap.ID, "approve", "", ap.Version); err == nil {
		t.Fatal("普通成员不得审批")
	} else if ae := asAppError(t, err); ae.Code != "SB-AUTHZ-1002" {
		t.Fatalf("应 403: %+v", ae)
	}

	// 直属 Leader 批准 → 自动发布
	if _, err := svc.DecideApproval(context.Background(), leader, ap.ID, "approve", "同意", ap.Version); err != nil {
		t.Fatalf("Leader 应可批准: %v", err)
	}
	got, _ := store.GetEmployee(context.Background(), "t1", emp.ID)
	if got.Status != domain.StatusPublished {
		t.Fatalf("审批通过应自动发布，当前 %s", got.Status)
	}

	// 渠道绑定审批：通过后自动写入绑定
	ap2, err := svc.CreateApproval(context.Background(), member, ApprovalCreateInput{
		Kind: kindChannel, TargetID: emp.ID, Payload: map[string]any{"channel_ids": []any{"01930000-0000-7000-8000-0000000000c1", "01930000-0000-7000-8000-0000000000c2"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if ap2.AssigneeID != idLeader {
		t.Fatalf("渠道绑定应路由给 Leader: %q", ap2.AssigneeID)
	}
	if _, err := svc.DecideApproval(context.Background(), leader, ap2.ID, "approve", "ok", ap2.Version); err != nil {
		t.Fatal(err)
	}
	if b, _ := store.Bindings(context.Background(), emp.ID); len(b) != 2 {
		t.Fatalf("渠道绑定审批通过后应写入 2 条绑定: %v", b)
	}

}

func TestApprovalFallbackEscalationToEnterpriseAdmin(t *testing.T) {
	store, svc, _, leader, _ := seedTeam(t)

	// 1) 未配置直属 → 升级
	_, other := mustLogin(t, svc, "other@staffbot.dev", "Other@123456")
	empOther, _ := svc.CreateEmployee(context.Background(), other, specInput("无 Leader Agent"))
	ap, err := svc.SubmitApproval(context.Background(), other, empOther.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if ap.AssigneeID != "" || !strings.Contains(string(ap.Payload), "未配置直属管理员") {
		t.Fatalf("无 Leader 应升级并写明原因: assignee=%q payload=%s", ap.AssigneeID, ap.Payload)
	}

	// 2) 直属被停用 → 升级
	store.members[idLeader].Status = "disabled"
	_, member := mustLogin(t, svc, "member@staffbot.dev", "Member@123456")
	emp2, _ := svc.CreateEmployee(context.Background(), member, specInput("停用 Leader Agent"))
	ap2, err := svc.SubmitApproval(context.Background(), member, emp2.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if ap2.AssigneeID != "" || !strings.Contains(string(ap2.Payload), "直属管理员不可用") {
		t.Fatalf("Leader 停用应升级: assignee=%q payload=%s", ap2.AssigneeID, ap2.Payload)
	}

	store.members[idLeader].Status = "active"

	// 3) 管理员自己提审 → 一律升级
	adminP := domain.Principal{TenantID: "t1", MemberID: idAdmin, Roles: []string{domain.RoleEnterpriseAdmin}}
	empAdmin, _ := svc.CreateEmployee(context.Background(), adminP, specInput("管理员自己的 Agent"))
	ap4, err := svc.SubmitApproval(context.Background(), adminP, empAdmin.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if ap4.AssigneeID != "" || !strings.Contains(string(ap4.Payload), "管理员申请") {
		t.Fatalf("管理员申请应升级: assignee=%q payload=%s", ap4.AssigneeID, ap4.Payload)
	}

	// 4) 降级带待办的 Leader → 待办自动回流企业管理员池
	emp5, _ := svc.CreateEmployee(context.Background(), member, specInput("升级前的 Agent"))
	ap5, err := svc.SubmitApproval(context.Background(), member, emp5.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if ap5.AssigneeID != idLeader {
		t.Fatalf("前置条件失败，应指派给 Leader: %q", ap5.AssigneeID)
	}
	if _, err := svc.SetMemberRoles(context.Background(), adminP, idLeader, []string{domain.RoleMember}); err != nil {
		t.Fatal(err)
	}
	got, _ := svc.Store.GetApproval(context.Background(), "t1", ap5.ID)
	if got.AssigneeID != "" {
		t.Fatalf("Leader 降级后待办应回流企业管理员池: assignee=%q", got.AssigneeID)
	}
	_ = leader
}

func TestLastEnterpriseAdminGuard(t *testing.T) {
	_, svc, admin, _, _ := seedTeam(t)

	if _, err := svc.SetMemberRoles(context.Background(), admin, idAdmin, []string{domain.RoleMember}); err == nil {
		t.Fatal("最后一名企业管理员不可降级")
	} else if ae := asAppError(t, err); ae.Code != "SB-AUTHZ-1005" {
		t.Fatalf("应 SB-AUTHZ-1005: %+v", ae)
	}
	if _, err := svc.SetMemberStatus(context.Background(), admin, idAdmin, "disabled"); err == nil {
		t.Fatal("不得停用自己")
	} else if ae := asAppError(t, err); ae.Code != "SB-AUTHZ-1006" {
		t.Fatalf("应 SB-AUTHZ-1006: %+v", ae)
	}
	// 团队管理员不得任命角色
	_, leader := mustLogin(t, svc, "leader@staffbot.dev", "Leader@123456")
	if _, err := svc.SetMemberRoles(context.Background(), leader, idMember, []string{domain.RoleAdmin}); err == nil {
		t.Fatal("团队管理员不得调整角色")
	} else if ae := asAppError(t, err); ae.Status != 403 {
		t.Fatalf("应 403: %+v", ae)
	}
	// 非法角色名（owner/creator）应被拒
	if _, err := svc.SetMemberRoles(context.Background(), admin, idMember, []string{"owner"}); err == nil {
		t.Fatal("owner 已废弃，应拒绝")
	} else if ae := asAppError(t, err); ae.Status != 422 {
		t.Fatalf("应 422: %+v", ae)
	}
	// 管理员可把自己降级（还有另一名企业管理员时）
	store2 := newMemStore()
	store2.addMember(idAdmin, "a@staffbot.dev", "Admin@123456", domain.RoleEnterpriseAdmin)
	store2.addMember(idOther, "b@staffbot.dev", "Admin@123456", domain.RoleEnterpriseAdmin)
	svc2 := newAuthSvc(store2)
	_, a2 := mustLogin(t, svc2, "a@staffbot.dev", "Admin@123456")
	if _, err := svc2.SetMemberStatus(context.Background(), a2, idOther, "disabled"); err != nil {
		t.Fatalf("还有另一名企业管理员时应可停用: %v", err)
	}
}
