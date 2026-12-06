package dsl

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// fakeModel 按脚本回放：每次调用取一个预设结果（用完后重复最后一个）。
type fakeModel struct {
	results []HarnessModelResult
	calls   []HarnessModelRequest
}

func (f *fakeModel) fn() func(context.Context, HarnessModelRequest) (HarnessModelResult, error) {
	return func(_ context.Context, req HarnessModelRequest) (HarnessModelResult, error) {
		f.calls = append(f.calls, req)
		if len(f.results) == 0 {
			return HarnessModelResult{Text: "空"}, nil
		}
		r := f.results[0]
		if len(f.results) > 1 {
			f.results = f.results[1:]
		}
		return r, nil
	}
}

func newTestHarness(spec *AgentSpec, model *fakeModel, tool func(context.Context, HCToolCall) (ToolOutcome, error)) (*Harness, *[]string) {
	var events []string
	h := &Harness{
		Spec: spec, Model: model.fn(), Tool: tool,
		Emit: func(typ string, _ map[string]any) { events = append(events, typ) },
		Now:  func() time.Time { return time.Unix(0, 0) },
	}
	return h, &events
}

// okTool 把「纯文本结果」包成成功分类，省掉每个用例重复写 Kind。
func okTool(fn func(context.Context, HCToolCall) (string, bool)) func(context.Context, HCToolCall) (ToolOutcome, error) {
	return func(ctx context.Context, call HCToolCall) (ToolOutcome, error) {
		out, isErr := fn(ctx, call)
		return ToolOutcome{Output: out, IsError: isErr}, nil
	}
}

func testSpec() *AgentSpec {
	return &AgentSpec{
		Identity:   AgentIdentity{DisplayName: "T", SoulMD: "你是测试 Agent。"},
		Model:      AgentModelConfig{Route: "route:default-chat"},
		Memory:     AgentMemoryConfig{Enabled: true, WindowTurns: 2, AutoCompact: true},
		Knowledge:  AgentKnowledgeConfig{SourceIDs: []string{"ks1"}, TopK: 3},
		Guardrails: AgentGuardrails{DefaultPermissionMode: "default", Budget: AgentBudget{MaxSteps: 6}},
	}
}

// 核心循环：模型给 tool_calls → 执行 → 回填 tool 消息 → 模型给最终答案。
func TestHarnessToolLoopAndObservability(t *testing.T) {
	model := &fakeModel{results: []HarnessModelResult{
		{Text: "", ToolCalls: []HCToolCall{{ID: "c1", Name: "knowledge.search", Arguments: `{"q":"住宿"}`}}, Tokens: 10},
		{Text: "一线城市 550 元/晚。", Tokens: 8},
	}}
	var seen []string
	h, events := newTestHarness(testSpec(), model, okTool(func(_ context.Context, call HCToolCall) (string, bool) {
		seen = append(seen, call.Name+"|"+call.Arguments)
		return "### 差旅制度\n一线城市 550 元/晚。", false
	}))
	st := NewHarnessState("sys", "出差住宿标准？", time.Unix(0, 0))
	out := h.Run(context.Background(), st, nil)
	if out.Status != "succeeded" || !strings.Contains(out.Text, "550") {
		t.Fatalf("应成功收敛: %+v", out)
	}
	if len(seen) != 1 || seen[0] != "knowledge.search|"+`{"q":"住宿"}` {
		t.Fatalf("工具调用入参被改写: %v", seen)
	}
	// 消息栈必须是 system,user,assistant(tool_calls),tool，且 tool 带 tool_call_id（否则后续调用 400）。
	if len(st.Messages) != 4 {
		t.Fatalf("消息栈长度异常: %d %+v", len(st.Messages), st.Messages)
	}
	if st.Messages[2].Role != "assistant" || len(st.Messages[2].ToolCalls) != 1 {
		t.Fatalf("缺少 assistant(tool_calls): %+v", st.Messages[2])
	}
	if st.Messages[3].Role != "tool" || st.Messages[3].ToolCallID != "c1" {
		t.Fatalf("tool 消息必须带 tool_call_id: %+v", st.Messages[3])
	}
	if st.Tokens != 18 || st.ToolCalls != 1 || st.Step != 2 {
		t.Fatalf("预算计数错误: %+v", st)
	}
	joined := strings.Join(*events, ",")
	if !strings.Contains(joined, "run.tool.call") || !strings.Contains(joined, "run.agent.done") {
		t.Fatalf("事件缺失: %s", joined)
	}
}

