package app

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	kitredis "staffbot/kit/redis"
	"staffbot/services/control-plane/domain"
)

// remindFixture 造一张「两步审批、当前在第 1 步」的单：
//   - 申请人 m-app（团队管理员，But 被排除）
//   - 第 1 步 assignee = m-mgr（团队管理员，有 approval.decide）
//   - 企业管理员 m-ea1 / m-ea2（恒可批，兜底池）
//   - m-plain 普通成员（无 approval.decide → 不是候选）
func remindFixture(t *testing.T) (*Service, *fakeNotifier, domain.Principal) {
	t.Helper()
	st := newMemStore()
	st.addMember("m-app", "app@s.dev", "Pass1234!", domain.RoleMember)
	st.addMember("m-mgr", "mgr@s.dev", "Pass1234!", domain.RoleAdmin)
	st.addMember("m-ea1", "ea1@s.dev", "Pass1234!", domain.RoleEnterpriseAdmin)
	st.addMember("m-ea2", "ea2@s.dev", "Pass1234!", domain.RoleEnterpriseAdmin)
	st.addMember("m-plain", "plain@s.dev", "Pass1234!", domain.RoleMember)
	st.members["m-mgr"].TeamName = "研发一组"

	svc := New(st, nil, nil, "t1", nil)
	// 冷却时钟跟着 svc.Now 走：测试靠推进注入时钟验证「10 分钟后可再催」，
	// 冷却若用真实时钟，这条断言就只能靠 sleep（慢且不稳）。
	cool := kitredis.NewMemoryCooldown()
	cool.Now = func() time.Time { return svc.Now() }
	svc.Cool = cool
	f := &fakeNotifier{}
	svc.SetNotifier(f)

	ap := &domain.Approval{
		ID: "ap1", TenantID: "t1", Kind: kindShare, ApplicantID: "m-app", ApplicantName: "测试成员",
		TargetType: "employee", TargetID: "e1", AssigneeID: "m-mgr", Status: "pending", Version: 1,
	}
	if err := st.CreateApproval(context.Background(), ap); err != nil {
		t.Fatal(err)
	}
	return svc, f, domain.Principal{TenantID: "t1", MemberID: "m-app", Roles: []string{domain.RoleMember}}
}

// 候选人 = 当前步骤 assignee + 企业管理员池；排除申请人、排除无 approval.decide 的普通成员。
func TestRemindCandidatesResolveByPermission(t *testing.T) {
	svc, f, p := remindFixture(t)
	// 只有 m-mgr 绑了 IM
	f.bound = []string{"m-mgr"}
	list, err := svc.RemindCandidates(context.Background(), p, "ap1")
	if err != nil {
		t.Fatalf("candidates: %v", err)
	}
	byID := map[string]RemindCandidate{}
	for _, c := range list {
		byID[c.MemberID] = c
	}
	if _, ok := byID["m-app"]; ok {
		t.Fatal("申请人本人不能出现在候选里")
	}
	if _, ok := byID["m-plain"]; ok {
		t.Fatal("没有 approval.decide 的普通成员不是合法审批人")
	}
	for _, want := range []string{"m-mgr", "m-ea1", "m-ea2"} {
		if _, ok := byID[want]; !ok {
			t.Fatalf("缺少合法审批人 %s：%+v", want, list)
		}
	}
	if !byID["m-mgr"].IMBound {
		t.Fatal("m-mgr 已绑定，应标 im_bound=true")
	}
	if byID["m-ea1"].IMBound {
		t.Fatal("未绑定必须如实标 false")
	}
	if !strings.Contains(byID["m-ea1"].BindingNote, "未绑定") {
		t.Fatalf("未绑定必须给出清晰原因: %+v", byID["m-ea1"])
	}
	if byID["m-mgr"].Role != domain.RoleAdmin || byID["m-ea1"].Role != domain.RoleEnterpriseAdmin {
		t.Fatalf("角色展示错误: %+v", list)
	}
}

