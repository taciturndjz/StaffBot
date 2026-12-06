package app

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"staffbot/contracts/dsl"
	"staffbot/services/runtime/domain"
	"staffbot/services/runtime/ports"
)

// scriptLLM 按脚本回放：每次 Chat 取一个结果；脚本用完后返回最后一个。
type scriptLLM struct {
	mu      sync.Mutex
	results []dsl.LLMResult
	reqs    []dsl.LLMRequest
	failOn  int // 第 n 次调用返回错误（0=不注入错误）
	calls   int
}

func (l *scriptLLM) Chat(_ context.Context, req dsl.LLMRequest) (dsl.LLMResult, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls++
	l.reqs = append(l.reqs, req)
	if l.failOn > 0 && l.calls == l.failOn {
		return dsl.LLMResult{}, context.DeadlineExceeded
	}
	if len(l.results) == 0 {
		return dsl.LLMResult{Text: "空回答"}, nil
	}
	r := l.results[0]
	if len(l.results) > 1 {
		l.results = l.results[1:]
	}
	return r, nil
}

func (l *scriptLLM) last() dsl.LLMRequest {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.reqs) == 0 {
		return dsl.LLMRequest{}
	}
	return l.reqs[len(l.reqs)-1]
}

func agentSpecDir(t *testing.T, mutate func(s *dsl.AgentSpec)) fakeDir {
	t.Helper()
	spec := &dsl.AgentSpec{
		Identity:   dsl.AgentIdentity{Name: "ops", DisplayName: "运维助手", SoulMD: "你是 运维值班专家。"},
		Model:      dsl.AgentModelConfig{Route: "route:default-chat"},
		Memory:     dsl.AgentMemoryConfig{Enabled: true, WindowTurns: 4, AutoCompact: true},
		Knowledge:  dsl.AgentKnowledgeConfig{SourceIDs: []string{"ks1"}, TopK: 3},
		Guardrails: dsl.AgentGuardrails{DefaultPermissionMode: "accept_edits", Budget: dsl.AgentBudget{MaxSteps: 6}},
	}
	if mutate != nil {
		mutate(spec)
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	return fakeDir{dsl: raw, hash: spec.Hash()}
}

// 端到端：AgentSpec + Harness 工具循环 → 落事件 → 终态 outputs.answer。
func TestAgentV2ToolLoopSucceeds(t *testing.T) {
	st := newFakeStore()
	llm := &scriptLLM{results: []dsl.LLMResult{
		{ToolCalls: []dsl.ToolCall{{ID: "c1", Name: "now"}}, Tokens: 5},
		{Text: "现在是 2026-11-19T00:00:00Z。", Tokens: 7},
	}}
	svc := New(st, agentSpecDir(t, nil), llm, nil, nil)
	svc.Now = func() time.Time { return time.UnixMilli(1763500000000) }

	out, err := svc.SubmitTurn(context.Background(), SubmitInput{
		TenantID: "t1", EmployeeID: "e1", IdempotencyKey: "k-agent-1", Text: "现在几点？", Source: "im",
		Principal: []byte(`{"memberId":"m1"}`),
	})
	if err != nil || out.Disposition != "ACCEPTED" {
		t.Fatalf("submit: %+v err=%v", out, err)
	}
	run := waitTerminal(t, st, out.RunID)
	if run.Status != "succeeded" {
		t.Fatalf("应成功，实际 %s/%s", run.Status, run.ErrorDetail)
	}
	var outputs struct {
		Answer string `json:"answer"`
	}
	_ = json.Unmarshal(run.Outputs, &outputs)
	if !strings.Contains(outputs.Answer, "2026-11-19") {
		t.Fatalf("answer 不正确: %q", outputs.Answer)
	}
	// 工具调用必须有审计事件（AGENTS §5.14）。
	types := eventTypes(t, st, out.RunID)
	for _, want := range []string{"run.started", "run.tool.call", "run.tool.result", "run.succeeded"} {
		if !contains(types, want) {
			t.Fatalf("缺少事件 %s（实际 %v）", want, types)
		}
	}
	// 模型请求必须带原生工具声明（不是文本 ReAct）。
	if len(llm.reqs[0].ToolSchemas) == 0 {
		t.Fatal("必须以原生 tool_calls 方式调用模型")
	}
}

// sys:ask_user 挂起 → 落 pending(ask_user) → 用户作答 → 原地续跑，seq 连续不重复。
func TestAgentV2AskUserPauseResume(t *testing.T) {
	st := newFakeStore()
	llm := &scriptLLM{results: []dsl.LLMResult{
		{ToolCalls: []dsl.ToolCall{{ID: "a1", Name: dsl.AskUserTool,
			Arguments: `{"questions":[{"question":"查哪条产线？","options":["真空","低温"]}]}`}}},
		{Text: "真空系统昨日 3 条告警。"},
	}}
	svc := New(st, agentSpecDir(t, nil), llm, nil, nil)
	svc.Now = func() time.Time { return time.UnixMilli(1763500000000) }

	out, _ := svc.SubmitTurn(context.Background(), SubmitInput{
		TenantID: "t1", EmployeeID: "e1", IdempotencyKey: "k-agent-ask", Text: "查告警", Source: "im",
		Principal: []byte(`{"memberId":"m1"}`),
	})
	run := waitStatus(t, st, out.RunID, domain.Paused)
	if run.Status != domain.Paused {
		t.Fatalf("应挂起，实际 %s", run.Status)
	}
	var pending *domain.PendingApproval
	for _, p := range st.pending {
		if p.RunID == out.RunID {
			pending = p
		}
	}
	if pending == nil || pending.InteractionKind != dsl.InteractionAskUser {
		t.Fatalf("pending 未落库或类型错误: %+v", pending)
	}
	if !strings.Contains(string(pending.CardState), "真空") {
		t.Fatalf("卡片缺选项: %s", pending.CardState)
	}

	// 用户回答"真空"：走与 IM/控制台同一条 Resume 通道。
	res, err := svc.Resume(context.Background(), ResumeInput{
		TenantID: "t1", RunID: out.RunID, TaskID: pending.TaskID, Decision: "answer:真空",
		DecidedBy: "m1", Force: true,
	})
	if err != nil || res.Result != "RESUMED" {
		t.Fatalf("resume: %+v err=%v", res, err)
	}
	done := waitTerminal(t, st, out.RunID)
	if done.Status != "succeeded" {
		t.Fatalf("恢复后应成功，实际 %s/%s", done.Status, done.ErrorDetail)
	}
	// 答案作为 tool 观察回填（第二轮 prompt/历史里必须出现"真空"）。
	last := llm.last()
	found := false
	for _, m := range last.History {
		if m.Role == "tool" && m.Content == "真空" {
			found = true
		}
	}
	if !found {
		t.Fatalf("答复未回填为 tool 消息: %+v", last.History)
	}
	// seq 严格递增且不重复。
	assertSeqMonotonic(t, st, out.RunID)
}

// PreToolUse 门：default 模式的写工具必须审批，批准后才执行。
func TestAgentV2ToolApprovalGate(t *testing.T) {
	st := newFakeStore()
	llm := &scriptLLM{results: []dsl.LLMResult{
		{ToolCalls: []dsl.ToolCall{{ID: "m1", Name: "memory.remember", Arguments: `{"fact":"偏好表格"}`}}},
		{Text: "记住了。"},
	}}
	dir := agentSpecDir(t, func(s *dsl.AgentSpec) {
		s.Memory.LongTermEnabled = true
		s.Guardrails.DefaultPermissionMode = "default"
	})
	svc := New(st, dir, llm, nil, nil)
	svc.Now = func() time.Time { return time.UnixMilli(1763500000000) }

	out, _ := svc.SubmitTurn(context.Background(), SubmitInput{
		TenantID: "t1", EmployeeID: "e1", IdempotencyKey: "k-agent-approval", Text: "记住偏好", Source: "im",
		Principal: []byte(`{"memberId":"m1"}`),
	})
	waitStatus(t, st, out.RunID, domain.Paused)
	if len(st.memories) != 0 {
		t.Fatal("审批前不得写入用户记忆")
	}
	var taskID string
	for _, p := range st.pending {
		if p.RunID == out.RunID {
			taskID = p.TaskID
			if p.InteractionKind != dsl.InteractionApproval {
				t.Fatalf("应为 approval 交互: %+v", p)
			}
		}
	}
	if taskID == "" {
		t.Fatal("未生成审批待办")
	}
	if res, err := svc.Resume(context.Background(), ResumeInput{
		TenantID: "t1", RunID: out.RunID, TaskID: taskID, Decision: "approve", DecidedBy: "m1", Force: true,
	}); err != nil || res.Result != "RESUMED" {
		t.Fatalf("approve: %+v err=%v", res, err)
	}
	done := waitTerminal(t, st, out.RunID)
	if done.Status != "succeeded" {
		t.Fatalf("批准后应成功: %s/%s", done.Status, done.ErrorDetail)
	}
	if len(st.memories) != 1 || st.memories[0].Content != "偏好表格" {
		t.Fatalf("批准后应写入记忆: %+v", st.memories)
	}
}

// 长期记忆：BeforeRun 注入 Top-K（仅私聊），群聊不注入（隐私红线）。
func TestAgentV2UserMemoryScopedToDM(t *testing.T) {
	st := newFakeStore()
	if err := st.AddUserMemory(context.Background(), &domain.UserMemory{
		ID: "m-1", TenantID: "t1", AgentID: "e1", UserID: "m1", Category: "pref", Content: "偏好表格输出",
	}); err != nil {
		t.Fatal(err)
	}
	llm := &scriptLLM{results: []dsl.LLMResult{{Text: "好的"}}}
	dir := agentSpecDir(t, func(s *dsl.AgentSpec) { s.Memory.LongTermEnabled = true })
	svc := New(st, dir, llm, nil, nil)
	svc.Now = func() time.Time { return time.UnixMilli(1763500000000) }

	out, _ := svc.SubmitTurn(context.Background(), SubmitInput{
		TenantID: "t1", EmployeeID: "e1", IdempotencyKey: "k-mem-dm", Text: "帮我总结", Source: "im",
		Principal: []byte(`{"memberId":"m1"}`), ChatType: "p2p",
	})
	waitTerminal(t, st, out.RunID)
	if !strings.Contains(systemOf(t, llm), "偏好表格输出") {
		t.Fatalf("私聊必须注入个人记忆: %q", systemOf(t, llm))
	}

	llm2 := &scriptLLM{results: []dsl.LLMResult{{Text: "好的"}}}
	svc2 := New(newFakeStore(), dir, llm2, nil, nil)
	svc2.Now = svc.Now
	svc2.Store.(*fakeStore).memories = []domain.UserMemory{{
		ID: "m-1", TenantID: "t1", AgentID: "e1", UserID: "m1", Category: "pref", Content: "偏好表格输出",
	}}
	out2, _ := svc2.SubmitTurn(context.Background(), SubmitInput{
		TenantID: "t1", EmployeeID: "e1", IdempotencyKey: "k-mem-group", Text: "群里总结", Source: "im",
		Principal: []byte(`{"memberId":"m1"}`), ChatType: "group",
	})
	waitTerminal(t, svc2.Store.(*fakeStore), out2.RunID)
	if strings.Contains(systemOf(t, llm2), "偏好表格输出") {
		t.Fatalf("群聊绝不能注入个人记忆: %q", systemOf(t, llm2))
	}
}

// 模型撤权必须按 Agent 归属人透传给模型网关（P1-02 的运行期一半）。
func TestAgentV2PassesAgentOwner(t *testing.T) {
	st := newFakeStore()
	llm := &scriptLLM{results: []dsl.LLMResult{{Text: "ok"}}}
	dir := fakeDir{dsl: agentSpecDir(t, nil).dsl, hash: "h", owner: "owner-1"}
	svc := New(st, dir, llm, nil, nil)
	out, _ := svc.SubmitTurn(context.Background(), SubmitInput{
		TenantID: "t1", EmployeeID: "e1", IdempotencyKey: "k-owner", Text: "hi", Source: "im",
		Principal: []byte(`{"memberId":"m1"}`),
	})
	run := waitTerminal(t, st, out.RunID)
	if run.AgentOwner != "owner-1" {
		t.Fatalf("run 必须钉死 Agent 归属人: %q", run.AgentOwner)
	}
	if llm.last().AgentOwnerID != "owner-1" {
		t.Fatalf("模型调用必须携带 agent_owner_id: %q", llm.last().AgentOwnerID)
	}
}

// ---------- 测试辅助 ----------

func eventTypes(t *testing.T, st *fakeStore, runID string) []string {
	t.Helper()
	evs, err := st.ListEvents(context.Background(), runID, 0)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(evs))
	for _, e := range evs {
		out = append(out, e.Type)
	}
	return out
}

