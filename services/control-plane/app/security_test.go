package app

import (
	"context"
	"strings"
	"testing"

	"staffbot/services/control-plane/domain"
)

// P0-1：普通成员拿到他人私有 Agent 的 ID 也不能编辑/提审/绑渠道/发起审批。
func TestMemberCannotEditOthersPrivateAgent(t *testing.T) {
	store, svc, ea, _, member := seedTeam(t)
	_, other := mustLogin(t, svc, "other@staffbot.dev", "Other@123456")

	emp, err := svc.CreateEmployee(context.Background(), member, specInput("私有 Agent"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateVersion(context.Background(), member, emp.ID); err != nil {
		t.Fatal(err)
	}

	// 他人：编辑 / 提交发布 / 绑定渠道 / 发起渠道审批 全部 404
	if _, _, _, err := svc.SaveAgentSpec(context.Background(), other, emp.ID, testSpecJSON("被篡改")); err == nil {
		t.Fatal("B 不应能改 A 的 Agent")
	} else {
		isNotFound(t, err)
	}
	if _, err := svc.SubmitApproval(context.Background(), other, emp.ID, ""); err == nil {
		t.Fatal("B 不应能替 A 提审")
	} else {
		isNotFound(t, err)
	}
	if _, err := svc.BindChannels(context.Background(), other, emp.ID, []string{"ch1"}, nil); err == nil {
		t.Fatal("B 不应能改 A 的渠道")
	} else {
		isNotFound(t, err)
	}
	if _, err := svc.CreateApproval(context.Background(), other, ApprovalCreateInput{
		Kind: kindChannel, TargetID: emp.ID, Payload: map[string]any{"channel_ids": []any{"ch1"}},
	}); err == nil {
		t.Fatal("B 不应能替 A 发起渠道审批")
	} else {
		isNotFound(t, err)
	}

	// 企业管理员可以（治理权）
	if _, _, _, err := svc.SaveAgentSpec(context.Background(), ea, emp.ID, testSpecJSON("管理员改名")); err != nil {
		t.Fatalf("企业管理员应可编辑: %v", err)
	}
	got, _ := store.GetEmployee(context.Background(), "t1", emp.ID)
	if got.DisplayName != "管理员改名" {
		t.Fatalf("管理员编辑未生效: %q", got.DisplayName)
	}
}

// P1-1：角色切换必须原子清空 override 且只递增一次 epoch，返回值与存储一致。
func TestSetMemberRolesAtomicEpoch(t *testing.T) {
	store, svc, ea, _, _ := seedTeam(t)
	before := store.memberCopy(idMember).PermEpoch

	view, err := svc.SetMemberRoles(context.Background(), ea, idMember, []string{domain.RoleAdmin})
	if err != nil {
		t.Fatal(err)
	}
	stored := store.memberCopy(idMember)
	if stored.PermEpoch != view.PermEpoch {
		t.Fatalf("返回 epoch=%d 与 DB=%d 不一致", view.PermEpoch, stored.PermEpoch)
	}
	if stored.PermEpoch != before+1 {
		t.Fatalf("epoch 应只 +1：before=%d after=%d", before, stored.PermEpoch)
	}
}

// P1-2：普通管理员不能查询非下属（含其他管理员/其他团队成员）的角色。
func TestAdminCannotReadOtherMemberRoles(t *testing.T) {
	store, svc, _, leader, _ := seedTeam(t)
	// 另立一个与 member 无汇报关系的管理员
	store.roles[idOther] = []string{domain.RoleAdmin}
	store.members[idOther].Roles = []string{domain.RoleAdmin}
	_, otherAdmin := mustLogin(t, svc, "other@staffbot.dev", "Other@123456")

	if _, err := svc.MemberRoles(context.Background(), leader, idMember); err != nil {
		t.Fatalf("直属 Leader 应可查看下属角色: %v", err)
	}
	if _, err := svc.MemberRoles(context.Background(), otherAdmin, idMember); err == nil {
		t.Fatal("非下属管理员不应能查看成员角色")
	} else if ae := asAppError(t, err); ae.Status != 403 {
		t.Fatalf("应 403: %+v", ae)
	}
	// 也不能窥探企业管理员
	if _, err := svc.MemberRoles(context.Background(), otherAdmin, idAdmin); err == nil {
		t.Fatal("不应能查看企业管理员角色")
	}
}

// 治理范围：企业管理员看全租户；团队管理员只看本团队（不再因持有 employee_govern 就读全租户）。
func TestGovernScopeIsTeamScoped(t *testing.T) {
	_, svc, ea, leader, member := seedTeam(t)
	emp, err := svc.CreateEmployee(context.Background(), member, specInput("成员私有 Agent"))
	if err != nil {
		t.Fatal(err)
	}

	// 团队管理员：管理台（AdminEmployees）能看到直属下属的 Agent...
	teamList, err := svc.AdminEmployees(context.Background(), leader, "", "", "team")
	if err != nil {
		t.Fatal(err)
	}
	if !hasEmployee(teamList, emp.ID) {
		t.Fatal("团队管理员应能看到本团队（直属下属）的 Agent")
	}
	// ...但广场列表仍是「可用」口径：他人 only_me 不出现在广场里。
	list, err := svc.ListEmployees(context.Background(), leader, "available")
	if err != nil {
		t.Fatal(err)
	}
	if hasEmployee(list, emp.ID) {
		t.Fatal("团队管理员不应对他人 only_me Agent 拥有全租户广场视图")
	}

	// 企业管理员：全租户。
	allList, err := svc.ListEmployees(context.Background(), ea, "available")
	if err != nil {
		t.Fatal(err)
	}
	if !hasEmployee(allList, emp.ID) {
		t.Fatal("企业管理员应能看到全租户 Agent")
	}
	if !svc.CanGovernAll(context.Background(), ea) {
		t.Fatal("企业管理员必须是全租户巡检")
	}

	// 普通成员：既没有全租户视图，也没有团队治理。
	memberP := domain.Principal{TenantID: "t1", MemberID: idOther, Roles: []string{domain.RoleMember}}
	if svc.CanGovern(context.Background(), memberP) || svc.CanGovernAll(context.Background(), memberP) {
		t.Fatal("普通成员不应有任何巡检权限")
	}
	list2, err := svc.ListEmployees(context.Background(), memberP, "available")
	if err != nil {
		t.Fatal(err)
	}
	if hasEmployee(list2, emp.ID) {
		t.Fatal("普通成员不应看到他人私有 Agent（列表按可见性收口）")
	}
}

func hasEmployee(list []domain.Employee, id string) bool {
	for _, e := range list {
		if e.ID == id {
			return true
		}
	}
	return false
}

// 管理员被降级时，其手头待办必须回流企业管理员池（不能变成孤儿单）。
func TestDemotingApproverEscalatesPending(t *testing.T) {
	store, svc, ea, leader, member := seedTeam(t)
	emp, err := svc.CreateEmployee(context.Background(), member, specInput("待审批 Agent"))
	if err != nil {
		t.Fatal(err)
	}
	ap, err := svc.SubmitApproval(context.Background(), member, emp.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if ap.AssigneeID != idLeader {
		t.Fatalf("前置条件失败：应指派给 Leader，实际 %q", ap.AssigneeID)
	}

	if _, err := svc.SetMemberRoles(context.Background(), ea, idLeader, []string{domain.RoleMember}); err != nil {
		t.Fatal(err)
	}
	got, err := store.GetApproval(context.Background(), "t1", ap.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.AssigneeID != "" {
		t.Fatalf("待办应回流企业管理员池，实际 %q", got.AssigneeID)
	}
	found := false
	for _, a := range store.audits {
		if a.Action == "approval.escalated" {
			found = true
		}
	}
	if !found {
		t.Fatal("回流动作必须落审计")
	}
	_ = leader
}

// P1-4（防重）：同一申请人对同一目标的同类申请只允许一条 pending。
func TestDuplicateApprovalRejected(t *testing.T) {
	_, svc, _, _, member := seedTeam(t)
	emp, err := svc.CreateEmployee(context.Background(), member, specInput("防重 Agent"))
	if err != nil {
		t.Fatal(err)
	}
	in := ApprovalCreateInput{Kind: kindChannel, TargetID: emp.ID, Payload: map[string]any{"channel_ids": []any{"01930000-0000-7000-8000-0000000000c1"}}}
	if _, err := svc.CreateApproval(context.Background(), member, in); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateApproval(context.Background(), member, in); err == nil {
		t.Fatal("重复提交应被拒")
	} else if ae := asAppError(t, err); ae.Code != "SB-CP-1002" {
		t.Fatalf("应 409 SB-CP-1002: %+v", ae)
	}

	// 不同 Agent 的同类申请互不冲突
	emp2, _ := svc.CreateEmployee(context.Background(), member, specInput("第二个 Agent"))
	if _, err := svc.CreateApproval(context.Background(), member, ApprovalCreateInput{
		Kind: kindChannel, TargetID: emp2.ID, Payload: map[string]any{"channel_ids": []any{"01930000-0000-7000-8000-0000000000c2"}},
	}); err != nil {
		t.Fatalf("不同目标的同类申请应允许各自一条: %v", err)
	}
}

// 回归：新建成员保留分组/直属关系（未填时继承管理员分组）；管理员可修改管辖范围内分组。
func TestTeamGroupCreateAndEdit(t *testing.T) {
	store, svc, ea, leader, member := seedTeam(t)
	ctx := context.Background()
	// 分组是权威字典：先把目标分组建出来，再改组（杜绝手敲脏值）
	for _, name := range []string{"研发三组", "运维二组"} {
		if _, err := svc.CreateTeam(ctx, ea, TeamInput{Name: name}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := svc.SetMemberTeam(ctx, ea, idLeader, "研发三组", false); err != nil {
		t.Fatal(err)
	}
	// 未建过的分组必须被拒（注册/改组都不能凭空造组）
	if _, err := svc.SetMemberTeam(ctx, ea, idLeader, "幽灵组", false); err == nil {
		t.Fatal("未在字典中的分组应被拒")
	}
	// 团队管理员开号不填 team_name → 自动继承自己的团队名
	created, err := svc.CreateMemberByAdmin(ctx, leader, CreateMemberInput{
		Email: "newbie@t.test", Password: "Password@123", DisplayName: "王强",
	})
	if err != nil {
		t.Fatal(err)
	}
	if created.ManagerID != idLeader || created.TeamName != "研发三组" {
		t.Fatalf("应继承直属管理员与分组: manager=%q team=%q", created.ManagerID, created.TeamName)
	}
	// 团队管理员可修改直属下属分组，但不能改 EA 分组
	if _, err := svc.SetMemberTeam(ctx, leader, created.ID, "运维二组", false); err != nil {
		t.Fatal(err)
	}
	if got := store.members[created.ID].TeamName; got != "运维二组" {
		t.Fatalf("team_name 未落库: %q", got)
	}
	if _, err := svc.SetMemberTeam(ctx, leader, ea.MemberID, "非法改名", false); err == nil {
		t.Fatal("团队管理员不得越权修改企业管理员分组")
	}
	if _, err := svc.SetMemberTeam(ctx, member, created.ID, "非法", false); err == nil {
		t.Fatal("普通成员不得修改分组")
	}
}

// 回归：本团队共享审批可正常提交并由直属 Leader 单步批准；普通团队管理员严禁批准企业管理员池（assignee_id=""）。
func TestTeamShareApprovalAndEAPoolGuard(t *testing.T) {
	store, svc, ea, leader, member := seedTeam(t)
	ctx := context.Background()
	emp, err := svc.CreateEmployee(ctx, member, specInput("团队共享助手"))
	if err != nil {
		t.Fatal(err)
	}
	// 1. 本团队共享审批 → 指派给直属 Leader
	apTeam, err := svc.CreateApproval(ctx, member, ApprovalCreateInput{
		Kind: kindShare, TargetID: emp.ID,
		Payload: map[string]any{"visibility_scope": "team", "reason": "组内协作"},
	})
	if err != nil {
		t.Fatalf("本团队共享审批不应报 422: %v", err)
	}
	if apTeam.AssigneeID != idLeader {
		t.Fatalf("team 共享应指派给直属 Leader: %q", apTeam.AssigneeID)
	}
	if _, err := svc.DecideApproval(ctx, leader, apTeam.ID, "approve", "允许组内共享", apTeam.Version); err != nil {
		t.Fatalf("Leader 批准本团队共享失败: %v", err)
	}
	if got := store.employees[emp.ID].VisibilityScope; got != "team" {
		t.Fatalf("批准后应团队可见: %q", got)
	}

	// 2. 全企业共享 → 企业管理员池，团队管理员不得批准
	apOrg, err := svc.CreateApproval(ctx, member, ApprovalCreateInput{
		Kind: kindShare, TargetID: emp.ID,
		Payload: map[string]any{"visibility_scope": "all", "reason": "全公司复用"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if apOrg.AssigneeID != "" {
		t.Fatalf("全企业共享应进企业管理员池: %q", apOrg.AssigneeID)
	}
	if _, err := svc.DecideApproval(ctx, leader, apOrg.ID, "approve", "尝试越权终审", apOrg.Version); err == nil {
		t.Fatal("普通团队管理员绝不能批准企业管理员池")
	} else if ae := asAppError(t, err); ae.Status != 403 {
		t.Fatalf("越权审批 EA 池应 403，实际 %+v", ae)
	}
	if _, err := svc.DecideApproval(ctx, ea, apOrg.ID, "approve", "终审放行", apOrg.Version); err != nil {
		t.Fatal(err)
	}
}

// 回归：发布审批被驳回后 Agent 状态回退 rejected；停用后可恢复为草稿；审批期间 Agent 被停用则终审 409 拒批。
func TestPublishRejectRestoreAndTOCTOU(t *testing.T) {
	store, svc, ea, leader, member := seedTeam(t)
	ctx := context.Background()
	emp, err := svc.CreateEmployee(ctx, member, specInput("发布回退助手"))
	if err != nil {
		t.Fatal(err)
	}
	ap, err := svc.SubmitApproval(ctx, member, emp.ID, "请审核")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DecideApproval(ctx, leader, ap.ID, "reject", "提示词不完整", 0); err != nil {
		t.Fatal(err)
	}
	if got := store.employees[emp.ID].Status; got != domain.StatusRejected {
		t.Fatalf("发布审批驳回后状态应回到 rejected，实际 %q", got)
	}

	// 再次提审后若被管理员紧急停用，终审批准必须 409 TOCTOU 拒绝
	ap2, err := svc.SubmitApproval(ctx, member, emp.ID, "已修改")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.DisableEmployee(ctx, ea, emp.ID, "紧急停用"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DecideApproval(ctx, leader, ap2.ID, "approve", "通过", 0); err == nil {
		t.Fatal("已停用的 Agent 审批通过应被 TOCTOU 拒绝")
	} else if ae := asAppError(t, err); ae.Status != 409 {
		t.Fatalf("TOCTOU 应 409，实际 %+v", ae)
	}

	// 恢复为草稿
	if err := svc.RestoreEmployee(ctx, ea, emp.ID); err != nil {
		t.Fatal(err)
	}
	if got := store.employees[emp.ID].Status; got != domain.StatusDraft {
		t.Fatalf("恢复后状态应为 draft，实际 %q", got)
	}
}

// 唯一文档类型回归：保存 AgentSpec 会整体替换草稿（没有第二套表单可以「部分覆盖」），
// 并且列表展示名跟着 spec.identity.display_name 走。
func TestSaveAgentSpecReplacesDraftWholesale(t *testing.T) {
	store, svc, _, _, member := seedTeam(t)
	ctx := context.Background()
	emp, err := svc.CreateEmployee(ctx, member, specInput("初版助手"))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := svc.SaveAgentSpec(ctx, member, emp.ID, testSpecJSON("改名不丢编排")); err != nil {
		t.Fatal(err)
	}
	got := store.employees[emp.ID]
	if got.Mode != "advanced" || got.DisplayName != "改名不丢编排" {
		t.Fatalf("保存后形态不对: mode=%q name=%q", got.Mode, got.DisplayName)
	}
	if strings.Contains(string(got.DraftDSL), "schema_version") {
		t.Fatalf("落库的规格不应再有 schema_version: %s", got.DraftDSL)
	}
}
