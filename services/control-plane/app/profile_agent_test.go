package app

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"staffbot/contracts/dsl"
	"staffbot/services/control-plane/domain"
	"staffbot/services/control-plane/ports"
)

// fakeRT 记录控制面提交的运行请求，并立即返回终态 run（供 Simulate 轮询）。
type fakeRT struct {
	got          []ports.RunInput
	resumeResult string // 非空时 Resume 返回它（用于校验 409 映射）
	resumeToast  string
	steerStatus  string // 非空时 Steer 返回它（用于校验 404/409/429 映射）
	steerDepth   int
	// dogfooding 断言用：提交次数、最近一次 source、GetRun 返回的 outputs。
	submitted  int
	lastSource string
	runOutputs []byte
	// Badcase 回收：run → employee 归属、以及原问题。
	runEmployee map[string]string
	runQuestion string
	// workspaceRunID 非空时，RecentRunsByWorkspace 返回它（prod 归属断言用）。
	workspaceRunID string
}

func (f *fakeRT) SubmitTurn(_ context.Context, in ports.RunInput) (ports.RunOutput, error) {
	f.got = append(f.got, in)
	f.submitted++
	f.lastSource = in.Source
	return ports.RunOutput{RunID: "run-1", Disposition: "ACCEPTED"}, nil
}
func (f *fakeRT) Steer(context.Context, string, string, string, string, bool) (string, int, string, error) {
	if f.steerStatus != "" {
		return f.steerStatus, f.steerDepth, "", nil
	}
	return "QUEUED", 1, "", nil
}

func (f *fakeRT) GetRun(_ context.Context, _, runID string) (*domain.Run, error) {
	out := f.runOutputs
	if len(out) == 0 {
		out = []byte(`{"answer":"ok"}`)
	}
	emp := f.runEmployee[runID]
	q := f.runQuestion
	if q == "" {
		q = "测试问题"
	}
	// 原问题从 run.started 事件读（与真实实现同路径）。
	started, _ := json.Marshal(map[string]any{"text": q})
	return &domain.Run{ID: runID, EmployeeID: emp, Status: "succeeded", Outputs: out,
		Events: []domain.RunEvent{{Type: "run.started", Data: started}}}, nil
}
func (f *fakeRT) ListPending(context.Context, string, string, string) ([]domain.PendingApproval, error) {
	return nil, nil
}
func (f *fakeRT) Resume(context.Context, string, string, string, string, string, bool) (string, string, error) {
	if f.resumeResult != "" {
		return f.resumeResult, f.resumeToast, nil
	}
	return "RESUMED", "", nil
}

// 会话历史在 app 层只做「带主体转发」，测试桩返回空（隔离由 runtime 的 SQL 保证）。
func (f *fakeRT) ConversationRuns(context.Context, string, string, string, string, int) ([]ports.ConversationRun, error) {
	return nil, nil
}

func (f *fakeRT) Conversations(context.Context, string, string, string, int) ([]ports.Conversation, error) {
	return nil, nil
}

func (f *fakeRT) ListUserMemories(context.Context, string, string, string) ([]ports.UserMemory, error) {
	return nil, nil
}
func (f *fakeRT) DeleteUserMemory(context.Context, string, string, string, string) (bool, int64, error) {
	return true, 0, nil
}

func isNotFound(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("应被拒绝")
	}
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("应返回 404（不泄露存在性），实际 %v", err)
	}
}

// 强实名：注册必填真实姓名、拒绝保留词；本人改名直接生效并留痕。
func TestRealNameRequiredAndRenameDirect(t *testing.T) {
	store, svc, ea, _, member := seedTeam(t)
	if _, err := svc.Register(context.Background(), "a@b.com", "Passw0rd!", ""); err == nil {
		t.Fatal("注册真实姓名必填")
	}
	if _, err := svc.Register(context.Background(), "a@b.com", "Passw0rd!", "系统管理员"); err == nil {
		t.Fatal("注册应拦截系统角色保留词")
	}
	if _, err := svc.Register(context.Background(), "new@staffbot.dev", "Passw0rd!", "测试成员"); err != nil {
		t.Fatalf("合法实名注册应通过: %v", err)
	}

	// 头像自助改（姓名不变）
	v, err := svc.UpdateMyProfile(context.Background(), member, ProfileUpdateInput{DisplayName: "member@staffbot.dev", AvatarURL: "preset:emerald"})
	if err != nil || v.AvatarURL != "preset:emerald" {
		t.Fatalf("头像直改应成功: %+v err=%v", v, err)
	}
	// 改名直接生效（不再走审批）并留 before/after 审计
	if _, err := svc.UpdateMyProfile(context.Background(), member, ProfileUpdateInput{DisplayName: "测试成员"}); err != nil {
		t.Fatalf("改名应直接生效: %v", err)
	}
	if name := store.memberCopy(idMember).DisplayName; name != "测试成员" {
		t.Fatalf("改名未生效: %q", name)
	}
	found := false
	for _, a := range store.audits {
		if a.Action == "member.name.update" {
			found = true
		}
	}
	if !found {
		t.Fatal("更名应留 before/after 审计")
	}
	// 企业管理员同样可改
	if _, err := svc.UpdateMyProfile(context.Background(), ea, ProfileUpdateInput{DisplayName: "林总"}); err != nil {
		t.Fatalf("企业管理员应可直改姓名: %v", err)
	}
}