// 非申请人：403（且不是 404 —— 这是一张自己的租户里真实存在的单）。
func TestRemindRejectsNonApplicant(t *testing.T) {
	svc, _, _ := remindFixture(t)
	other := domain.Principal{TenantID: "t1", MemberID: "m-plain", Roles: []string{domain.RoleMember}}
	_, err := svc.RemindCandidates(context.Background(), other, "ap1")
	if err == nil {
		t.Fatal("他人不得查看/催办我的申请")
	}
	if ae := asAppError(t, err); ae.Status != 403 {
		t.Fatalf("应为 403，实际 %d %s", ae.Status, ae.Code)
	}
	_, err = svc.Remind(context.Background(), other, "ap1", []string{"m-mgr"}, "")
	if ae := asAppError(t, err); ae.Status != 403 {
		t.Fatalf("催办也应为 403，实际 %d", ae.Status)
	}
}

// 已处理的单：409（不需要再催）。
func TestRemindRejectsNonPending(t *testing.T) {
	svc, _, p := remindFixture(t)
	st := svc.Store.(*memStore)
	st.approvals["ap1"].Status = "approved"
	_, err := svc.Remind(context.Background(), p, "ap1", []string{"m-mgr"}, "")
	if ae := asAppError(t, err); ae.Status != 409 {
		t.Fatalf("已处理应为 409，实际 %v", err)
	}
}

// 伪造无权成员 ID：403，且一条都不发（防骚扰红线）。
func TestRemindRejectsIllegalApproverIDs(t *testing.T) {
	svc, f, p := remindFixture(t)
	_, err := svc.Remind(context.Background(), p, "ap1", []string{"m-mgr", "m-plain"}, "")
	if ae := asAppError(t, err); ae.Status != 403 {
		t.Fatalf("传入无权成员应 403，实际 %v", err)
	}
	if got := f.memberCallsSnapshot(); len(got) != 0 {
		t.Fatalf("校验失败时一条都不能发: %v", got)
	}
}

// 多选 2 位合法审批人 → 2 人都收到定向私聊，并落审计。
func TestRemindSendsToSelectedApprovers(t *testing.T) {
	svc, f, p := remindFixture(t)
	res, err := svc.Remind(context.Background(), p, "ap1", []string{"m-mgr", "m-ea1"}, "今天下午要发布")
	if err != nil {
		t.Fatalf("remind: %v", err)
	}
	if len(res.Sent) != 2 || len(res.Failed) != 0 || len(res.SkippedCooldown) != 0 {
		t.Fatalf("应 2 人送达: %+v", res)
	}
	if got := f.memberCallsSnapshot(); len(got) != 2 {
		t.Fatalf("应发 2 条定向私聊: %v", got)
	}
	for _, c := range f.memberCallsSnapshot() {
		if !strings.Contains(c, "审批催办") {
			t.Fatalf("催办文案应含标题: %q", c)
		}
	}
	// 审计：action/target/delivered/failed 全都要有
	var found bool
	for _, a := range svc.Store.(*memStore).audits {
		if a.Action != "approval.remind" || a.ResourceID != "ap1" {
			continue
		}
		found = true
		var detail struct {
			Target    []string `json:"target_approver_ids"`
			Delivered []string `json:"delivered_ids"`
			Failed    []string `json:"failed_ids"`
		}
		if err := json.Unmarshal(a.Detail, &detail); err != nil {
			t.Fatalf("审计详情不是 JSON: %v", err)
		}
		if len(detail.Target) != 2 || len(detail.Delivered) != 2 || len(detail.Failed) != 0 {
			t.Fatalf("审计字段不完整: %+v", detail)
		}
	}
	if !found {
		t.Fatal("必须落 approval.remind 审计")
	}
}

