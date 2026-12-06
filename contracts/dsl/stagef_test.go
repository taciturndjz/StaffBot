package dsl

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// 纠偏注入的铁律：绝不插在 assistant(tool_calls) 与对应 tool 消息之间。
// 一旦拆散，OpenAI 兼容接口直接 400（不是「效果差一点」，是整轮跑不起来）。
func TestHarnessSteeringInjectedAfterToolBatchPreservesPairs(t *testing.T) {
	model := &fakeModel{results: []HarnessModelResult{
		{ToolCalls: []HCToolCall{
			{ID: "a", Name: "demo.read", Arguments: `{}`},
			{ID: "b", Name: "demo.read", Arguments: `{}`},
		}},
		{Text: "按纠偏改完了。"},
	}}
	h, _ := newTestHarness(testSpec(), model, okTool(func(context.Context, HCToolCall) (string, bool) {
		return "read-ok", false
	}))
	// 第 1 次 Pull 发生在第一轮模型调用之前（此时队列还空），第 2 次在工具批之后。
	pulls := 0
	h.PullSteering = func(context.Context) []string {
		pulls++
		if pulls == 2 {
			return []string{"改成用表格输出"}
		}
		return nil
	}
	st := NewHarnessState("sys", "读两个文件", time.Unix(0, 0))
	out := h.Run(context.Background(), st, nil)
	if out.Status != "succeeded" {
		t.Fatalf("应成功: %s %s", out.Status, out.Error)
	}
	// 逐条走对话，任何 assistant(tool_calls) 之后必须紧跟它声明的每个 tool 结果。
	assertPairsIntact(t, st.Messages)
	// 纠偏必须出现在两条 tool 结果**之后**。
	steerAt, lastToolAt := -1, -1
	for i, m := range st.Messages {
		if m.Role == "tool" {
			lastToolAt = i
		}
		if m.Role == "user" && strings.Contains(m.Content, "改成用表格输出") {
			steerAt = i
		}
	}
	if steerAt < 0 {
		t.Fatal("纠偏消息没有注入进对话")
	}
	if steerAt < lastToolAt {
		t.Fatalf("纠偏插进了工具批中间（steer=%d lastTool=%d）", steerAt, lastToolAt)
	}
	if !strings.HasPrefix(st.Messages[steerAt].Content, steeringPrefix) {
		t.Fatalf("纠偏必须带前缀标记: %q", st.Messages[steerAt].Content)
	}
}

// 模型给出纯文本、准备收口时队列刚到新纠偏：不结束 run，保留这段回答并多跑一轮。
// 否则用户刚说的话会一直躺在队列里直到 TTL（用户视角：说了没用）。
func TestHarnessSteeringAtStopTriggersExtraTurn(t *testing.T) {
	model := &fakeModel{results: []HarnessModelResult{
		{Text: "初版答案。"},
		{Text: "按补充重写的答案。"},
	}}
	h, events := newTestHarness(testSpec(), model, okTool(func(context.Context, HCToolCall) (string, bool) {
		return "", false
	}))
	pulls := 0
	h.PullSteering = func(context.Context) []string {
		pulls++
		if pulls == 2 { // 第二次拉取发生在 before_stop 之前
			return []string{"还要加一段风险说明"}
		}
		return nil
	}
	st := NewHarnessState("sys", "写个方案", time.Unix(0, 0))
	out := h.Run(context.Background(), st, nil)
	if out.Status != "succeeded" {
		t.Fatalf("应成功: %s %s", out.Status, out.Error)
	}
	if len(model.calls) != 2 {
		t.Fatalf("应多跑一轮（实际模型调用 %d 次）", len(model.calls))
	}
	if out.Text != "按补充重写的答案。" {
		t.Fatalf("终态应是重写后的答案，得到 %q", out.Text)
	}
	// 初版答案必须留在对话里（否则模型下一轮看不到自己说过什么，会重复回答）。
	found := false
	for _, m := range st.Messages {
		if m.Role == "assistant" && strings.Contains(m.Content, "初版答案") {
			found = true
		}
	}
	if !found {
		t.Fatal("收口前的 assistant 文本必须保留进对话")
	}
	// 事件要对得上（含 at=before_stop 标记，便于前端区分注入时机）。
	saw := 0
	for _, typ := range *events {
		if typ == "run.agent.steered" {
			saw++
		}
	}
	if saw != 1 {
		t.Fatalf("应发 1 次 run.agent.steered，实际 %d", saw)
	}
}

// 队列空时不得凭空多跑一轮（否则每个 run 都多烧一次 token）。
func TestHarnessNoSteeringNoExtraTurn(t *testing.T) {
	model := &fakeModel{results: []HarnessModelResult{{Text: "直接答完。"}}}
	h, _ := newTestHarness(testSpec(), model, okTool(func(context.Context, HCToolCall) (string, bool) {
		return "", false
	}))
	h.PullSteering = func(context.Context) []string { return []string{"   "} } // 全空白视同没消息
	st := NewHarnessState("sys", "问一句", time.Unix(0, 0))
	out := h.Run(context.Background(), st, nil)
	if out.Status != "succeeded" || len(model.calls) != 1 {
		t.Fatalf("不该多跑: status=%s calls=%d", out.Status, len(model.calls))
	}
}