// sys:ask_user 挂起 → 用户作答 → 回填为工具观察并续跑（不重跑前面的调用）。
func TestHarnessAskUserPauseAndResume(t *testing.T) {
	model := &fakeModel{results: []HarnessModelResult{
		{ToolCalls: []HCToolCall{{ID: "c9", Name: AskUserTool,
			Arguments: `{"questions":[{"question":"要查哪条产线？","options":["真空","低温"]}]}`}}},
		{Text: "真空系统 2026-11-20 有 3 条告警。"},
	}}
	toolCalls := 0
	h, _ := newTestHarness(testSpec(), model, okTool(func(context.Context, HCToolCall) (string, bool) {
		toolCalls++
		return "ok", false
	}))
	st := NewHarnessState("sys", "查告警", time.Unix(0, 0))
	out := h.Run(context.Background(), st, nil)
	if out.Status != "paused" || st.Pending == nil || st.Pending.Kind != InteractionAskUser {
		t.Fatalf("应挂起 ask_user: %+v pending=%+v", out, st.Pending)
	}
	if st.Pending.TaskID != "ask-c9" || len(st.Pending.Buttons) != 2 {
		t.Fatalf("卡片结构异常: %+v", st.Pending)
	}
	if toolCalls != 0 {
		t.Fatalf("挂起时不得执行工具")
	}

	// 恢复：按钮值带 "answer:" 前缀，回填给模型前必须剥掉。
	out = h.Run(context.Background(), st, &ResumeDecision{TaskID: "ask-c9", Value: "answer:真空"})
	if out.Status != "succeeded" || !strings.Contains(out.Text, "真空系统") {
		t.Fatalf("恢复后应成功: %+v", out)
	}
	found := false
	for _, m := range st.Messages {
		if m.Role == "tool" && m.ToolCallID == "c9" && m.Content == "真空" {
			found = true
		}
	}
	if !found {
		t.Fatalf("答案未作为 tool 观察回填（answer: 前缀未剥离）: %+v", st.Messages)
	}
}

// PreToolUse 要求审批 → 挂起 → approve 才执行；deny 不执行且模型能收到拒绝理由。
func TestHarnessApprovalGate(t *testing.T) {
	spec := testSpec()
	spec.Guardrails.ApprovalRules = []ApprovalRule{{ToolPattern: "memory.*", Action: "require_approval"}}

	newRun := func() (*Harness, *HarnessState, *int) {
		model := &fakeModel{results: []HarnessModelResult{
			{ToolCalls: []HCToolCall{{ID: "c2", Name: "memory.remember", Arguments: `{"fact":"喜欢表格"}`}}},
			{Text: "已记住你的偏好。"},
		}}
		calls := 0
		h, _ := newTestHarness(spec, model, okTool(func(context.Context, HCToolCall) (string, bool) {
			calls++
			return "已记住", false
		}))
		h.Hooks = &agentHooksForTest{mode: "default", rules: spec.Guardrails.ApprovalRules}
		return h, NewHarnessState("sys", "记住我的偏好", time.Unix(0, 0)), &calls
	}

	h, st, calls := newRun()
	out := h.Run(context.Background(), st, nil)
	if out.Status != "paused" || st.Pending == nil || st.Pending.Kind != InteractionApproval {
		t.Fatalf("default 模式写工具应挂起审批: %+v", out)
	}
	if *calls != 0 {
		t.Fatal("审批前绝不能执行工具")
	}
	out = h.Run(context.Background(), st, &ResumeDecision{TaskID: "appr-c2", Value: "approve"})
	if out.Status != "succeeded" || *calls != 1 {
		t.Fatalf("批准后应执行一次: %+v calls=%d", out, *calls)
	}

	// 拒绝路径：不执行，且把拒绝理由回填给模型。
	h2, st2, calls2 := newRun()
	if out := h2.Run(context.Background(), st2, nil); out.Status != "paused" {
		t.Fatal("应挂起")
	}
	out = h2.Run(context.Background(), st2, &ResumeDecision{TaskID: "appr-c2", Value: "deny"})
	if out.Status != "succeeded" || *calls2 != 0 {
		t.Fatalf("拒绝后不得执行: %+v calls=%d", out, *calls2)
	}
	last := st2.Messages[len(st2.Messages)-1]
	if last.Role != "tool" || !strings.Contains(last.Content, "拒绝") {
		t.Fatalf("拒绝理由未回填: %+v", last)
	}
}