func contains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

func assertSeqMonotonic(t *testing.T, st *fakeStore, runID string) {
	t.Helper()
	evs, _ := st.ListEvents(context.Background(), runID, 0)
	var last int64
	for _, e := range evs {
		if e.Seq <= last {
			t.Fatalf("seq 必须严格递增: 上一条 %d，本条 %d（%s）", last, e.Seq, e.Type)
		}
		last = e.Seq
	}
}

func systemOf(t *testing.T, llm *scriptLLM) string {
	t.Helper()
	for _, m := range llm.last().History {
		if m.Role == "system" {
			return m.Content
		}
	}
	return ""
}

var _ ports.ModelGateway = (*scriptLLM)(nil)

// P1-08：token 预算感知压缩必须在 BeforeModel 触发，且摘要落到 rt.conversation；
// 压缩失败走 fail-open（退回滑动截断 + degraded 事件），绝不阻断主对话。
func TestAgentV2CompactionTokenBudget(t *testing.T) {
	st := newFakeStore()
	// 造 6 轮已完成历史（每轮 ~400 字，估算 token 远超阈值）。
	for i := 0; i < 6; i++ {
		id := "run-hist-" + string(rune('a'+i))
		st.runs[id] = &domain.Run{ID: id, TenantID: "t1", EmployeeID: "e1", Status: domain.Succeeded,
			Inputs:  []byte(`{"text":"` + strings.Repeat("历史提问", 40) + `","conversation_key":"conv-1"}`),
			Outputs: []byte(`{"answer":"` + strings.Repeat("历史回答", 40) + `"}`)}
		st.runOrder = append(st.runOrder, id)
	}
	llm := &scriptLLM{results: []dsl.LLMResult{
		{Text: "目标：查告警；已确认：真空有 3 条；待办：无。", Tokens: 30}, // 压缩器调用
		{Text: "真空系统昨日 3 条告警。", Tokens: 9},
	}}
	dir := agentSpecDir(t, func(s *dsl.AgentSpec) {
		s.Memory.CompactThresholdTokens = 800
		s.Memory.WindowTurns = 2
	})
	svc := New(st, dir, llm, nil, nil)
	svc.Now = func() time.Time { return time.UnixMilli(1763500000000) }

	out, _ := svc.SubmitTurn(context.Background(), SubmitInput{
		TenantID: "t1", EmployeeID: "e1", IdempotencyKey: "k-compact", Text: "查告警", Source: "im",
		ConversationKey: "conv-1", Principal: []byte(`{"memberId":"m1"}`),
	})
	run := waitTerminal(t, st, out.RunID)
	if run.Status != "succeeded" {
		t.Fatalf("压缩后仍应成功: %s/%s", run.Status, run.ErrorDetail)
	}
	types := eventTypes(t, st, out.RunID)
	if !contains(types, "run.agent.compacted") {
		t.Fatalf("必须发 run.agent.compacted 事件（降级/压缩都要可观测）: %v", types)
	}
	conv := st.convs["t1|e1|conv-1"]
	if conv == nil || !strings.Contains(conv.Summary, "待办") {
		t.Fatalf("摘要是 要写回 rt.conversation: %+v", conv)
	}
	// 压缩器调用必须最先发生，且 prompt 里带历史。
	if llm.reqs[0].NodeID != "__harness_compact" || !strings.Contains(llm.reqs[0].Prompt, "历史提问") {
		t.Fatalf("压缩调用入参异常: node=%q", llm.reqs[0].NodeID)
	}
	// 最近 window_turns 的完整轮次必须保留（不能被摘要吞掉）。
	last := llm.last().History
	var users int
	for _, m := range last {
		if m.Role == "user" {
			users++
		}
	}
	if users < 2 {
		t.Fatalf("应保留最近 2 轮完整对话: %d", users)
	}
}

