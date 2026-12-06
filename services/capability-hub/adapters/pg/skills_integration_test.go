//go:build integration

// 真 PG 的 Skill 存储用例：空名单必须返回全部（NULL slice 是真坑），跨租户必须查不到。
package pg_test

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"staffbot/services/capability-hub/adapters/pg"
	"staffbot/services/capability-hub/domain"
	"staffbot/services/capability-hub/ports"
)

func newStore(t *testing.T) *pg.Store {
	t.Helper()
	dsn := os.Getenv("SB_POSTGRES_DSN")
	if dsn == "" {
		dsn = "postgres://cap:cap@127.0.0.1:15432/staffbot?sslmode=disable"
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Skipf("没有可用 PG：%v", err)
	}
	if err := pool.Ping(context.Background()); err != nil {
		t.Skipf("PG 不可达：%v", err)
	}
	t.Cleanup(pool.Close)
	return pg.New(pool)
}

// nil names 会被 pgx 传成 SQL NULL，cardinality(NULL)=NULL 让 WHERE 整条变 NULL：
// 症状是「列出全部」变成「一行都没有」（真实踩过，前端显示空技能列表）。
func TestListSkillsEmptyNamesReturnsAll(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	tenant := "01930000-0000-7000-8000-0000000000f1"
	for _, name := range []string{"t-alpha", "t-beta"} {
		if err := st.UpsertSkill(ctx, &ports.Skill{
			TenantID: tenant, Name: name, Description: "d", Body: "b", Version: "v1",
		}); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	t.Cleanup(func() {
		_, _ = st.DeleteSkill(context.Background(), tenant, "t-alpha")
		_, _ = st.DeleteSkill(context.Background(), tenant, "t-beta")
	})

	all, err := st.ListSkills(ctx, tenant, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 {
		t.Fatalf("空名单应返回全部 2 条，实际 %d", len(all))
	}
	// 列表不带正文（渐进加载的前提）。
	if all[0].Body != "" {
		t.Fatalf("列表不应带正文: %+v", all[0])
	}
	one, err := st.ListSkills(ctx, tenant, []string{"t-alpha"})
	if err != nil || len(one) != 1 || one[0].Name != "t-alpha" {
		t.Fatalf("白名单过滤错误: %+v err=%v", one, err)
	}
	// 跨租户：查不到（不泄露存在性）。
	if _, err := st.GetSkill(ctx, "01930000-0000-7000-8000-0000000000f2", "t-alpha"); err == nil {
		t.Fatal("跨租户必须查不到")
	} else if !isNotFound(err) {
		t.Fatalf("应是 ErrNotFound，得到 %v", err)
	}
	got, err := st.GetSkill(ctx, tenant, "t-alpha")
	if err != nil || got.Body != "b" {
		t.Fatalf("GetSkill 应返回正文: %+v err=%v", got, err)
	}
}

func isNotFound(err error) bool {
	return err != nil && (err == domain.ErrNotFound || err.Error() == domain.ErrNotFound.Error())
}