// 单轮多个 tool_calls：第 1 个挂起审批 → 恢复后自动执行第 2 个，每个调用都有且只有一条配对 tool 消息。
// 缺了这条保证，下一次模型调用会被 OpenAI 兼容接口判 400。
func TestHarnessMultiToolCallsPauseAndResume(t *testing.T) {
	model := &fakeModel{results: []HarnessModelResult{
		{ToolCalls: []HCToolCall{
			{ID: "c1", Name: "memory.remember", Arguments: `{"fact":"偏好表格"}`},
			{ID: "c2", Name: "now"},
			{ID: "c3", Name: "now"},
		}},
		{Text: "已记住并确认时间。"},
	}}
	var executed []string
	h, _ := newTestHarness(testSpec(), model, okTool(func(_ context.Context, call HCToolCall) (string, bool) {
		executed = append(executed, call.ID)
		return "ok", false
	}))
	h.Hooks = &agentHooksForTest{mode: "default",
		rules: []ApprovalRule{{ToolPattern: "memory.*", Action: "require_approval"}}}
	st := NewHarnessState("sys", "记住并报时", time.Unix(0, 0))

	if out := h.Run(context.Background(), st, nil); out.Status != "paused" {
		t.Fatalf("第一个写工具应挂起: %+v", out)
	}
	if len(st.Pending.RemainingCalls) != 2 || st.Pending.RemainingCalls[0].ID != "c2" {
		t.Fatalf("剩余调用必须随挂起入栈: %+v", st.Pending.RemainingCalls)
	}
	if len(executed) != 0 {
		t.Fatalf("挂起前不得执行任何调用: %v", executed)
	}
	out := h.Run(context.Background(), st, &ResumeDecision{TaskID: "appr-c1", Value: "approve"})
	if out.Status != "succeeded" {
		t.Fatalf("恢复后应成功: %+v", out)
	}
	if strings.Join(executed, ",") != "c1,c2,c3" {
		t.Fatalf("同批剩余调用未按序执行: %v", executed)
	}
	// 配对完整性：assistant(tool_calls) 里的每个 id 必须恰好有一条 tool 消息。
	paired := map[string]int{}
	for _, m := range st.Messages {
		if m.Role == "tool" {
			paired[m.ToolCallID]++
		}
	}
	for _, id := range []string{"c1", "c2", "c3"} {
		if paired[id] != 1 {
			t.Fatalf("tool_call %s 配对数量错误: %+v", id, paired)
		}
	}
}

// 人工审批等待不得计入运行耗时预算：挂起 12h 后恢复不能被 MaxElapsedMS 误杀。
func TestHarnessActiveElapsedExcludesPauseWait(t *testing.T) {
	spec := testSpec()
	spec.Guardrails.Budget = AgentBudget{MaxSteps: 6, MaxElapsedMS: 1000}
	model := &fakeModel{results: []HarnessModelResult{
		{ToolCalls: []HCToolCall{{ID: "c1", Name: "memory.remember"}}},
		{Text: "完成"},
	}}
	h, _ := newTestHarness(spec, model, okTool(func(context.Context, HCToolCall) (string, bool) {
		return "已记住", false
	}))
	nowMS := int64(1_700_000_000_000)
	h.Now = func() time.Time { return time.UnixMilli(nowMS) }
	h.Hooks = &agentHooksForTest{mode: "default",
		rules: []ApprovalRule{{ToolPattern: "memory.*", Action: "require_approval"}}}
	st := NewHarnessState("sys", "记住", h.Now())

	if out := h.Run(context.Background(), st, nil); out.Status != "paused" {
		t.Fatalf("应挂起: %+v", out)
	}
	if st.ActiveElapsedMS != 0 {
		t.Fatalf("暂停时活跃耗时应为 0，实际 %d", st.ActiveElapsedMS)
	}
	// 模拟人工 12 小时后才点批准。
	nowMS += 12 * 3600 * 1000
	out := h.Run(context.Background(), st, &ResumeDecision{TaskID: "appr-c1", Value: "approve"})
	if out.Status != "succeeded" {
		t.Fatalf("挂起等待不应计入运行耗时（被 SB-RUN-1002 误杀）: %+v elapsed=%d", out, st.ActiveElapsedMS)
	}
}

