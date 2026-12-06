package app

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"staffbot/services/control-plane/domain"
)

// fakeTriggerAdmin 假 trigger-svc：日志路径回固定 JSON。
type fakeTriggerAdmin struct {
	logs []TriggerLogView
}

func (f *fakeTriggerAdmin) Call(_ context.Context, _, path, _, _ string, _ any) ([]byte, int, error) {
	if strings.Contains(path, "/logs") {
		raw, _ := json.Marshal(f.logs)
		return raw, 200, nil
	}
	return []byte(`{}`), 200, nil
}

// triggerFixture 造两份资源：成员自己的 Agent、他人 only_me Agent。
func triggerFixture() (*Service, *fakeTriggerAdmin, domain.Principal, domain.Principal) {
	ms := newMemStore()
	ms.addMember("u_member", "member@example.com", "pw", domain.RoleMember)
	ms.addMember("u_ea", "ea@example.com", "pw", domain.RoleEnterpriseAdmin)
	ms.employees["emp_mine"] = &domain.Employee{ID: "emp_mine", TenantID: "t1", Name: "mine",
		OwnerID: "u_member", VisibilityScope: "only_me"}
	ms.employees["emp_private"] = &domain.Employee{ID: "emp_private", TenantID: "t1", Name: "private",
		OwnerID: "u_other", VisibilityScope: "only_me"}
	admin := &fakeTriggerAdmin{logs: []TriggerLogView{
		{ID: "log_mine", EmployeeID: "emp_mine", Status: "triggered"},
		{ID: "log_private", EmployeeID: "emp_private", Status: "triggered"},
	}}
	svc := newAuthSvc(ms)
	svc.TriggerRaw = admin
	member := domain.Principal{TenantID: "t1", MemberID: "u_member", Roles: []string{domain.RoleMember}}
	ea := domain.Principal{TenantID: "t1", MemberID: "u_ea", Roles: []string{domain.RoleEnterpriseAdmin}}
	return svc, admin, member, ea
}

// TestTriggerLogsFiltersOthersOnlyMeAgent 钉住「历史列表不泄露他人私有 Agent 的触发记录」。
func TestTriggerLogsFiltersOthersOnlyMeAgent(t *testing.T) {
	svc, _, member, ea := triggerFixture()
	ctx := context.Background()

	got, err := svc.TriggerLogs(ctx, member, "", 50)
	if err != nil {
		t.Fatalf("成员列触发历史失败: %v", err)
	}
	if len(got) != 1 || got[0].ID != "log_mine" {
		t.Fatalf("成员应只见自己可见的 1 条日志，实得 %+v", got)
	}

	all, err := svc.TriggerLogs(ctx, ea, "", 50)
	if err != nil {
		t.Fatalf("企业管理员列触发历史失败: %v", err)
	}
	if len(all) != 2 {
		t.Fatalf("企业管理员应见全部 2 条日志，实得 %+v", all)
	}
}