// 压缩失败 fail-open：主对话照常完成，事件标 degraded。
func TestAgentV2CompactionFailOpen(t *testing.T) {
	st := newFakeStore()
	for i := 0; i < 4; i++ {
		id := "run-hist2-" + string(rune('a'+i))
		st.runs[id] = &domain.Run{ID: id, TenantID: "t1", EmployeeID: "e1", Status: domain.Succeeded,
			Inputs:  []byte(`{"text":"` + strings.Repeat("旧问题", 60) + `","conversation_key":"conv-2"}`),
			Outputs: []byte(`{"answer":"` + strings.Repeat("旧回答", 60) + `"}`)}
		st.runOrder = append(st.runOrder, id)
	}
	llm := &scriptLLM{failOn: 1, results: []dsl.LLMResult{{Text: "ok", Tokens: 3}}}
	dir := agentSpecDir(t, func(s *dsl.AgentSpec) {
		s.Memory.CompactThresholdTokens = 300
		s.Memory.WindowTurns = 1
	})
	svc := New(st, dir, llm, nil, nil)
	out, _ := svc.SubmitTurn(context.Background(), SubmitInput{
		TenantID: "t1", EmployeeID: "e1", IdempotencyKey: "k-compact-2", Text: "继续", Source: "im",
		ConversationKey: "conv-2", Principal: []byte(`{"memberId":"m1"}`),
	})
	run := waitTerminal(t, st, out.RunID)
	if run.Status != "succeeded" {
		t.Fatalf("压缩失败必须 fail-open: %s/%s", run.Status, run.ErrorDetail)
	}
	var sawDegraded, sawSucceededDegraded bool
	for _, e := range mustEvents(t, st, out.RunID) {
		raw := string(e.Data)
		if e.Type == "run.agent.compacted" && strings.Contains(raw, `"degraded":true`) {
			sawDegraded = true
		}
		// 终态卡片读的是 run.succeeded.degraded：只发事件不置状态等于「用户看不到」。
		if e.Type == "run.succeeded" && strings.Contains(raw, `"degraded":true`) {
			sawSucceededDegraded = true
		}
	}
	if !sawDegraded {
		t.Fatal("压缩失败必须发 degraded=true 事件（禁止静默降级）")
	}
	if !sawSucceededDegraded {
		t.Fatal("压缩失败必须落 st.Degraded（run.succeeded.degraded=true）")
	}
}

