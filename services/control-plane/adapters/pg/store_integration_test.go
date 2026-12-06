//go:build integration

package pg

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"staffbot/kit/idgen"
	"staffbot/services/control-plane/domain"
)

// 真 PG 集成测试（先 make infra）。约束/事务语义在进程内 fake 里验不了，
// 必须到真库确认（否则并发场景会静默写出坏数据）。
func dsn() string {
	if v := os.Getenv("SB_CP_DSN"); v != "" {
		return v
	}
	return "postgres://cp:cp@127.0.0.1:15432/staffbot?sslmode=disable"
}

func TestDeleteTeamIsAtomic(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, dsn())
	if err != nil {
		t.Fatal(err)
	}
	// t.Cleanup 而非 defer：defer 会先于 t.Cleanup 执行，pool 已关则清库语句静默失败（曾泄漏成员行）。
	t.Cleanup(pool.Close)
	if err := pool.Ping(ctx); err != nil {
		t.Skipf("PG 不可用（先 make infra）: %v", err)
	}
	s := New(pool)
	tenant := "01930000-0000-7000-8000-000000000001"
	name := "删除测试团队"
	teamID := idgen.New()
	cleanup := func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM cp.member WHERE tenant_id=$1 AND team_name=$2`, tenant, name)
		_, _ = pool.Exec(context.Background(), `DELETE FROM cp.team WHERE tenant_id=$1 AND name=$2`, tenant, name)
	}
	cleanup()
	defer cleanup()
	if _, err := pool.Exec(ctx, `INSERT INTO cp.team (id,tenant_id,name) VALUES ($1::uuid,$2,$3)`,
		teamID, tenant, name); err != nil {
		t.Fatalf("插入团队: %v", err)
	}
	// 自造成员，不依赖 seed（否则这条断言在空库上「0 行被更新」而假绿/假红）。
	mem := idgen.New()
	if _, err := pool.Exec(ctx, `INSERT INTO cp.member (id,tenant_id,display_name,team_name)
VALUES ($1::uuid,$2,'删除测试成员',$3)`, mem, tenant, name); err != nil {
		t.Fatalf("造成员引用: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM cp.member WHERE id=$1::uuid`, mem)
	})
	if err := s.DeleteTeam(ctx, tenant, teamID); err != domain.ErrConflict {
		t.Fatalf("有成员必须 ErrConflict（否则成员归属悬空），得到 %v", err)
	}
	// 清掉引用后应可正常删除。
	if _, err := pool.Exec(ctx, `UPDATE cp.member SET team_name='' WHERE id=$1::uuid`, mem); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteTeam(ctx, tenant, teamID); err != nil {
		t.Fatalf("无人引用时应可删除: %v", err)
	}
}