// 工具调用被长度上限截断：整批作废、一个都不执行，并把截断原因回填给模型重发。
func TestHarnessTruncatedToolCallsNotExecuted(t *testing.T) {
	model := &fakeModel{results: []HarnessModelResult{
		{Truncated: true, ToolCalls: []HCToolCall{
			{ID: "c1", Name: "now", Arguments: "{\"a\":"},
			{ID: "c2", Name: "knowl"},
		}},
		{Text: "已用更短参数重试成功。"},
	}}
	executed := 0
	h, events := newTestHarness(testSpec(), model, okTool(func(context.Context, HCToolCall) (string, bool) {
		executed++
		return "", false
	}))
	st := NewHarnessState("sys", "查", time.Unix(0, 0))
	out := h.Run(context.Background(), st, nil)
	if out.Status != "succeeded" || executed != 0 {
		t.Fatalf("截断的工具调用一个都不能执行: status=%+v executed=%d", out, executed)
	}
	toolMsgs := 0
	for _, m := range st.Messages {
		if m.Role == "tool" {
			toolMsgs++
			if !strings.Contains(m.Content, "长度上限") {
				t.Fatalf("截断原因未回填: %+v", m)
			}
		}
	}
	if toolMsgs != 2 {
		t.Fatalf("整批调用都要有配对回填，实际 %d", toolMsgs)
	}
	if !strings.Contains(strings.Join(*events, ","), "run.agent.truncated") {
		t.Fatalf("缺少 run.agent.truncated 事件: %v", *events)
	}
}

// 纯文本截断：run 仍成功，但状态里必须留下 truncated 标记（终态卡片据此披露）。
func TestHarnessTruncatedTextMarked(t *testing.T) {
	model := &fakeModel{results: []HarnessModelResult{{Text: "半截答案", Truncated: true}}}
	h, _ := newTestHarness(testSpec(), model, okTool(func(context.Context, HCToolCall) (string, bool) {
		return "", false
	}))
	st := NewHarnessState("sys", "长文", time.Unix(0, 0))
	out := h.Run(context.Background(), st, nil)
	if out.Status != "succeeded" || !st.Truncated {
		t.Fatalf("纯文本截断必须落标记: %+v truncated=%v", out, st.Truncated)
	}
}

// 每会话 × 工具级熔断：上游故障三次后熔断，第四次直接短路不再打下游；其它工具不受影响。
func TestHarnessToolFailureCircuitBreakerPerSession(t *testing.T) {
	model := &fakeModel{results: []HarnessModelResult{
		{ToolCalls: []HCToolCall{{ID: "c1", Name: "knowledge.search"}}},
		{ToolCalls: []HCToolCall{{ID: "c2", Name: "knowledge.search"}}},
		{ToolCalls: []HCToolCall{{ID: "c3", Name: "knowledge.search"}}},
		{ToolCalls: []HCToolCall{{ID: "c4", Name: "knowledge.search"}}},
		{ToolCalls: []HCToolCall{{ID: "c5", Name: "knowledge.search"}, {ID: "c6", Name: "now"}}},
		{Text: "已用可用信息作答。"},
	}}
	calls := 0
	nowCalls := 0
	h, events := newTestHarness(testSpec(), model, func(_ context.Context, call HCToolCall) (ToolOutcome, error) {
		if call.Name == "now" {
			nowCalls++
			return ToolOutcome{Output: "2026-11-22T00:00:00Z"}, nil
		}
		calls++
		return ToolOutcome{Kind: ToolErrTransient}, nil
	})
	st := NewHarnessState("sys", "查", time.Unix(0, 0))
	out := h.Run(context.Background(), st, nil)
	if out.Status != "succeeded" {
		t.Fatalf("降级后应交由模型决策并收敛: %+v", out)
	}
	if calls != 3 {
		t.Fatalf("达上限后必须短路（下游只应被调用 3 次），实际 %d", calls)
	}
	if !st.Degraded || st.ToolFailures["knowledge.search"] != 3 {
		t.Fatalf("降级/故障计数未落状态: degraded=%v failures=%+v", st.Degraded, st.ToolFailures)
	}
	tools := toolMessageContents(st)
	if !strings.Contains(tools[0], "retries = 1/3") || !strings.Contains(tools[1], "retries = 2/3") {
		t.Fatalf("前两次应回填 retries 提示: %v", tools)
	}
	if !strings.Contains(tools[2], "重试次数已达到限制") || !strings.Contains(tools[3], "重试次数已达到限制") {
		t.Fatalf("第 3 次起应回填熔断文案: %v", tools)
	}
	if nowCalls != 1 {
		t.Fatalf("其它工具不受熔断影响: %d", nowCalls)
	}
	if !strings.Contains(strings.Join(*events, ","), "run.tool.circuit_open") {
		t.Fatalf("缺少熔断事件: %v", *events)
	}
}