func mustEvents(t *testing.T, st *fakeStore, runID string) []domain.Event {
	t.Helper()
	evs, err := st.ListEvents(context.Background(), runID, 0)
	if err != nil {
		t.Fatal(err)
	}
	return evs
}

// 群聊受限标记必须随 checkpoint 持久化：否则「命中受限资料 → 暂停审批 → 恢复」之后，
// 完整回答会被当成普通答案发进群（真实泄露路径）。
func TestAgentV2RestrictedFlagSurvivesResume(t *testing.T) {
	st := newFakeStore()
	llm := &scriptLLM{results: []dsl.LLMResult{
		{ToolCalls: []dsl.ToolCall{{ID: "k1", Name: "knowledge.search", Arguments: `{"q":"处置手册"}`}}},
		{ToolCalls: []dsl.ToolCall{{ID: "a1", Name: dsl.AskUserTool, Arguments: `{"questions":[{"question":"继续吗？","options":["继续"]}]}`}}},
		{Text: "受限资料：真空泵复位步骤见第 3 节。"},
	}}
	know := &fakeKnowledge{block: "### 手册\n复位步骤", aclFiltered: 1}
	dir := agentSpecDir(t, func(s *dsl.AgentSpec) { s.Knowledge.SourceIDs = []string{"ks1"} })
	svc := New(st, dir, llm, know, nil)
	svc.Now = func() time.Time { return time.UnixMilli(1763500000000) }

	out, _ := svc.SubmitTurn(context.Background(), SubmitInput{
		TenantID: "t1", EmployeeID: "e1", IdempotencyKey: "k-restricted", Text: "查处置手册", Source: "im",
		ConversationKey: "g|conv", Principal: []byte(`{"memberId":"m1"}`), ChatType: "group",
	})
	waitStatus(t, st, out.RunID, domain.Paused)
	var taskID string
	for _, p := range st.pending {
		if p.RunID == out.RunID {
			taskID = p.TaskID
		}
	}
	if taskID == "" {
		t.Fatal("应挂起 ask_user")
	}
	if _, err := svc.Resume(context.Background(), ResumeInput{
		TenantID: "t1", RunID: out.RunID, TaskID: taskID, Decision: "answer:继续", DecidedBy: "m1", Force: true,
	}); err != nil {
		t.Fatal(err)
	}
	waitTerminal(t, st, out.RunID)
	// 恢复后的 run.succeeded 必须仍带 restricted=true。
	var ok bool
	for _, e := range mustEvents(t, st, out.RunID) {
		if e.Type == "run.succeeded" && strings.Contains(string(e.Data), `"restricted":true`) {
			ok = true
		}
	}
	if !ok {
		t.Fatalf("恢复后必须保留 restricted=true（否则群聊泄露）: %s", lastEventData(t, st, out.RunID, "run.succeeded"))
	}
}

