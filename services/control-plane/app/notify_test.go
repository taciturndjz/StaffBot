package app

import (
	"context"
	"errors"
	"sync"
	"testing"

	"staffbot/services/control-plane/domain"
)

// fakeNotifier 记录通知调用；可配置失败以验证「旁路不影响审批」。
type fakeNotifier struct {
	calls []string
	fail  bool
	// 催办（NotifyMember）的独立记录与失败控制。
	// Remind 会并发给多个审批人发消息，记录必须加锁（-race 抓到过这里的竞争）。
	mu          sync.Mutex
	memberCalls []string
	memberFail  error
	// bound 是已绑定 IM 的成员集合；nil 表示「全部已绑定」
	bound    []string
	boundErr error
}

func (f *fakeNotifier) NotifyMember(_ context.Context, _, memberID, title, _, _ string) error {
	if f.memberFail != nil {
		return f.memberFail
	}
	f.mu.Lock()
	f.memberCalls = append(f.memberCalls, memberID+"|"+title)
	f.mu.Unlock()
	return nil
}

// memberCallsSnapshot 是并发安全的快照：断言侧永远读拷贝，不读正在被写入的切片。
func (f *fakeNotifier) memberCallsSnapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.memberCalls...)
}

func (f *fakeNotifier) BoundMembers(_ context.Context, _ string, ids []string) ([]string, error) {
	if f.boundErr != nil {
		return nil, f.boundErr
	}
	if f.bound == nil {
		return ids, nil
	}
	out := make([]string, 0, len(ids))
	has := map[string]bool{}
	for _, id := range f.bound {
		has[id] = true
	}
	for _, id := range ids {
		if has[id] {
			out = append(out, id)
		}
	}
	return out, nil
}

func (f *fakeNotifier) Notify(_ context.Context, _, channelID, _, memberID, title, _, _ string) error {
	if f.fail {
		return errors.New("im 不可用")
	}
	f.calls = append(f.calls, channelID+"|"+memberID+"|"+title)
	return nil
}

func TestNotifyApprovalUsesMemberAndRespectsSwitches(t *testing.T) {
	svc, p := newKnowledgeSvc(t, nil)
	f := &fakeNotifier{}
	svc.SetNotifier(f)
	// 出口 1：创建+结果都开；出口 2：关闭「结果」通知
	for _, cfg := range []domain.IMNotifyConfig{
		{ID: "c1", TenantID: p.TenantID, ChannelID: "ch1", ChatID: "grp", OnApprovalCreated: true, OnApprovalDecided: true, Enabled: true},
		{ID: "c2", TenantID: p.TenantID, ChannelID: "ch2", ChatID: "grp", OnApprovalCreated: true, OnApprovalDecided: false, Enabled: true},
	} {
		c := cfg
		if err := svc.Store.UpsertNotifyConfig(context.Background(), &c); err != nil {
			t.Fatal(err)
		}
	}
	ap := &domain.Approval{ID: "a1", TenantID: p.TenantID, Kind: "access_share",
		ApplicantID: "m-applicant", ApplicantName: "测试成员", AssigneeID: "m-approver",
		Status: "pending"}

	// created：只推给审批人
	if !svc.notifyApproval(context.Background(), p, ap, "created") {
		t.Fatal("created 应该至少发一条")
	}
	if len(f.calls) != 2 {
		t.Fatalf("created 调用数 = %d，期望 2（两个出口）", len(f.calls))
	}
	for _, c := range f.calls {
		if c[0:3] != "ch1" && c[0:3] != "ch2" {
			t.Fatalf("渠道不对: %s", c)
		}
		if !hasSub(c, "m-approver") {
			t.Fatalf("created 应发给审批人: %s", c)
		}
	}

	// decided：只有出口 1 开启 → 只 1 条，且发给申请人
	f.calls = nil
	ap.Status = "approved"
	ap.ReviewComment = "同意"
	if !svc.notifyApproval(context.Background(), p, ap, "decided") {
		t.Fatal("decided 应该发一条")
	}
	if len(f.calls) != 1 || !hasSub(f.calls[0], "m-applicant") {
		t.Fatalf("decided 应只发申请人一条: %#v", f.calls)
	}
	if !hasSub(f.calls[0], "已通过") {
		t.Fatalf("结果文案缺状态: %s", f.calls[0])
	}

	// 通知失败：返回 false，不 panic，不影响调用方
	ff := &fakeNotifier{fail: true}
	svc.SetNotifier(ff)
	if svc.notifyApproval(context.Background(), p, ap, "decided") {
		t.Fatal("失败时不应报成功")
	}
}

func hasSub(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