// assertPairsIntact 校验 assistant(tool_calls) 之后紧跟同批每个 call 的 tool 消息。
func assertPairsIntact(t *testing.T, msgs []HCMessage) {
	t.Helper()
	for i := 0; i < len(msgs); i++ {
		m := msgs[i]
		if m.Role != "assistant" || len(m.ToolCalls) == 0 {
			continue
		}
		next := i + 1
		for _, call := range m.ToolCalls {
			if next >= len(msgs) {
				t.Fatalf("assistant(tool_calls) 后缺少 tool 消息: %s", call.ID)
			}
			if msgs[next].Role != "tool" {
				t.Fatalf("配对被拆散：%s 的 tool 消息位置被 %s 占据", call.ID, msgs[next].Role)
			}
			if msgs[next].ToolCallID != call.ID {
				t.Fatalf("tool 消息 id 不匹配：期望 %s 得到 %s", call.ID, msgs[next].ToolCallID)
			}
			next++
		}
	}
}

// ---------- sys:form_input ----------

func formArgs(t *testing.T, s FormSchema) string {
	t.Helper()
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func sampleForm() FormSchema {
	return FormSchema{Title: "发布信息", Description: "填完即发布", Fields: []FormField{
		{Name: "env", Label: "环境", Type: "select", Required: true, Options: []string{"测试", "生产"}},
		{Name: "note", Label: "备注", Type: "textarea"},
		{Name: "count", Label: "副本数", Type: "number", Required: true},
	}}
}

// 表单挂起 → 提交 → 续跑同批剩余调用（否则 assistant(tool_calls) 留孤儿）。
func TestHarnessFormInputPauseAndResumeWithRemainingCalls(t *testing.T) {
	model := &fakeModel{results: []HarnessModelResult{
		{ToolCalls: []HCToolCall{
			{ID: "f1", Name: FormInputTool, Arguments: formArgs(t, sampleForm())},
			{ID: "r1", Name: "demo.read", Arguments: `{}`},
		}},
		{Text: "已按表单参数处理。"},
	}}
	executed := []string{}
	h, events := newTestHarness(testSpec(), model, okTool(func(_ context.Context, call HCToolCall) (string, bool) {
		executed = append(executed, call.ID)
		return "read-ok", false
	}))
	st := NewHarnessState("sys", "准备发布", time.Unix(0, 0))
	out := h.Run(context.Background(), st, nil)
	if out.Status != "paused" {
		t.Fatalf("应暂停等表单: %s %s", out.Status, out.Error)
	}
	if st.Pending == nil || st.Pending.Kind != InteractionForm {
		t.Fatalf("挂起类型应为 form_input: %+v", st.Pending)
	}
	if len(st.Pending.RemainingCalls) != 1 || st.Pending.RemainingCalls[0].ID != "r1" {
		t.Fatalf("同批剩余调用必须一起挂起: %+v", st.Pending.RemainingCalls)
	}
	if len(executed) != 0 {
		t.Fatalf("挂起前不该执行同批后续调用: %v", executed)
	}

	// 提交合法表单 → 续跑。
	taskID := st.Pending.TaskID
	answer := `{"env":"生产","note":"灰度先上 1 台","count":3}`
	out = h.Run(context.Background(), st, &ResumeDecision{TaskID: taskID, Value: answer})
	if out.Status != "succeeded" {
		t.Fatalf("续跑应成功: %s %s", out.Status, out.Error)
	}
	if len(executed) != 1 || executed[0] != "r1" {
		t.Fatalf("剩余调用必须被补跑: %v", executed)
	}
	assertPairsIntact(t, st.Messages)
	// 回填给模型的是「键: 值」清单，不是原始 JSON。
	var toolMsg string
	for _, m := range st.Messages {
		if m.Role == "tool" && m.ToolCallID == "f1" {
			toolMsg = m.Content
		}
	}
	if !strings.Contains(toolMsg, "环境: 生产") || !strings.Contains(toolMsg, "副本数: 3") {
		t.Fatalf("表单回填应是清晰清单: %q", toolMsg)
	}
	sawPause := false
	for _, typ := range *events {
		if typ == "run.approval.required" {
			sawPause = true
		}
	}
	if !sawPause {
		t.Fatal("挂起时必须发 run.approval.required（IM/控制台靠它渲染卡片）")
	}
}

// Schema 非法 → 回填业务错误让模型自愈，绝不推残缺卡片给用户。
func TestHarnessFormInputInvalidSchemaSelfHeals(t *testing.T) {
	bad := FormSchema{Title: "缺选项", Fields: []FormField{
		{Name: "env", Label: "环境", Type: "select"}, // 缺 options
	}}
	model := &fakeModel{results: []HarnessModelResult{
		{ToolCalls: []HCToolCall{{ID: "f0", Name: FormInputTool, Arguments: formArgs(t, bad)}}},
		{Text: "已改用直接提问。"},
	}}
	h, events := newTestHarness(testSpec(), model, okTool(func(context.Context, HCToolCall) (string, bool) {
		return "", false
	}))
	st := NewHarnessState("sys", "准备发布", time.Unix(0, 0))
	out := h.Run(context.Background(), st, nil)
	if out.Status != "succeeded" {
		t.Fatalf("非法 schema 不该终结 run: %s %s", out.Status, out.Error)
	}
	if st.Pending != nil {
		t.Fatal("非法 schema 不得挂起（否则用户拿到一张填不了的卡片）")
	}
	var msg string
	for _, m := range st.Messages {
		if m.Role == "tool" && m.ToolCallID == "f0" {
			msg = m.Content
		}
	}
	if !strings.Contains(msg, "options") {
		t.Fatalf("回填原因要点名缺什么: %q", msg)
	}
	for _, typ := range *events {
		if typ == "run.approval.required" {
			t.Fatal("非法 schema 绝不能发卡片事件")
		}
	}
}