func lastEventData(t *testing.T, st *fakeStore, runID, typ string) string {
	t.Helper()
	out := ""
	for _, e := range mustEvents(t, st, runID) {
		if e.Type == typ {
			out = string(e.Data)
		}
	}
	return out
}

// fakeKnowledge 记录调用并返回可控的 ACLFiltered。
type fakeKnowledge struct {
	block       string
	aclFiltered int
	calls       int
	// 最近一次检索透传的会话上下文（群聊木桶断言用）。
	lastChatType  string
	lastGroupTeam string
}

func (f *fakeKnowledge) Retrieve(_ context.Context, _ []byte, _ []string, _ string, _ int,
	chatType, groupTeam string) (ports.KnowledgeResult, error) {
	f.calls++
	f.lastChatType, f.lastGroupTeam = chatType, groupTeam
	return ports.KnowledgeResult{Text: f.block, ACLFiltered: f.aclFiltered}, nil
}

// 工具暴露必须真的听 tools.builtin：面板上取消勾选后模型就不该再看到它（否则是假开关）。
func TestAgentV2ToolSchemasHonorBuiltin(t *testing.T) {
	svc := New(newFakeStore(), agentSpecDir(t, nil), &scriptLLM{}, nil, nil)
	spec := &dsl.AgentSpec{
		Knowledge: dsl.AgentKnowledgeConfig{SourceIDs: []string{"ks1"}, TopK: 3},
		Memory:    dsl.AgentMemoryConfig{LongTermEnabled: true},
		Tools:     dsl.AgentToolsConfig{Builtin: []string{"todo_write"}},
	}
	names := func() map[string]bool {
		out := map[string]bool{}
		for _, t := range svc.agentToolSchemas(context.Background(), spec, &domain.Run{}) {
			out[t.Name] = true
		}
		return out
	}
	got := names()
	if got["knowledge.search"] || got["memory.remember"] {
		t.Fatalf("未勾选的工具必须不暴露: %+v", got)
	}
	if !got["todo_write"] || !got["sys:ask_user"] || !got["now"] {
		t.Fatalf("元工具与只读工具应始终可用: %+v", got)
	}

	spec.Tools.Builtin = []string{"todo_write", "knowledge.search", "memory.remember"}
	got = names()
	if !got["knowledge.search"] || !got["memory.remember"] || !got["memory.forget"] {
		t.Fatalf("勾选后必须暴露: %+v", got)
	}

	// 老 spec 没写清单：默认全开（升级不夺能力）
	spec.Tools.Builtin = nil
	if got = names(); !got["knowledge.search"] || !got["memory.remember"] {
		t.Fatalf("空清单应默认全开: %+v", got)
	}
}