func toolMessageContents(st *HarnessState) []string {
	out := make([]string, 0, 8)
	for _, m := range st.Messages {
		if m.Role == "tool" {
			out = append(out, m.Content)
		}
	}
	return out
}

// agentHooksForTest 只实现 PreToolUse 的规则部分（runtime 的完整实现见 services/runtime/app/hooks.go）。
type agentHooksForTest struct {
	mode  string
	rules []ApprovalRule
}

func (h *agentHooksForTest) BeforeRun(context.Context, *HarnessState) error   { return nil }
func (h *agentHooksForTest) BeforeModel(context.Context, *HarnessState) error { return nil }
func (h *agentHooksForTest) PreToolUse(_ context.Context, call HCToolCall) HookDecision {
	for _, r := range h.rules {
		if strings.HasPrefix(call.Name, strings.TrimSuffix(r.ToolPattern, "*")) {
			return HookDecision{Decision: r.Action, Reason: "规则命中"}
		}
	}
	return HookDecision{Decision: HookAllow}
}
func (h *agentHooksForTest) PostToolUse(_ context.Context, _ HCToolCall, out string, _ bool) string {
	return out
}
func (h *agentHooksForTest) OnStop(context.Context, *HarnessState) HookDecision {
	return HookDecision{Decision: HookAllow}
}

// todo_write 由 harness 自己消化：更新计划、发事件，不落到工具层。
func TestHarnessTodoWrite(t *testing.T) {
	model := &fakeModel{results: []HarnessModelResult{
		{ToolCalls: []HCToolCall{{ID: "t1", Name: BuiltinTodoWrite,
			Arguments: `{"items":[{"content":"查日志","status":"in_progress"},{"content":"定位根因"}]}`}}},
		{Text: "完成"},
	}}
	executed := 0
	h, _ := newTestHarness(testSpec(), model, okTool(func(context.Context, HCToolCall) (string, bool) {
		executed++
		return "", false
	}))
	st := NewHarnessState("sys", "排查", time.Unix(0, 0))
	if out := h.Run(context.Background(), st, nil); out.Status != "succeeded" {
		t.Fatalf("应成功: %+v", out)
	}
	if executed != 0 {
		t.Fatal("todo_write 不应落到工具执行器")
	}
	if len(st.Todo) != 2 || st.Todo[0].ID != "t1" || st.Todo[1].Status != "pending" {
		t.Fatalf("计划项归一化错误: %+v", st.Todo)
	}
}

// 预算硬熔断：步数用完必须失败（不能无限循环烧钱）。
func TestHarnessBudgetStops(t *testing.T) {
	spec := testSpec()
	spec.Guardrails.Budget = AgentBudget{MaxSteps: 2}
	model := &fakeModel{results: []HarnessModelResult{
		{ToolCalls: []HCToolCall{{ID: "c1", Name: "now"}}},
		{ToolCalls: []HCToolCall{{ID: "c2", Name: "now"}}},
		{ToolCalls: []HCToolCall{{ID: "c3", Name: "now"}}},
	}}
	h, _ := newTestHarness(spec, model, okTool(func(context.Context, HCToolCall) (string, bool) {
		return "2026-11-21T00:00:00Z", false
	}))
	out := h.Run(context.Background(), NewHarnessState("sys", "循环", time.Unix(0, 0)), nil)
	if out.Status != "failed" || out.ErrorCode != "SB-RUN-1002" {
		t.Fatalf("步数超限必须 SB-RUN-1002: %+v", out)
	}
}

