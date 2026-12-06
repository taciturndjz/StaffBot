package app

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"staffbot/contracts/dsl"
	"staffbot/kit/otelkit"
	kitredis "staffbot/kit/redis"
	"staffbot/services/runtime/domain"
)

// 回归 #6 的完整断言：pause 前后 trace_id 相同、resume 带 linked_span_ctx、
// checkpoint 与 trace 视图都不含明文 Secret/OBO JWT。
//
// 这是 AGENTS §7 六个必须存在的回归测试之一，缺一条不允许发布。
func TestTraceContinuityAcrossPauseResumeAndRedaction(t *testing.T) {
	st := newFakeStore()
	const wantTrace = "4bf92f3577b34da6a3ce929d0e0e4736"
	oboJWT := "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJtMSJ9.c2lnbmF0dXJl"
	llm := &scriptLLM{results: []dsl.LLMResult{
		// 第一次：模型要求人工确认（触发挂起）。
		{ToolCalls: []dsl.ToolCall{{ID: "a1", Name: dsl.AskUserTool,
			Arguments: `{"questions":[{"question":"确认继续？","options":["是","否"]}]}`}}},
		// 恢复后：回答里**故意**带上 OBO JWT 与 bearer，验证出口脱敏。
		{Text: "已继续处理，凭据 " + oboJWT + " 与 Bearer abc123def456ghi789 都不该落库。"},
	}}
	svc := New(st, agentSpecDir(t, nil), llm, nil, nil)
	svc.Now = func() time.Time { return time.UnixMilli(1763500000000) }

	// 用户消息里**故意**粘一个 OBO JWT：首条 user 消息会进 checkpoint，
	// 这是「凭据落库」最真实的入口（用户真的会粘贴 token 来问问题）。
	out, _ := svc.SubmitTurn(context.Background(), SubmitInput{
		TenantID: "t1", EmployeeID: "e1", IdempotencyKey: "k-trace",
		Text: "开始，我的令牌是 " + oboJWT, Source: "console",
		Principal: []byte(`{"memberId":"m1"}`),
		// 入站 traceparent：runtime 必须原样继承 trace_id（而不是自己新建一条）。
		TraceParent: "00-" + wantTrace + "-00f067aa0ba902b7-01",
	})
	run := waitStatus(t, st, out.RunID, domain.Paused)
	if run.TraceID != wantTrace {
		t.Fatalf("run.trace_id 必须继承入站 traceparent: %q", run.TraceID)
	}
	// 事件信封的 trace_id 必须与 run 一致（回归 #6 的「Go→Redis」段）。
	for _, e := range mustEvents(t, st, out.RunID) {
		if e.TraceID != wantTrace {
			t.Fatalf("事件 %s 的 trace_id 与 run 不一致: %q", e.Type, e.TraceID)
		}
	}
	// 挂起快照必须记下「此刻的 span」。
	cp, _ := st.LatestCheckpoint(context.Background(), out.RunID)
	if cp == nil {
		t.Fatal("挂起必须落 checkpoint")
	}
	// 快照里不得有明文凭据（用户消息里的 JWT 必须已被替换）。
	if otelkit.ContainsSecret(string(cp.State)) {
		t.Fatalf("挂起 checkpoint 含明文凭据: %s", cp.State)
	}
	if !strings.Contains(string(cp.State), otelkit.Redacted) {
		t.Fatalf("凭据应被替换成占位符（而不是整条消息被丢掉）: %s", cp.State)
	}
	var snap dsl.HarnessState
	if err := json.Unmarshal(cp.State, &snap); err != nil {
		t.Fatalf("checkpoint 不是合法状态快照: %v", err)
	}
	if !strings.Contains(snap.LastSpanCtx, wantTrace) {
		t.Fatalf("checkpoint 必须含暂停时刻的 span（含同一 trace_id）: %q", snap.LastSpanCtx)
	}

	// 恢复：linked_span_ctx 落库，且 run.resumed 事件带上它。
	var pending *domain.PendingApproval
	for _, p := range st.pending {
		if p.RunID == out.RunID {
			pending = p
		}
	}
	if pending == nil {
		t.Fatal("挂起待办未落库")
	}
	if res, _ := svc.Resume(context.Background(), ResumeInput{
		TenantID: "t1", RunID: run.ID, TaskID: pending.TaskID, Decision: "approve", DecidedBy: "m1",
	}); res.Result != "RESUMED" {
		t.Fatalf("恢复应成功: %+v", res)
	}
	done := waitStatus(t, st, run.ID, domain.Succeeded)
	if done.LinkedSpanCtx == "" {
		t.Fatal("恢复段必须记录 linked_span_ctx（否则 trace 面板看不出两段执行的关联）")
	}
	if len(done.LinkedSpanCtx) < 32 || !strings.Contains(done.LinkedSpanCtx, wantTrace) {
		t.Fatalf("linked_span_ctx 必须指向同一 trace: %q", done.LinkedSpanCtx)
	}
	sawResumed := false
	for _, e := range mustEvents(t, st, run.ID) {
		if e.Type != "run.resumed" {
			continue
		}
		sawResumed = true
		var d struct {
			Linked string `json:"linked_span_ctx"`
		}
		_ = json.Unmarshal(e.Data, &d)
		if d.Linked == "" {
			t.Fatalf("run.resumed 必须带 linked_span_ctx: %s", e.Data)
		}
		if e.TraceID != wantTrace {
			t.Fatalf("恢复段事件的 trace_id 不得改变: %q", e.TraceID)
		}
	}
	if !sawResumed {
		t.Fatal("恢复必须发 run.resumed")
	}

	// 出口脱敏：checkpoint 与 trace 视图都不得含明文凭据。
	if raw := string(cp.State); otelkit.ContainsSecret(raw) {
		t.Fatalf("checkpoint 含明文凭据: %s", raw)
	}
	for _, c := range st.cps[run.ID] {
		if otelkit.ContainsSecret(string(c.State)) {
			t.Fatalf("恢复后的 checkpoint 含明文凭据: %s", c.State)
		}
	}
	trace, err := svc.GetRunTrace(context.Background(), "t1", run.ID)
	if err != nil {
		t.Fatalf("取轨迹失败: %v", err)
	}
	if trace.TraceID != wantTrace {
		t.Fatalf("轨迹 trace_id 必须与 run 一致: %q", trace.TraceID)
	}
	if trace.LinkedSpanCtx == "" {
		t.Fatal("轨迹必须回显 linked_span_ctx")
	}
	raw, _ := json.Marshal(trace)
	if strings.Contains(string(raw), oboJWT) || strings.Contains(string(raw), "abc123def456ghi789") {
		t.Fatalf("trace 视图泄露了凭据: %s", raw)
	}
}