// ---------- 生产加固回归（模块 2–5） ----------

// 快照落库失败必须 fail-closed：不建 pending、不置 paused，直接 SB-RUN-1006 失败。
func TestSaveCheckpointErrorFailClosed(t *testing.T) {
	st := newFakeStore()
	st.cpErr = errors.New("pg: connection refused")
	svc := New(st, approvalDir(t), approvalLLM(), nil, nil)
	svc.Now = func() time.Time { return time.UnixMilli(1763500000000) }

	out, err := svc.SubmitTurn(context.Background(), SubmitInput{
		TenantID: "t1", EmployeeID: "e1", IdempotencyKey: "k-cp", Text: "记住偏好",
		Source: "im", Principal: []byte(`{"memberId":"m1"}`),
	})
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	run := waitTerminal(t, st, out.RunID)
	if run.Status != domain.Failed || run.ErrorCode != "SB-RUN-1006" {
		t.Fatalf("快照失败必须 SB-RUN-1006 失败: %s/%s", run.Status, run.ErrorCode)
	}
	if n := len(st.pending); n != 0 {
		t.Fatalf("快照失败后不得留下待办: %d", n)
	}
}

// 原始错误只进日志：run.failed 事件载荷不得带内网地址 / SQLSTATE。
func TestRunFailedMessageSanitized(t *testing.T) {
	st := newFakeStore()
	svc := New(st, plainSpecDir(t), failingLLM{}, nil, nil)
	svc.Now = func() time.Time { return time.UnixMilli(1763500000000) }
	out, err := svc.SubmitTurn(context.Background(), SubmitInput{
		TenantID: "t1", EmployeeID: "e1", IdempotencyKey: "k-err", Text: "hi", Source: "im",
		Principal: []byte(`{"memberId":"m1"}`),
	})
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	run := waitTerminal(t, st, out.RunID)
	if run.Status != domain.Failed {
		t.Fatalf("模型故障应失败: %s", run.Status)
	}
	for _, e := range mustEvents(t, st, out.RunID) {
		if e.Type != "run.failed" {
			continue
		}
		raw := string(e.Data)
		for _, leak := range []string{"10.20.30.40", "SQLSTATE", "postgres://"} {
			if strings.Contains(raw, leak) {
				t.Fatalf("run.failed 泄露内部细节 %q: %s", leak, raw)
			}
		}
		return
	}
	t.Fatal("缺少 run.failed 事件")
}