// 编排级故障（Tool 返回 error）仍然是 fail-closed 的硬失败，不会被熔断吞掉。
func TestHarnessToolOrchestrationErrorFails(t *testing.T) {
	model := &fakeModel{results: []HarnessModelResult{
		{ToolCalls: []HCToolCall{{ID: "c1", Name: "knowledge.search"}}},
	}}
	h, _ := newTestHarness(testSpec(), model, func(context.Context, HCToolCall) (ToolOutcome, error) {
		return ToolOutcome{}, errors.New("执行器崩溃")
	})
	out := h.Run(context.Background(), NewHarnessState("sys", "查", time.Unix(0, 0)), nil)
	if out.Status != "failed" || out.ErrorCode != "SB-RUN-1004" {
		t.Fatalf("编排级故障必须 SB-RUN-1004: %+v", out)
	}
}

// OnStop 打回：工具报错且回答过短 → 重试一次；第二次仍短则放行（不无限打回）。
func TestHarnessOnStopRetryOnce(t *testing.T) {
	model := &fakeModel{results: []HarnessModelResult{
		{ToolCalls: []HCToolCall{{ID: "c1", Name: "knowledge.search"}}},
		{Text: "不知道"},
		{Text: "很抱歉，我尝试检索但没有拿到证据；建议你换一个关键词或直接查看制度文档。"},
	}}
	h, _ := newTestHarness(testSpec(), model, okTool(func(context.Context, HCToolCall) (string, bool) {
		return "检索失败", true
	}))
	h.Hooks = &retryHooks{}
	st := NewHarnessState("sys", "查", time.Unix(0, 0))
	out := h.Run(context.Background(), st, nil)
	if out.Status != "succeeded" || st.OnStopRetries != 1 {
		t.Fatalf("应重试一次后成功: %+v retries=%d", out, st.OnStopRetries)
	}
	if !strings.Contains(out.Text, "抱歉") {
		t.Fatalf("应返回第二版回答: %q", out.Text)
	}
}

type retryHooks struct{ agentHooksForTest }

func (retryHooks) OnStop(_ context.Context, st *HarnessState) HookDecision {
	for i := len(st.Messages) - 1; i >= 0; i-- {
		if st.Messages[i].Role == "tool" {
			if strings.HasPrefix(st.Messages[i].Content, "工具返回错误：") && len([]rune(st.FinalText)) < 20 {
				return HookDecision{Decision: HookRetry, Reason: "回答过短"}
			}
			break
		}
	}
	return HookDecision{Decision: HookAllow}
}

// SplitHistory 绝不能把 assistant(tool_calls) 与它的 tool 结果拆散。
func TestSplitHistoryKeepsToolPairs(t *testing.T) {
	msgs := []HCMessage{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "u1"},
		{Role: "assistant", ToolCalls: []HCToolCall{{ID: "c1", Name: "now"}}},
		{Role: "tool", ToolCallID: "c1", Content: "t1"},
		{Role: "assistant", Content: "a1"},
		{Role: "user", Content: "u2"},
		{Role: "assistant", ToolCalls: []HCToolCall{{ID: "c2", Name: "now"}}},
		{Role: "tool", ToolCallID: "c2", Content: "t2"},
	}
	sys, old, recent := SplitHistory(msgs, 1)
	if len(sys) != 1 || sys[0].Role != "system" {
		t.Fatalf("system 必须单独保留: %+v", sys)
	}
	if len(old) != 4 {
		t.Fatalf("旧历史必须整轮切走: %+v", old)
	}
	// 配对完整性：旧历史里 assistant(tool_calls) 后面必须紧跟同一个 tool。
	for i, m := range old {
		if len(m.ToolCalls) == 0 {
			continue
		}
		if i+1 >= len(old) || old[i+1].Role != "tool" || old[i+1].ToolCallID != m.ToolCalls[0].ID {
			t.Fatalf("切点拆散了 tool 配对: %+v", old)
		}
	}
	if len(recent) != 3 || recent[0].Content != "u2" {
		t.Fatalf("最近一轮应以 user 开头: %+v", recent)
	}
	// 极端：keepTurns 大于实际轮数 → 不压缩任何东西。
	if _, old2, recent2 := SplitHistory(msgs, 9); len(old2) != 0 || len(recent2) != 7 {
		t.Fatalf("轮数不足时不应压缩: old=%d recent=%d", len(old2), len(recent2))
	}
}