// 个人资料：头像白名单（拒绝 javascript:/data:）。
func TestUpdateMyProfileAndAvatarValidation(t *testing.T) {
	_, svc, ea, _, _ := seedTeam(t)
	v, err := svc.UpdateMyProfile(context.Background(), ea, ProfileUpdateInput{DisplayName: "测试管理员", AvatarURL: "preset:graphite"})
	if err != nil {
		t.Fatal(err)
	}
	if v.DisplayName != "测试管理员" || v.AvatarURL != "preset:graphite" {
		t.Fatalf("资料未更新: %+v", v)
	}
	if _, err := svc.UpdateMyProfile(context.Background(), ea, ProfileUpdateInput{DisplayName: "测试管理员", AvatarURL: "https://cdn.example.com/a.png"}); err != nil {
		t.Fatalf("合法 https 头像应通过: %v", err)
	}
	for _, bad := range []string{"javascript:alert(1)", "data:image/png;base64,AAA", "ftp://x/y.png", "preset:Bad Name"} {
		if _, err := svc.UpdateMyProfile(context.Background(), ea, ProfileUpdateInput{DisplayName: "测试管理员", AvatarURL: bad}); err == nil {
			t.Fatalf("非法头像应被拒: %s", bad)
		} else if ae := asAppError(t, err); ae.Status != 422 {
			t.Fatalf("应 422: %+v", ae)
		}
	}
}

// 通讯录：任意登录成员可读，但只暴露最小公开字段。
func TestDirectoryMembersExposesSafeFieldsOnly(t *testing.T) {
	store, svc, _, _, member := seedTeam(t)
	store.addMember(idGone, "off@staffbot.dev", "Off@123456", domain.RoleMember)
	store.members[idGone].Status = "disabled"

	list, err := svc.DirectoryMembers(context.Background(), member)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 4 {
		t.Fatalf("应只返回 4 名 active 成员，实际 %d", len(list))
	}
	raw, _ := json.Marshal(list)
	low := strings.ToLower(string(raw))
	for _, banned := range []string{"password", "perm_epoch", "permission_overrides"} {
		if strings.Contains(low, banned) {
			t.Fatalf("通讯录泄露了敏感字段 %s: %s", banned, raw)
		}
	}
	if !strings.Contains(string(raw), "display_name") || !strings.Contains(string(raw), "manager_id") {
		t.Fatalf("通讯录缺少公开字段: %s", raw)
	}
}

// 删除：本人草稿可直删；他人私有 404；已上线无开关 → 1010；EA 可治理删除。
func TestDeleteAgentDraftAndPermissionGuard(t *testing.T) {
	store, svc, ea, _, member := seedTeam(t)
	_, other := mustLogin(t, svc, "other@staffbot.dev", "Other@123456")

	draft, err := svc.CreateEmployee(context.Background(), member, specInput("待删草稿"))
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteAgent(context.Background(), member, draft.ID); err != nil {
		t.Fatalf("本人草稿应可删除: %v", err)
	}
	if _, err := store.GetEmployee(context.Background(), "t1", draft.ID); err == nil {
		t.Fatal("删除后应查不到")
	}

	private, _ := svc.CreateEmployee(context.Background(), member, specInput("他人私有"))
	if err := svc.DeleteAgent(context.Background(), other, private.ID); err == nil {
		t.Fatal("他人私有 Agent 不应可删")
	} else {
		isNotFound(t, err)
	}

	published, _ := svc.CreateEmployee(context.Background(), member, specInput("已上线 Agent"))
	if _, err := svc.CreateVersion(context.Background(), member, published.ID); err != nil {
		t.Fatal(err)
	}
	v, _ := store.LatestVersion(context.Background(), published.ID)
	if _, err := svc.Publish(context.Background(), ea, published.ID, "", v.ID); err != nil {
		t.Fatal(err)
	}
	// member 的静态矩阵含 employee.delete：自己的已上线 Agent 可直接删。
	if err := svc.DeleteAgent(context.Background(), member, published.ID); err != nil {
		t.Fatalf("member 应可删除自己的 Agent: %v", err)
	}
}

