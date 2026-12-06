//go:build integration

package pg

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"staffbot/kit/idgen"
	"staffbot/services/runtime/domain"
)

// 真 PG 集成测试：验证幂等唯一键与条件更新语义（CP-2 / REG-ALL#3）。
func dsn() string {
	if v := os.Getenv("SB_RT_DSN"); v != "" {
		return v
	}
	return "postgres://rt:rt@127.0.0.1:15432/staffbot?sslmode=disable"
}

func TestCreateRunIdempotentAndConditionalUpdate(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, dsn())
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		t.Skipf("PG 不可用（先 make infra）: %v", err)
	}
	s := New(pool, "sb-run-events")
	key := "it-" + idgen.New()
	run := &domain.Run{ID: idgen.New(), TenantID: "01930000-0000-7000-8000-000000000001",
		EmployeeID: idgen.New(), EmployeeVersionID: idgen.New(), DSLHash: "sha256:x",
		Source: "console", Status: domain.Queued, IdempotencyKey: key,
		Inputs: []byte(`{"text":"hi"}`), Principal: []byte(`{}`), Budget: []byte(`{}`)}
	defer func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM rt.run_event WHERE run_id=$1`, run.ID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM rt.outbox WHERE sharding_key=$1`, run.ID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM rt.run WHERE id=$1`, run.ID)
	}()

	_, created, err := s.CreateRun(ctx, run)
	if err != nil || !created {
		t.Fatalf("first create: created=%v err=%v", created, err)
	}
	existing, created2, err := s.CreateRun(ctx, run)
	if err != nil || created2 || existing == nil || existing.ID != run.ID {
		t.Fatalf("idempotency broken: created=%v existing=%v err=%v", created2, existing, err)
	}
	// 版本不匹配 → 条件更新失败。
	if _, ok, err := s.UpdateStatus(ctx, run.ID, []domain.Status{domain.Queued}, domain.Running, 99); err != nil || ok {
		t.Fatalf("wrong version must fail: ok=%v err=%v", ok, err)
	}
	ver, ok, err := s.UpdateStatus(ctx, run.ID, []domain.Status{domain.Queued}, domain.Running, 0)
	if err != nil || !ok || ver != 1 {
		t.Fatalf("queued->running: ver=%d ok=%v err=%v", ver, ok, err)
	}
	// 并发双击恢复：只有一次 paused->running 成功。
	if _, ok, err := s.UpdateStatus(ctx, run.ID, []domain.Status{domain.Running}, domain.Paused, ver); err != nil || !ok {
		t.Fatalf("running->paused: ok=%v err=%v", ok, err)
	}
	first, ok1, _ := s.UpdateStatus(ctx, run.ID, []domain.Status{domain.Paused}, domain.Running, 2)
	_, ok2, _ := s.UpdateStatus(ctx, run.ID, []domain.Status{domain.Paused}, domain.Running, 2)
	if !ok1 || ok2 {
		t.Fatalf("concurrent resume must be single-winner: first=%v(%d) second=%v", ok1, first, ok2)
	}
}

// 事务性发件箱：事件与 outbox 同事务落库，Relay 标记后不再取出。
func TestAppendEventsWritesOutbox(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, dsn())
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		t.Skipf("PG 不可用（先 make infra）: %v", err)
	}
	s := New(pool, "sb-run-events")
	runID := idgen.New()
	if _, err := pool.Exec(ctx, `INSERT INTO rt.run (id,tenant_id,employee_id,employee_version_id,dsl_hash,source,status,idempotency_key,inputs,principal,budget)
		VALUES ($1,$2,$3,$4,'sha256:x','console','running',$5,'{}','{}','{}')`,
		runID, "01930000-0000-7000-8000-000000000001", idgen.New(), idgen.New(), "it-"+runID); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM rt.run_event WHERE run_id=$1`, runID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM rt.outbox WHERE sharding_key=$1`, runID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM rt.run WHERE id=$1`, runID)
	}()

	evs := []domain.Event{
		{RunID: runID, TenantID: "01930000-0000-7000-8000-000000000001", Seq: 1, EventID: idgen.New(),
			Type: "run.succeeded", Data: []byte(`{"outputs":{"answer":"ok"}}`), OccurredAtMS: time.Now().UnixMilli()},
	}
	if _, err := s.AppendEvents(ctx, evs); err != nil {
		t.Fatal(err)
	}
	rows, err := s.UnpublishedOutbox(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Tag != "run.succeeded" || rows[0].ShardingKey != runID {
		t.Fatalf("outbox 未同事务写入: %+v", rows)
	}
	var envelope map[string]any
	if err := json.Unmarshal(rows[0].Payload, &envelope); err != nil {
		t.Fatalf("payload 不是合法信封: %v", err)
	}
	if envelope["run_id"] != runID || envelope["tenant_id"] == "" || envelope["version"] != float64(1) {
		t.Fatalf("信封字段缺失: %+v", envelope)
	}
	if err := s.MarkOutboxPublished(ctx, rows[0].ID); err != nil {
		t.Fatal(err)
	}
	rows, _ = s.UnpublishedOutbox(ctx, 10)
	if len(rows) != 0 {
		t.Fatalf("标记后不应再取出: %+v", rows)
	}
}