// 10 分钟内再次催同一人 → skipped_cooldown，不重复推送。
func TestRemindCooldownBlocksRepeat(t *testing.T) {
	svc, f, p := remindFixture(t)
	if _, err := svc.Remind(context.Background(), p, "ap1", []string{"m-mgr"}, ""); err != nil {
		t.Fatal(err)
	}
	res, err := svc.Remind(context.Background(), p, "ap1", []string{"m-mgr", "m-ea1"}, "")
	if err != nil {
		t.Fatalf("remind again: %v", err)
	}
	if len(res.SkippedCooldown) != 1 || res.SkippedCooldown[0].MemberID != "m-mgr" {
		t.Fatalf("m-mgr 应被冷却: %+v", res)
	}
	if res.SkippedCooldown[0].RemainingSec <= 0 || res.SkippedCooldown[0].RemainingSec > 600 {
		t.Fatalf("剩余秒数应在 (0,600]: %+v", res.SkippedCooldown[0])
	}
	if len(res.Sent) != 1 || res.Sent[0].MemberID != "m-ea1" {
		t.Fatalf("m-ea1 首次催办应送达: %+v", res)
	}
	if got := f.memberCallsSnapshot(); len(got) != 2 {
		t.Fatalf("总发送数应为 2（不含被冷却那条）: %v", got)
	}
	// 冷却候选中要能看到剩余秒数，前端据此置灰。
	list, _ := svc.RemindCandidates(context.Background(), p, "ap1")
	for _, c := range list {
		if c.MemberID == "m-mgr" && c.CooldownRemainingSec <= 0 {
			t.Fatalf("冷却中应在候选里显示剩余秒数: %+v", c)
		}
	}
	// 10 分钟后可再次催办（用注入时钟验证，不 sleep）。
	svc.Now = func() time.Time { return time.Now().Add(11 * time.Minute) }
	res, err = svc.Remind(context.Background(), p, "ap1", []string{"m-mgr"}, "")
	if err != nil || len(res.Sent) != 1 {
		t.Fatalf("冷却过期后应可再催: %+v err=%v", res, err)
	}
}

// 未绑定 IM → failed 且原因明确（不禁默丢弃）。
func TestRemindReportsUnboundApprover(t *testing.T) {
	svc, f, p := remindFixture(t)
	f.memberFail = &AppError{Status: 409, Code: "SB-NOTIFY-1002", Message: "对方未绑定 IM"}
	res, err := svc.Remind(context.Background(), p, "ap1", []string{"m-ea1"}, "")
	if err != nil {
		t.Fatalf("remind: %v", err)
	}
	if len(res.Sent) != 0 || len(res.Failed) != 1 {
		t.Fatalf("应 1 条失败: %+v", res)
	}
	if !strings.Contains(res.Failed[0].Reason, "未绑定") {
		t.Fatalf("原因应明确: %+v", res.Failed[0])
	}
	// 发送失败不写冷却：允许立刻重试
	f.memberFail = nil
	res, err = svc.Remind(context.Background(), p, "ap1", []string{"m-ea1"}, "")
	if err != nil || len(res.Sent) != 1 {
		t.Fatalf("失败后应可重试: %+v err=%v", res, err)
	}
}

// 附言超 120 字 / 空选人：422（在发消息之前拦掉）。
func TestRemindInputValidation(t *testing.T) {
	svc, f, p := remindFixture(t)
	if _, err := svc.Remind(context.Background(), p, "ap1", nil, ""); err == nil {
		t.Fatal("空选人应 422")
	} else if ae := asAppError(t, err); ae.Status != 422 {
		t.Fatalf("应为 422，实际 %d", ae.Status)
	}
	long := strings.Repeat("催", 121)
	if _, err := svc.Remind(context.Background(), p, "ap1", []string{"m-mgr"}, long); err == nil {
		t.Fatal("超长附言应 422")
	}
	if got := f.memberCallsSnapshot(); len(got) != 0 {
		t.Fatalf("校验失败不得发消息: %v", got)
	}
}

// 网关不可用时，候选仍可列出但必须标注「无法确认」而不是假装已绑定。
func TestRemindCandidatesBindingLookupFailure(t *testing.T) {
	svc, f, p := remindFixture(t)
	f.boundErr = errors.New("im 网关 500")
	list, err := svc.RemindCandidates(context.Background(), p, "ap1")
	if err != nil {
		t.Fatalf("候选列表不应因网关故障失败: %v", err)
	}
	for _, c := range list {
		if c.IMBound {
			t.Fatalf("查询失败不能假装已绑定: %+v", c)
		}
		if !strings.Contains(c.BindingNote, "无法确认") {
			t.Fatalf("必须说明是「无法确认」: %+v", c)
		}
	}
}
