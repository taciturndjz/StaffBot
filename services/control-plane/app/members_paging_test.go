package app

import (
	"context"
	"testing"

	"staffbot/services/control-plane/domain"
)

// 成员列表按 id 游标分页：limit 内返回、游标接得上、最后一页游标为空。
// 这条挡的是「拉全量再在 Go 里切」和「游标永远非空导致前端无限加载」两件事。
func TestListMembersPagination(t *testing.T) {
	st := newMemStore()
	st.addMember("m-a", "a@x.dev", "Pass1234!", domain.RoleMember)
	st.addMember("m-b", "b@x.dev", "Pass1234!", domain.RoleMember)
	st.addMember("m-c", "c@x.dev", "Pass1234!", domain.RoleMember)
	st.addMember("m-d", "d@x.dev", "Pass1234!", domain.RoleMember)
	svc := newAuthSvc(st)
	ea := domain.Principal{TenantID: "t1", MemberID: "m-ea", Roles: []string{domain.RoleEnterpriseAdmin}}
	st.addMember("m-ea", "ea@x.dev", "Pass1234!", domain.RoleEnterpriseAdmin)

	page1, next1, err := svc.ListMembers(context.Background(), ea, "", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(page1) != 2 || next1 == "" {
		t.Fatalf("首页应 2 条且带游标: len=%d next=%q", len(page1), next1)
	}
	page2, next2, err := svc.ListMembers(context.Background(), ea, next1, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(page2) != 2 {
		t.Fatalf("第二页应 2 条（共 5 人），实得 %d", len(page2))
	}
	// 去重：两页不能有交集（游标语义写错时最容易重复）。
	seen := map[string]bool{}
	for _, m := range append(page1, page2...) {
		if seen[m.ID] {
			t.Fatalf("分页重复返回成员 %s", m.ID)
		}
		seen[m.ID] = true
	}
	// 取到不足一页时游标必须清空（否则前端「加载更多」永不消失）。
	page3, next3, err := svc.ListMembers(context.Background(), ea, next2, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(page3) == 0 || next3 != "" {
		t.Fatalf("最后一页应返回剩余成员且游标为空: len=%d next=%q", len(page3), next3)
	}
}
