package app

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"staffbot/contracts/dsl"
	"staffbot/services/runtime/ports"
)

// recordingDir 记录控制面请求的版本选择器，用于验证草稿试跑只走 "draft" 哨兵。
//
// 执行是异步的（SubmitTurn 起协程），断言侧与写入侧必须同步：
// 早前只在"用两个实例"上做了隔离，但同一个实例内部的 append 仍与读取竞争（-race 抓到）。
type recordingDir struct {
	mu  sync.Mutex
	got []string
}

// selectors 返回一份拷贝：调用方拿到后不会再被后台协程改写。
func (d *recordingDir) selectors() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string{}, d.got...)
}

func (d *recordingDir) GetVersion(_ context.Context, employeeID, versionID string) (*ports.Snapshot, error) {
	d.mu.Lock()
	d.got = append(d.got, versionID)
	d.mu.Unlock()
	spec := &dsl.AgentSpec{
		Identity: dsl.AgentIdentity{Name: "bot", DisplayName: "Bot", SoulMD: "你是测试 Agent。"},
		Model:    dsl.AgentModelConfig{Route: "route:default-chat"},
	}
	raw, _ := json.Marshal(spec)
	return &ports.Snapshot{EmployeeID: employeeID, VersionID: "v1", Version: 1, DSLHash: spec.Hash(), DSL: raw}, nil
}

// 生产 IM 渠道必须取已上线版本（""），只有控制台草稿试跑才取 "draft"。
// 两次提交用独立实例：首个 run 是异步执行的，共享 dir 会让断言被并发写入干扰。
func TestSubmitTurnDraftSelector(t *testing.T) {
	imDir := &recordingDir{}
	imSvc := New(newFakeStore(), imDir, fakeLLM{}, nil, nil)
	out, err := imSvc.SubmitTurn(context.Background(), SubmitInput{
		TenantID: "t1", EmployeeID: "e1", IdempotencyKey: "k-im", Text: "hi", Source: "im",
	})
	if err != nil || out.Disposition != "ACCEPTED" {
		t.Fatalf("submit im: %+v err=%v", out, err)
	}
	if got := imDir.selectors(); len(got) == 0 || got[0] != "" {
		t.Fatalf("IM 渠道必须查已上线版本，实际 selector=%q", got)
	}

	draftStore := newFakeStore()
	draftDir := &recordingDir{}
	draftSvc := New(draftStore, draftDir, fakeLLM{}, nil, nil)
	out2, err := draftSvc.SubmitTurn(context.Background(), SubmitInput{
		TenantID: "t1", EmployeeID: "e1", IdempotencyKey: "k-draft", Text: "hi", Source: "console_draft",
		Internal: true, // 只有 control-plane 持服务间密钥，才允许跑未发布草稿
	})
	if err != nil || out2.Disposition != "ACCEPTED" {
		t.Fatalf("submit draft: %+v err=%v", out2, err)
	}
	// 受理与执行（loadAgentSpec + loadDSL）都必须走 draft 哨兵。
	waitTerminal(t, draftStore, out2.RunID)
	for _, sel := range draftDir.selectors() {
		if sel != "draft" {
			t.Fatalf("草稿 run 只能用 draft 快照，实际 selector=%q", draftDir.selectors())
		}
	}
}

// 草稿 run 执行时（startRun → loadDSL）必须继续走 draft 哨兵，否则拿 employee.id 当版本号会 404。
func TestStartRunReloadsDraftSelector(t *testing.T) {
	store := newFakeStore()
	dir := &recordingDir{}
	svc := New(store, dir, fakeLLM{}, nil, nil)

	out, err := svc.SubmitTurn(context.Background(), SubmitInput{
		TenantID: "t1", EmployeeID: "e1", IdempotencyKey: "k-draft-2", Text: "hi", Source: "console_draft",
		Internal: true,
	})
	if err != nil || out.Disposition != "ACCEPTED" {
		t.Fatalf("submit draft: %+v err=%v", out, err)
	}
	run := waitTerminal(t, store, out.RunID)
	if run.Status != "succeeded" {
		t.Fatalf("草稿 run 应执行成功，实际 status=%s detail=%s", run.Status, run.ErrorDetail)
	}
	for _, sel := range dir.selectors() {
		if sel != "draft" {
			t.Fatalf("草稿 run 全程只能查 draft 快照，实际 selector=%q", dir.selectors())
		}
	}
}

// P1-02 安全回归：任何能连 9083 的进程把 Source 写成 console_draft，都不得跑未发布 DSL。
// 没有内部凭证时必须在受理阶段就拒绝，且不查任何版本快照（避免泄露草稿存在性）。
func TestConsoleDraftRequiresInternalCredential(t *testing.T) {
	store := newFakeStore()
	dir := &recordingDir{}
	svc := New(store, dir, fakeLLM{}, nil, nil)

	out, err := svc.SubmitTurn(context.Background(), SubmitInput{
		TenantID: "t1", EmployeeID: "e1", IdempotencyKey: "k-forged", Text: "hi", Source: "console_draft",
	})
	if err != nil {
		t.Fatalf("应返回 REJECTED_POLICY 而不是错误: %v", err)
	}
	if out.Disposition != "REJECTED_POLICY" || out.RunID != "" {
		t.Fatalf("伪造 console_draft 必须被拒绝，实际 %+v", out)
	}
	if got := dir.selectors(); len(got) != 0 {
		t.Fatalf("拒绝时不应查询版本快照，实际 selector=%v", got)
	}
	if len(store.runs) != 0 {
		t.Fatalf("拒绝时不应落 run，实际 %d 条", len(store.runs))
	}
}