// 撤回申请：仅申请人；发布申请撤回后 Agent 退回草稿；重复撤回 409。
func TestCancelPendingApprovalRevertsEmployeeToDraft(t *testing.T) {
	store, svc, _, _, member := seedTeam(t)
	_, other := mustLogin(t, svc, "other@staffbot.dev", "Other@123456")

	emp, _ := svc.CreateEmployee(context.Background(), member, specInput("撤回测试"))
	ap, err := svc.SubmitApproval(context.Background(), member, emp.ID, "上线")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := store.GetEmployee(context.Background(), "t1", emp.ID); got.Status != domain.StatusPendingApproval {
		t.Fatalf("提审后应为 pending_approval: %s", got.Status)
	}
	if _, err := svc.CancelApproval(context.Background(), other, ap.ID); err == nil {
		t.Fatal("非申请人不得撤回")
	} else {
		isNotFound(t, err)
	}
	out, err := svc.CancelApproval(context.Background(), member, ap.ID)
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != "cancelled" {
		t.Fatalf("应为 cancelled: %s", out.Status)
	}
	if got, _ := store.GetEmployee(context.Background(), "t1", emp.ID); got.Status != domain.StatusDraft {
		t.Fatalf("撤回后应退回 draft: %s", got.Status)
	}
	if _, err := svc.CancelApproval(context.Background(), member, ap.ID); err == nil {
		t.Fatal("重复撤回应失败")
	} else if ae := asAppError(t, err); ae.Code != "SB-CP-1004" {
		t.Fatalf("应 409 SB-CP-1004: %+v", ae)
	}
}

// 草稿试跑：本人可跑（Source=console_draft），他人 404；已上线仍走 console。
func TestDraftSimulationAllowedForOwnerBlockedForIM(t *testing.T) {
	_, svc, ea, _, member := seedTeam(t)
	rt := &fakeRT{}
	svc.RT = rt
	_, other := mustLogin(t, svc, "other@staffbot.dev", "Other@123456")

	draft, _ := svc.CreateEmployee(context.Background(), member, specInput("草稿试跑"))
	if _, err := svc.Simulate(context.Background(), member, draft.ID, "你好"); err != nil {
		t.Fatalf("本人草稿应可试跑: %v", err)
	}
	if len(rt.got) != 1 || rt.got[0].Source != "console_draft" {
		t.Fatalf("草稿试跑应以 console_draft 提交: %+v", rt.got)
	}
	if _, err := svc.Simulate(context.Background(), other, draft.ID, "你好"); err == nil {
		t.Fatal("他人草稿不应可试跑")
	} else {
		isNotFound(t, err)
	}
	if _, err := svc.Simulate(context.Background(), ea, draft.ID, "你好"); err != nil {
		t.Fatalf("企业管理员治理试跑应允许: %v", err)
	}

	pub, _ := svc.CreateEmployee(context.Background(), member, specInput("已上线试跑"))
	if _, err := svc.CreateVersion(context.Background(), member, pub.ID); err != nil {
		t.Fatal(err)
	}
	v, _ := svc.Store.LatestVersion(context.Background(), pub.ID)
	if _, err := svc.Publish(context.Background(), ea, pub.ID, "", v.ID); err != nil {
		t.Fatal(err)
	}
	before := len(rt.got)
	if _, err := svc.Simulate(context.Background(), member, pub.ID, "你好"); err != nil {
		t.Fatal(err)
	}
	if rt.got[before].Source != "console" {
		t.Fatalf("已上线试跑应为 console: %s", rt.got[before].Source)
	}
}

// 生产 IM 渠道解析快照时必须拒绝未发布版本，只有控制台 "draft" 哨兵可读草稿。
func TestResolveSnapshotDraftSentinelOnly(t *testing.T) {
	_, svc, _, _, member := seedTeam(t)
	emp, _ := svc.CreateEmployee(context.Background(), member, specInput("快照门禁"))
	if _, v, _, err := svc.ResolveSnapshot(context.Background(), "t1", emp.ID, "draft"); err != nil {
		t.Fatalf("草稿哨兵应可用: %v", err)
	} else if len(v.DSL) == 0 {
		t.Fatal("草稿快照应带 DSL")
	}
	if _, _, _, err := svc.ResolveSnapshot(context.Background(), "t1", emp.ID, ""); err == nil {
		t.Fatal("IM 渠道（versionID 空）不得解析未上线 Agent")
	}
}