// 跨租户查轨迹必须按不存在处理（不泄露存在性）。
func TestGetRunTraceCrossTenantNotFound(t *testing.T) {
	st := newFakeStore()
	svc := New(st, agentSpecDir(t, nil), &scriptLLM{}, nil, nil)
	st.runs["r1"] = &domain.Run{ID: "r1", TenantID: "t1", Status: domain.Succeeded, TraceID: "abc"}
	if _, err := svc.GetRunTrace(context.Background(), "t2", "r1"); err != domain.ErrNotFound {
		t.Fatalf("跨租户必须 ErrNotFound，得到 %v", err)
	}
	if _, err := svc.GetRunTrace(context.Background(), "t1", "r-missing"); err != domain.ErrNotFound {
		t.Fatalf("不存在的 run 必须 ErrNotFound，得到 %v", err)
	}
}

// 轨迹聚合是纯函数：步骤耗时/标签/脱敏细节都要可断言。
func TestBuildRunTraceAggregatesSteps(t *testing.T) {
	now := time.UnixMilli(1_700_000_010_000)
	started := "2026-11-24T00:00:00Z"
	finished := "2026-11-24T00:00:10Z"
	run := &domain.Run{ID: "r1", TenantID: "t1", Status: domain.Succeeded, TraceID: "tid",
		LinkedSpanCtx: "00-tid-span-01", StartedAt: &started, FinishedAt: &finished,
		Usage: []byte(`{"tokens":1234}`)}
	mk := func(seq int64, typ, data string, ms int64) domain.Event {
		return domain.Event{Seq: seq, Type: typ, Data: []byte(data), OccurredAtMS: ms}
	}
	events := []domain.Event{
		mk(1, "run.started", `{"source":"console"}`, 1_700_000_000_000),
		mk(2, "run.tool.result", `{"tool":"fs.read","args_hash":"h1","decision":"allow","chars":10}`, 1_700_000_002_000),
		// 工具结果里带凭据：detail 必须已脱敏。
		mk(3, "run.tool.degraded", `{"tool":"mcp:x","obo_jwt":"eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJtMSJ9.c2ln","node_id":"agent"}`, 1_700_000_003_000),
		mk(4, "run.agent.steered", `{"count":1,"chars":12}`, 1_700_000_004_000),
		mk(5, "run.succeeded", `{"outputs":{"answer":"ok"}}`, 1_700_000_010_000),
	}
	tr := buildRunTrace(run, events, func() time.Time { return now })
	if tr.TotalTokens != 1234 {
		t.Fatalf("token 总数应从 run.usage 取: %d", tr.TotalTokens)
	}
	if tr.TotalDurationMS != 10_000 {
		t.Fatalf("总耗时应按 started/finished 算: %d", tr.TotalDurationMS)
	}
	if len(tr.Steps) != 5 {
		t.Fatalf("步骤数不对: %d", len(tr.Steps))
	}
	if tr.Steps[1].Tool != "fs.read" || tr.Steps[1].ArgsHash != "h1" || tr.Steps[1].Decision != "allow" {
		t.Fatalf("工具步骤字段丢了: %+v", tr.Steps[1])
	}
	if tr.Steps[1].DurationMS != 1000 {
		t.Fatalf("步骤耗时应为相邻事件差: %d", tr.Steps[1].DurationMS)
	}
	if !tr.Steps[2].Degraded {
		t.Fatal("run.tool.degraded 必须标 degraded")
	}
	if strings.Contains(tr.Steps[2].Detail, "eyJhbGciOiJIUzI1NiJ9") {
		t.Fatalf("detail 必须脱敏: %q", tr.Steps[2].Detail)
	}
	if tr.Steps[3].Label != "运行中纠偏" {
		t.Fatalf("steering 步骤标签不对: %q", tr.Steps[3].Label)
	}
	if tr.Steps[4].Label != "完成" {
		t.Fatalf("终态标签不对: %q", tr.Steps[4].Label)
	}
}