type failingLLM struct{}

func (failingLLM) Chat(context.Context, dsl.LLMRequest) (dsl.LLMResult, error) {
	return dsl.LLMResult{}, errors.New("dial tcp 10.20.30.40:5432: SQLSTATE 08006 postgres://sb:pw@db")
}

// flakyKnowledge 前 failTimes 次返回瞬态错误（Unavailable），之后正常返回。
type flakyKnowledge struct {
	mu        sync.Mutex
	failTimes int
	calls     int
}

func (f *flakyKnowledge) Retrieve(_ context.Context, _ []byte, _ []string, _ string, _ int,
	_, _ string) (ports.KnowledgeResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.calls <= f.failTimes {
		return ports.KnowledgeResult{}, status.Error(codes.Unavailable, "upstream 503")
	}
	return ports.KnowledgeResult{Text: "### 手册\n处置步骤：先断电。"}, nil
}

func (f *flakyKnowledge) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// 只读工具的瞬态故障自动退避重试（2 次）后成功；写工具绝不自动重试。
func TestAgentReadOnlyToolTransientRetry(t *testing.T) {
	st := newFakeStore()
	llm := &scriptLLM{results: []dsl.LLMResult{
		{ToolCalls: []dsl.ToolCall{{ID: "k1", Name: "knowledge.search", Arguments: `{"q":"处置"}`}}},
		{Text: "按手册先断电。"},
	}}
	know := &flakyKnowledge{failTimes: 1}
	svc := New(st, agentSpecDir(t, nil), llm, know, nil)
	svc.Now = func() time.Time { return time.UnixMilli(1763500000000) }
	out, err := svc.SubmitTurn(context.Background(), SubmitInput{
		TenantID: "t1", EmployeeID: "e1", IdempotencyKey: "k-retry", Text: "怎么处置",
		Source: "im", Principal: []byte(`{"memberId":"m1"}`),
	})
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	run := waitTerminal(t, st, out.RunID)
	if run.Status != domain.Succeeded {
		t.Fatalf("只读工具瞬态故障应重试后成功: %s/%s", run.Status, run.ErrorDetail)
	}
	if know.count() != 2 {
		t.Fatalf("应重试 1 次（共 2 次调用），实际 %d", know.count())
	}

	// 写工具：同样的故障不得重试（一次「超时」不代表没生效，重放等于写两遍）。
	st2 := newFakeStore()
	specDir := agentSpecDir(t, func(s *dsl.AgentSpec) {
		s.Memory.LongTermEnabled = true
		s.Guardrails.DefaultPermissionMode = "accept_edits"
	})
	writeLLM := &scriptLLM{results: []dsl.LLMResult{
		{ToolCalls: []dsl.ToolCall{{ID: "m1", Name: "memory.remember", Arguments: `{"fact":"偏好表格"}`}}},
		{Text: "已了解。"},
	}}
	failingStore := &failingMemoryStore{fakeStore: newFakeStore()}
	svc2 := New(failingStore, specDir, writeLLM, nil, nil)
	svc2.Now = func() time.Time { return time.UnixMilli(1763500000000) }
	out2, err := svc2.SubmitTurn(context.Background(), SubmitInput{
		TenantID: "t1", EmployeeID: "e1", IdempotencyKey: "k-write", Text: "记住",
		Source: "im", Principal: []byte(`{"memberId":"m1"}`),
	})
	if err != nil {
		t.Fatalf("submit2: %v", err)
	}
	run2 := waitTerminal(t, failingStore.fakeStore, out2.RunID)
	if run2.Status != domain.Succeeded {
		t.Fatalf("写工具故障应降级而不是失败: %s/%s", run2.Status, run2.ErrorDetail)
	}
	if failingStore.attempts != 1 {
		t.Fatalf("写工具绝不允许自动重试，实际写了 %d 次", failingStore.attempts)
	}
	_ = st2
}

// failingMemoryStore 让写记忆固定失败，并统计真正落库的尝试次数。
type failingMemoryStore struct {
	*fakeStore
	attempts int
}

func (f *failingMemoryStore) AddUserMemory(context.Context, *domain.UserMemory) error {
	f.attempts++
	return status.Error(codes.Unavailable, "rt.user_memory unavailable")
}

// ---------- Stage A 回归 ----------

