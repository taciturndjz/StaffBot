package app

import (
	"context"
	"testing"

	"staffbot/services/control-plane/domain"
)

// 公开注册页的团队下拉没有调用方身份：库里一旦有第二个租户，必须返回空而不是拿进程租户硬顶。
//
// 变异自证：去掉 CountTenants 守卫，本用例红（会把 t1 的团队名发给任何注册者）。
func TestAnonymousTeamsBlockedOnMultiTenant(t *testing.T) {
	st := newMemStore()
	st.teams["t1"] = &domain.Team{ID: "t1", TenantID: "t1", Name: "研发一组", MemberCount: 2}
	svc := New(st, nil, nil, "t1", nil)

	got, err := svc.AnonymousTeams(context.Background())
	if err != nil || len(got) != 1 || got[0].Name != "研发一组" {
		t.Fatalf("单租户应正常返回团队下拉: %+v err=%v", got, err)
	}

	multi := &multiTenantStore{memStore: st}
	svc2 := New(multi, nil, nil, "t1", nil)
	got2, err := svc2.AnonymousTeams(context.Background())
	if err != nil {
		t.Fatalf("多租户也不该报错（只是空列表）: %v", err)
	}
	if len(got2) != 0 {
		t.Fatalf("多租户下公开团队下拉必须为空，实际 %+v", got2)
	}
}

// multiTenantStore 把租户数伪装成 2。
type multiTenantStore struct{ *memStore }

func (m *multiTenantStore) CountTenants(context.Context) (int, error) { return 2, nil }