// 超过上限的步骤要截断并如实标注（不能悄悄只显示前 500 条）。
func TestBuildRunTraceTruncates(t *testing.T) {
	events := make([]domain.Event, TraceStepLimit+5)
	for i := range events {
		events[i] = domain.Event{Seq: int64(i + 1), Type: "run.node.delta", Data: []byte(`{"delta":"x"}`),
			OccurredAtMS: int64(i)}
	}
	tr := buildRunTrace(&domain.Run{ID: "r1", Status: domain.Running}, events, time.Now)
	if !tr.Truncated || len(tr.Steps) != TraceStepLimit {
		t.Fatalf("应截断到 %d 并标 truncated: %d/%v", TraceStepLimit, len(tr.Steps), tr.Truncated)
	}
}

// 多副本取消：请求打到副本 B（本地没有该 run 的 goroutine），必须能中断跑在副本 A 的 Harness。
// 这条是「多副本不再半残」的验收断言。
func TestMultiReplicaCancelBusPropagatesToOwnerReplica(t *testing.T) {
	shared := kitredis.NewMemoryCancelBus()

	// 副本 A：真正跑 run 的那个（用一个会等很久的工具让 run 卡在运行中）。
	stA := newFakeStore()
	llmA := &pauseLLM{entered: make(chan struct{}), stopped: make(chan struct{})}
	svcA := New(stA, agentSpecDir(t, nil), llmA, nil, nil)
	svcA.CancelBus = shared
	stopA := svcA.RunCancelSubscriber(context.Background())
	defer stopA()

	out, _ := svcA.SubmitTurn(context.Background(), SubmitInput{
		TenantID: "t1", EmployeeID: "e1", IdempotencyKey: "k-cancel-bus", Text: "开始",
		Source: "console", Principal: []byte(`{"memberId":"m1"}`),
	})
	// 等副本 A 真的登记了 cancel 且已经进入模型调用（卡住）。
	waitRegistered(t, svcA, out.RunID)
	<-llmA.entered

	// 副本 B：只收到 Cancel 请求，本地 cancels 是空的。
	// 必须放一份**独立副本**：共享同一个 *Run 指针时，B 改状态会顺带改到 A 的内存视图，
	// 于是"没有广播也能通过"——那种断言是空的。
	snapshot := *stA.runs[out.RunID]
	stB := newFakeStore()
	stB.runs[out.RunID] = &snapshot
	svcB := New(stB, agentSpecDir(t, nil), &scriptLLM{}, nil, nil)
	svcB.CancelBus = shared

	ok, err := svcB.Cancel(context.Background(), out.RunID, "用户取消")
	if err != nil || !ok {
		t.Fatalf("副本 B 取消应成功: ok=%v err=%v", ok, err)
	}
	// 副本 A 的 goroutine 必须被中断：判据是「A 的模型调用 ctx 被取消 + A 的登记被清理」。
	// （不能断言 A 的 fake store 状态变成 cancelled —— 真实部署里状态是 B 在**同一个 PG** 上
	// 改的；两个独立 fake store 时那条断言会变成"通过与否取决于测试替身怎么共享指针"。）
	select {
	case <-llmA.stopped:
	case <-time.After(3 * time.Second):
		t.Fatal("副本 B 的取消没有中断副本 A 的模型调用（广播没生效）")
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, ok := svcA.cancels.Load(out.RunID); !ok {
			return // goroutine 已收尾并清理登记
		}
		if time.Now().After(deadline) {
			t.Fatal("副本 A 的 run 收尾后仍留在 cancels 里（泄漏）")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// pauseLLM 在模型调用里阻塞，并在 ctx 被取消时关闭 stopped：
// 「调用真的被中断了」是显式信号，不靠缓冲区空闲之类的推断。
type pauseLLM struct {
	entered chan struct{}
	stopped chan struct{}
}

func (p *pauseLLM) Chat(ctx context.Context, _ dsl.LLMRequest) (dsl.LLMResult, error) {
	close(p.entered)
	<-ctx.Done()
	close(p.stopped)
	return dsl.LLMResult{}, ctx.Err()
}

func (p *pauseLLM) Embed(context.Context, []string) ([][]float32, error) { return nil, nil }

// waitRegistered 等到该 run 的 cancel 函数登记在 Map 里（否则 Cancel 会走「没有执行者」分支）。
func waitRegistered(t *testing.T, svc *Service, runID string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, ok := svc.cancels.Load(runID); ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("run %s 未在 3s 内登记 cancel（可能已结束）", runID)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// 群绑定的部门必须一路透传到知识检索（runtime 不自己决定木桶作用域，
// 但必须把 run.GroupTeam 交给控制面；丢在这里等于木桶只按提问人团队算）。
func TestGroupTeamPropagatedToKnowledgeRetrieval(t *testing.T) {
	st := newFakeStore()
	know := &fakeKnowledge{block: "资料片段"}
	llm := &scriptLLM{results: []dsl.LLMResult{
		{ToolCalls: []dsl.ToolCall{{ID: "k1", Name: "knowledge.search", Arguments: `{"q":"住宿标准"}`}}},
		{Text: "按资料回答。"},
	}}
	dir := agentSpecDir(t, func(s *dsl.AgentSpec) {
		s.Knowledge = dsl.AgentKnowledgeConfig{SourceIDs: []string{"src-1"}, TopK: 3}
		s.Tools = dsl.AgentToolsConfig{Builtin: []string{"knowledge.search"}}
	})
	svc := New(st, dir, llm, know, nil)
	out, _ := svc.SubmitTurn(context.Background(), SubmitInput{
		TenantID: "t1", EmployeeID: "e1", IdempotencyKey: "k-group-team", Text: "住宿标准多少",
		Source: "im", ChatType: "group", GroupTeam: "研发二组",
		Principal: []byte(`{"memberId":"m1"}`),
	})
	run := waitTerminal(t, st, out.RunID)
	if run.Status != "succeeded" {
		t.Fatalf("应成功: %s/%s", run.Status, run.ErrorDetail)
	}
	if run.GroupTeam != "研发二组" {
		t.Fatalf("run 必须持久化群绑定的部门: %q", run.GroupTeam)
	}
	if know.lastChatType != "group" || know.lastGroupTeam != "研发二组" {
		t.Fatalf("检索必须带上群的部门（否则木桶按提问人团队算 = 越权）: chatType=%q groupTeam=%q",
			know.lastChatType, know.lastGroupTeam)
	}
}