// 压缩请求必须带上 Agent 归属人：漏传会让受限路由一律 403，长会话永远退化成滑动截断。
func TestCompactMessagesPassesAgentOwnerID(t *testing.T) {
	st := newFakeStore()
	for i := 0; i < 4; i++ {
		id := "run-owner-" + string(rune('a'+i))
		st.runs[id] = &domain.Run{ID: id, TenantID: "t1", EmployeeID: "e1", Status: domain.Succeeded,
			Inputs:  []byte(`{"text":"` + strings.Repeat("旧问题", 60) + `","conversation_key":"conv-owner"}`),
			Outputs: []byte(`{"answer":"` + strings.Repeat("旧回答", 60) + `"}`)}
		st.runOrder = append(st.runOrder, id)
	}
	llm := &scriptLLM{results: []dsl.LLMResult{{Text: "ok", Tokens: 3}}}
	dir := agentSpecDir(t, func(s *dsl.AgentSpec) {
		s.Memory.CompactThresholdTokens = 300
		s.Memory.WindowTurns = 1
	})
	dir.owner = "owner-member-1"
	svc := New(st, dir, llm, nil, nil)
	out, _ := svc.SubmitTurn(context.Background(), SubmitInput{
		TenantID: "t1", EmployeeID: "e1", IdempotencyKey: "k-owner", Text: "继续", Source: "im",
		ConversationKey: "conv-owner", Principal: []byte(`{"memberId":"m1"}`),
	})
	if run := waitTerminal(t, st, out.RunID); run.Status != "succeeded" {
		t.Fatalf("run 应成功: %s/%s", run.Status, run.ErrorDetail)
	}
	var sawCompact bool
	for _, req := range llm.reqs {
		if req.NodeID != "__harness_compact" {
			continue
		}
		sawCompact = true
		if req.AgentOwnerID != "owner-member-1" {
			t.Fatalf("压缩请求必须带 AgentOwnerID，实际 %q", req.AgentOwnerID)
		}
	}
	if !sawCompact {
		t.Fatal("未触发压缩，用例没有覆盖到目标代码")
	}
}

// blockingLLM 进入 Chat 后阻塞，直到 ctx 被取消（模拟长推理）。
type blockingLLM struct{ entered chan struct{} }

func (b *blockingLLM) Chat(ctx context.Context, _ dsl.LLMRequest) (dsl.LLMResult, error) {
	select {
	case b.entered <- struct{}{}:
	default:
	}
	<-ctx.Done()
	return dsl.LLMResult{}, ctx.Err()
}

// 真取消：Cancel 必须把中断传进循环，且不再进入下一步（也不跑后续工具）。
func TestCancelStopsRunningHarnessLoop(t *testing.T) {
	st := newFakeStore()
	llm := &blockingLLM{entered: make(chan struct{}, 1)}
	svc := New(st, plainSpecDir(t), llm, nil, nil)
	svc.Now = func() time.Time { return time.UnixMilli(1763500000000) }

	out, err := svc.SubmitTurn(context.Background(), SubmitInput{
		TenantID: "t1", EmployeeID: "e1", IdempotencyKey: "k-cancel", Text: "长任务", Source: "im",
		ConversationKey: "conv-cancel", Principal: []byte(`{"memberId":"m1"}`),
	})
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	select {
	case <-llm.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("run 未进入模型调用")
	}
	ok, err := svc.Cancel(context.Background(), out.RunID, "用户点了停止")
	if err != nil || !ok {
		t.Fatalf("cancel: ok=%v err=%v", ok, err)
	}
	run := waitTerminal(t, st, out.RunID)
	if run.Status != domain.Cancelled {
		t.Fatalf("终态必须保持 cancelled（不能被覆写成 failed）: %s/%s", run.Status, run.ErrorCode)
	}
	// 取消只发一条 run.cancelled（两张取消卡是用户可见的重复投递）。
	// 状态由 Cancel 同步落库、事件由被中断的循环收口时发，所以先等事件到位，再确认不会来第二条。
	countCancelled := func() int {
		n := 0
		for _, e := range mustEvents(t, st, out.RunID) {
			if e.Type == "run.cancelled" {
				n++
			}
		}
		return n
	}
	deadline := time.Now().Add(2 * time.Second)
	for countCancelled() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(80 * time.Millisecond) // 给「重复投递」留出发生的机会
	if n := countCancelled(); n != 1 {
		t.Fatalf("run.cancelled 事件数量应为 1，实际 %d", n)
	}
}