// G1：记忆向量化混合召回 —— 真 PG 上验证三件事（含 SQL 的 COALESCE 老行回退）。
func TestUserMemoryVectorHybridRecallAndIsolation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, dsn())
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		t.Skipf("PG 不可用（先 make infra）: %v", err)
	}
	s := New(pool, "sb-run-events")
	tenant := "01930000-0000-7000-8000-000000000001"
	agentID, userA, userB := idgen.New(), idgen.New(), idgen.New()
	cleanup := func() {
		_, _ = pool.Exec(context.Background(),
			`DELETE FROM rt.user_memory WHERE agent_id=$1::uuid`, agentID)
	}
	cleanup()
	defer cleanup()

	add := func(user, content string) {
		t.Helper()
		if err := s.AddUserMemory(ctx, &domain.UserMemory{
			ID: idgen.New(), TenantID: tenant, AgentID: agentID, UserID: user,
			Category: "fact", Content: content,
		}); err != nil {
			t.Fatalf("add memory: %v", err)
		}
	}
	// A 的三条记忆：与「值班表」相关 / 无关。
	add(userA, "值班表每週一更新，负责人是张伟")
	add(userA, "食堂周五供应面条")
	// B 的记忆：内容与查询高度相关，但**不是 A 的** —— 跨用户零泄露的靶子。
	add(userB, "值班表每週一更新，负责人是李娜")

	// 1) 语义/词面相近的排在前面。
	got, err := s.ListUserMemories(ctx, tenant, agentID, userA, "值班表多久更新", 3)
	if err != nil {
		t.Fatalf("recall: %v", err)
	}
	if len(got) == 0 {
		t.Fatal("应召回至少一条")
	}
	if !strings.Contains(got[0].Content, "值班表") {
		t.Fatalf("相关记忆必须排第一，实际 %q", got[0].Content)
	}
	// 2) 跨用户零泄露：A 的召回里绝不能出现 B 的记忆（负责人是李娜）。
	for _, m := range got {
		if strings.Contains(m.Content, "李娜") {
			t.Fatalf("跨用户泄露: %q", m.Content)
		}
		if m.UserID != userA {
			t.Fatalf("召回行属于别人: user=%s", m.UserID)
		}
	}
	// 3) 历史老行（embedding IS NULL）仍能词面命中：平滑升级零断层。
	if _, err := pool.Exec(ctx, `
INSERT INTO rt.user_memory (id,tenant_id,agent_id,user_id,category,content)
VALUES ($1,$2::uuid,$3::uuid,$4::uuid,'fact','值班表的备用联系人是我')`,
		idgen.New(), tenant, agentID, userA); err != nil {
		t.Fatal(err)
	}
	got, err = s.ListUserMemories(ctx, tenant, agentID, userA, "值班表备用联系人", 5)
	if err != nil {
		t.Fatal(err)
	}
	foundLegacy := false
	for _, m := range got {
		if strings.Contains(m.Content, "备用联系人") {
			foundLegacy = true
		}
	}
	if !foundLegacy {
		t.Fatalf("embedding=NULL 的老行必须仍能词面命中: %+v", got)
	}
	// 4) 完全无关的查询不该召回任何记忆（否则无关内容会污染系统提示）。
	none, err := s.ListUserMemories(ctx, tenant, agentID, userA, "量子色动力学的渐近自由", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(none) != 0 {
		t.Fatalf("无关查询应零召回，实际 %d 条: %+v", len(none), none)
	}

	// 5) 空 query = 纯按时间倒序（不做召回排序），取到最新那条。
	latest, err := s.ListUserMemories(ctx, tenant, agentID, userA, "", 1)
	if err != nil || len(latest) != 1 {
		t.Fatalf("空 query 应返回 1 条: n=%d err=%v", len(latest), err)
	}
}