func TestEstimateTokensAndTruncate(t *testing.T) {
	if n := EstimateTokens([]HCMessage{{Role: "user", Content: strings.Repeat("中", 100)}}); n < 100 {
		t.Fatalf("中文估算偏低: %d", n)
	}
	long := strings.Repeat("x", 50000)
	got := TruncateToolOutput(long, 1000)
	if len([]rune(got)) > 1100 || !strings.Contains(got, "已截断") {
		t.Fatalf("截断未生效: runes=%d", len([]rune(got)))
	}
	if strings.Contains(got, "完整内容见工具审计记录") {
		t.Fatal("截断提示不得承诺审计里没有的正文")
	}
	if TruncateToolOutput("short", 1000) != "short" {
		t.Fatal("短输出不应改动")
	}
}

// 状态必须可 JSON 往返（进 checkpoint 的前提）；新增的熔断/截断/耗时字段一个都不能丢。
func TestHarnessStateRoundTrip(t *testing.T) {
	st := NewHarnessState("sys", "q", time.Unix(0, 0))
	st.Todo = []TodoItem{{ID: "t1", Content: "x", Status: "pending"}}
	st.Pending = &HarnessPending{Kind: InteractionAskUser, TaskID: "ask-1",
		ToolCall: HCToolCall{ID: "1", Name: AskUserTool}, Questions: []AskQuestion{{Question: "q"}},
		RemainingCalls: []HCToolCall{{ID: "2", Name: "now"}}}
	st.ToolFailures = map[string]int{"knowledge.search": 2}
	st.Degraded, st.Truncated, st.ActiveElapsedMS = true, true, 1234
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	var back HarnessState
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if back.Pending == nil || back.Pending.Kind != InteractionAskUser || len(back.Todo) != 1 {
		t.Fatalf("往返丢字段: %+v", back)
	}
	if len(back.Pending.RemainingCalls) != 1 || back.ToolFailures["knowledge.search"] != 2 {
		t.Fatalf("挂起剩余调用 / 故障计数未往返: %+v", back)
	}
	if !back.Degraded || !back.Truncated || back.ActiveElapsedMS != 1234 {
		t.Fatalf("降级/截断/活跃耗时未往返: %+v", back)
	}
}

// sys:ask_user 单题候选上限：模型可能吐十几个选项，卡片会被按钮挤爆。
// 上限 4（与 claude-code 对齐），且 Questions 与 Buttons 必须同时被截断——
// 只截按钮会让「卡片上只有 4 个」和「payload 里 12 个」不一致。
func TestHarnessAskUserCapsOptions(t *testing.T) {
	model := &fakeModel{results: []HarnessModelResult{
		{ToolCalls: []HCToolCall{{ID: "c7", Name: AskUserTool,
			Arguments: `{"questions":[{"question":"选哪条产线？","options":["a","b","c","d","e","f"]}]}`}}},
	}}
	h, _ := newTestHarness(testSpec(), model, okTool(func(context.Context, HCToolCall) (string, bool) { return "ok", false }))
	st := NewHarnessState("sys", "问一句", time.Unix(0, 0))
	if out := h.Run(context.Background(), st, nil); out.Status != "paused" || st.Pending == nil {
		t.Fatalf("应挂起: %+v", out)
	}
	if got := len(st.Pending.Buttons); got != maxAskOptions {
		t.Fatalf("按钮数应为 %d，实际 %d", maxAskOptions, got)
	}
	if got := len(st.Pending.Questions[0].Options); got != maxAskOptions {
		t.Fatalf("payload 选项数应为 %d，实际 %d", maxAskOptions, got)
	}
}

// ArgsBrief 要把工具参数压成一句可显示摘要，但**不能**把凭据带进事件流。
func TestArgsBrief(t *testing.T) {
	cases := map[string]string{
		`{"command":"ls -1 && pwd"}`:                             "ls -1 && pwd",
		`{"path":"/workspace/a.txt","content":"越来越长的"}`:          "/workspace/a.txt",
		`{"query":"产线 告警"}`:                                      "产线 告警",
		`{"command":"curl -H \"Authorization: Bearer abc\" x"}`:  "", // 凭据 → 整条丢弃
		`{"api_key":"sk-123456"}`:                                "",
		`{"command":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`: "", // 长无空格串
		`not-json`: "",
		`{}`:       "",
	}
	for in, want := range cases {
		if got := ArgsBrief(in); got != want {
			t.Fatalf("ArgsBrief(%s) = %q, want %q", in, got, want)
		}
	}
}