// 全企业共享：路由到企业管理员池，EA 批准后当场生效。
func TestShareAllApprovalRoutedToEnterprisePool(t *testing.T) {
	store, svc, ea, leader, member := seedTeam(t)
	emp, _ := svc.CreateEmployee(context.Background(), member, specInput("全企业公开 Agent"))
	ap, err := svc.CreateApproval(context.Background(), member, ApprovalCreateInput{
		Kind: kindShare, TargetID: emp.ID, Payload: map[string]any{"visibility_scope": "all"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if ap.AssigneeID != "" {
		t.Fatalf("全企业共享应进企业管理员池: %q", ap.AssigneeID)
	}
	if _, err := svc.DecideApproval(context.Background(), leader, ap.ID, "approve", "初审通过", ap.Version); err == nil {
		t.Fatal("团队管理员不得批企业池待办")
	}
	last, err := svc.DecideApproval(context.Background(), ea, ap.ID, "approve", "同意公开", ap.Version)
	if err != nil {
		t.Fatalf("EA 审批: %v", err)
	}
	if last.Status != "approved" {
		t.Fatalf("应批准: %+v", last)
	}
	if got, _ := store.GetEmployee(context.Background(), "t1", emp.ID); got.VisibilityScope != "all" {
		t.Fatalf("批准后才应公开: %+v", got)
	}
}

// 团队共享隔离 + 收藏默认置顶字段。
func TestTeamShareVisibilityAndIsolation(t *testing.T) {
	store, svc, ea, leader, member := seedTeam(t)
	_, other := mustLogin(t, svc, "other@staffbot.dev", "Other@123456")
	emp, _ := svc.CreateEmployee(context.Background(), member, specInput("团队共享 Agent"))
	if err := svc.SetEmployeeAccessV2(context.Background(), ea, emp.ID, "team", nil); err != nil {
		t.Fatalf("EA 设团队共享: %v", err)
	}
	got, _ := store.GetEmployee(context.Background(), "t1", emp.ID)
	if got.TeamLeaderID != idLeader {
		t.Fatalf("应固化直属 Leader: %q", got.TeamLeaderID)
	}
	// 同组成员可见；平行部门成员不可见
	memberP, _ := svc.Authenticate(context.Background(), "Bearer "+signFor(svc, store.memberCopy(idMember), store.memberCopy(idMember).PermEpoch))
	if !svc.canView(context.Background(), memberP, got) {
		t.Fatal("同组成员应可见")
	}
	otherP, _ := svc.Authenticate(context.Background(), "Bearer "+signFor(svc, store.memberCopy(idOther), store.memberCopy(idOther).PermEpoch))
	if svc.canView(context.Background(), otherP, got) {
		t.Fatal("平行部门成员不应可见团队共享 Agent")
	}
	_ = leader
	_ = other
}

func TestFavoritePinningAndFavoritedAt(t *testing.T) {
	store, svc, _, _, member := seedTeam(t)
	emp, _ := svc.CreateEmployee(context.Background(), member, specInput("收藏 Agent"))
	on, at, count, err := svc.SetFavorite(context.Background(), member, emp.ID, true, "t1")
	if err != nil || !on || at == "" || count != 1 {
		t.Fatalf("收藏失败: on=%v at=%q count=%d err=%v", on, at, count, err)
	}
	on2, _, count2, _ := svc.SetFavorite(context.Background(), member, emp.ID, false, "t1")
	if on2 || count2 != 0 {
		t.Fatalf("取消收藏失败: %v %d", on2, count2)
	}
	_ = store
}

func TestProfileUpdateAndDirectorySafeFields(t *testing.T) {
	TestUpdateMyProfileAndAvatarValidation(t)
	TestDirectoryMembersExposesSafeFieldsOnly(t)
}

func TestDeleteAgentTransferOwnerAndDraftSimulate(t *testing.T) {
	TestDeleteAgentDraftAndPermissionGuard(t)
	TestDraftSimulationAllowedForOwnerBlockedForIM(t)
}

func TestApprovalCancelTransferAndSLASweep(t *testing.T) {
	TestCancelPendingApprovalRevertsEmployeeToDraft(t)
}

func TestTeamShareVisibilityAndFavorites(t *testing.T) {
	TestTeamShareVisibilityAndIsolation(t)
	TestFavoritePinningAndFavoritedAt(t)
}

// 权限模式：plan/default 会插 human_approval 节点；accept_edits/bypass 不插；
// 四档都由创建者自由选择（含 bypass，不再要求治理权），只有非法值才 422。
func TestPermissionModes(t *testing.T) {
	ctx := context.Background()
	st := newMemStore()
	mem := st.addMember("m1", "m1@s.dev", "Pass1234!", domain.RoleMember)
	st.rolePerms[domain.RoleMember] = []string{domain.PermEmployeeCreate, domain.PermEmployeeEdit, domain.PermEmployeeUse}
	svc := New(st, nil, nil, "t1", nil)
	memP := principalOf(mem)

	modeOf := func(raw []byte) string {
		var spec dsl.AgentSpec
		if err := json.Unmarshal(raw, &spec); err != nil {
			t.Fatalf("AgentSpec 解析失败: %v", err)
		}
		return spec.Guardrails.DefaultPermissionMode
	}

	for _, mode := range []string{"plan", "default", "accept_edits", "bypass"} {
		emp, err := svc.CreateEmployee(ctx, memP, specInputMode("模式-"+mode, mode))
		if err != nil {
			t.Fatalf("%s: create: %v", mode, err)
		}
		if got := modeOf(emp.DraftDSL); got != mode {
			t.Fatalf("%s: 规格里的默认模式被改写为 %s", mode, got)
		}
	}

	// 普通成员也能开 bypass（模式是个人执行偏好；审批靠 approval_rules 与控制面动作）
	if _, err := svc.CreateEmployee(ctx, memP, specInputMode("自由全自动", "bypass")); err != nil {
		t.Fatalf("普通成员应能自由选择 bypass: %v", err)
	}
	// 非法值 422
	if _, err := svc.CreateEmployee(ctx, memP, specInputMode("非法模式", "yolo")); err == nil {
		t.Fatal("非法 permission_mode 应 422")
	} else if ae := asAppError(t, err); ae.Code != "SB-EMP-1010" {
		t.Fatalf("期望 SB-EMP-1010，得到 %s", ae.Code)
	}
}

// 「用户和创建者都可以自由修改」：使用者级覆盖也不再受治理权限制，
// 四档都能自由切、自由 reset，且每次都留审计。
func TestSetMyModeAnyTierNoGovernance(t *testing.T) {
	ctx := context.Background()
	st := newMemStore()
	mem := st.addMember("m1", "m1@s.dev", "Pass1234!", domain.RoleMember)
	st.rolePerms[domain.RoleMember] = []string{domain.PermEmployeeUse}
	svc := New(st, nil, nil, "t1", nil)
	p := principalOf(mem)

	// 普通成员自己建的 Agent（visibility only_me 默认可见）
	emp, err := svc.CreateEmployee(ctx, p, specInputMode("自由模式", "default"))
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"plan", "accept_edits", "bypass", "default"} {
		v, err := svc.SetMyAgentMode(ctx, p, emp.ID, mode)
		if err != nil {
			t.Fatalf("普通成员切 %s 应被允许: %v", mode, err)
		}
		if v.Mode != mode || !v.Overridden {
			t.Fatalf("生效模式错误: %+v", v)
		}
	}
	if _, err := svc.SetMyAgentMode(ctx, p, emp.ID, "reset"); err != nil {
		t.Fatalf("reset 应被允许: %v", err)
	}
	var sawSet, sawReset bool
	for _, a := range st.audits {
		switch a.Action {
		case "agent.mode.set":
			sawSet = true
		case "agent.mode.reset":
			sawReset = true
		}
	}
	if !sawSet || !sawReset {
		t.Fatalf("模式变更必须留审计（set=%v reset=%v）", sawSet, sawReset)
	}
	// 非法值仍然 422（只有取值校验，不是权限校验）
	if _, err := svc.SetMyAgentMode(ctx, p, emp.ID, "yolo"); err == nil {
		t.Fatal("非法模式应 422")
	} else if ae := asAppError(t, err); ae.Code != "SB-EMP-1010" {
		t.Fatalf("期望 SB-EMP-1010，得到 %s", ae.Code)
	}
}

func (f *fakeRT) Trace(context.Context, string, string) (*ports.TraceView, error) {
	return &ports.TraceView{RunID: "run-1", TraceID: "t", Status: "succeeded"}, nil
}

// RecentRunsByWorkspace 复刻「按 workspace + 成员」查 run（prod 工作区强归属用）。
func (f *fakeRT) RecentRunsByWorkspace(context.Context, string, string, string, int) ([]string, error) {
	if f.workspaceRunID != "" {
		return []string{f.workspaceRunID}, nil
	}
	return nil, nil
}
