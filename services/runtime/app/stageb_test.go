package app

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"staffbot/contracts/dsl"
	"staffbot/services/runtime/domain"
)

// 系统提示词：静态前缀必须在动态内容之前（否则 Prompt Cache 永远不命中）。
func TestSystemPromptStaticPrefixOrder(t *testing.T) {
	svc := New(newFakeStore(), plainSpecDir(t), fakeLLM{}, nil, nil)
	svc.Now = func() time.Time { return time.UnixMilli(1763500000000) }
	spec := &dsl.AgentSpec{
		Identity:  dsl.AgentIdentity{DisplayName: "T", SoulMD: "你是固定角色。"},
		Model:     dsl.AgentModelConfig{Route: "route:default-chat"},
		Knowledge: dsl.AgentKnowledgeConfig{SourceIDs: []string{"ks1"}},
	}
	prompt, err := svc.agentSystemPrompt(context.Background(), &domain.Run{
		ID: "r1", TenantID: "t1", EmployeeID: "e1", ChatType: "p2p", PermissionMode: "default",
	}, spec, "问题", nil)
	if err != nil {
		t.Fatal(err)
	}
	idxSoul := strings.Index(prompt, "你是固定角色。")
	idxRules := strings.Index(prompt, "## 工作准则")
	idxSafety := strings.Index(prompt, "## 安全边界")
	idxEnv := strings.Index(prompt, "## 运行环境")
	if idxSoul != 0 || idxRules <= 0 || idxSafety <= idxRules || idxEnv <= idxSafety {
		t.Fatalf("顺序必须为 soul → 准则 → 安全边界 → 运行环境: %d/%d/%d/%d", idxSoul, idxRules, idxSafety, idxEnv)
	}
	// 时间精确到分钟（秒级抖动会让前缀缓存整段失效）。
	if !strings.Contains(prompt, "2025-11-18T21:06Z") {
		t.Fatalf("时间格式应为分钟级 UTC: %q", prompt)
	}
	// 注入隔离声明必须在静态前缀里（模型每轮都能看到）。
	if !strings.Contains(prompt, `trust=\"untrusted\"`) && !strings.Contains(prompt, `trust="untrusted"`) {
		t.Fatalf("缺 untrusted 数据边界声明: %q", prompt)
	}
}

// 模型瞬态重试：首个 delta 之前允许重试；已经流出去的文本绝不重放；鉴权错误不重试。
func TestAgentModelTransientRetryBeforeFirstDelta(t *testing.T) {
	attempts := 0
	res, err := callWithTransientRetry(context.Background(), func() (dsl.LLMResult, error) {
		attempts++
		if attempts < 2 {
			return dsl.LLMResult{}, errors.New("upstream 503 service unavailable")
		}
		return dsl.LLMResult{Text: "ok"}, nil
	}, func() bool { return true }, nil)
	if err != nil || res.Text != "ok" || attempts != 2 {
		t.Fatalf("首次瞬态应重试一次成功: attempts=%d err=%v", attempts, err)
	}

	// 已经有 delta → 不重试（否则用户会看到两段重复回答）。
	attempts = 0
	if _, err := callWithTransientRetry(context.Background(), func() (dsl.LLMResult, error) {
		attempts++
		return dsl.LLMResult{}, errors.New("upstream 503 service unavailable")
	}, func() bool { return false }, nil); err == nil || attempts != 1 {
		t.Fatalf("已有输出时不得重试: attempts=%d err=%v", attempts, err)
	}

	// 鉴权/参数错误不重试（重试只是再挨一次 403）。
	attempts = 0
	if _, err := callWithTransientRetry(context.Background(), func() (dsl.LLMResult, error) {
		attempts++
		return dsl.LLMResult{}, errors.New("401 unauthorized")
	}, func() bool { return true }, nil); err == nil || attempts != 1 {
		t.Fatalf("非瞬态错误不得重试: attempts=%d err=%v", attempts, err)
	}

	// 取消优先于重试：不许在用户点了停止后再打一次上游。
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	attempts = 0
	if _, err := callWithTransientRetry(ctx, func() (dsl.LLMResult, error) {
		attempts++
		return dsl.LLMResult{}, errors.New("503 unavailable")
	}, func() bool { return true }, nil); !errors.Is(err, context.Canceled) || attempts != 1 {
		t.Fatalf("已取消时应立刻返回 Canceled 且不重试: attempts=%d err=%v", attempts, err)
	}
}

// 工具事件必须带 args_hash（不落明文）与 decision（审计口径）。
func TestToolEventsIncludeArgsHashAndDecision(t *testing.T) {
	const args = `{"fact":"内网密码是 hunter2"}`
	model := newScriptedModel([]dsl.HarnessModelResult{
		{ToolCalls: []dsl.HCToolCall{{ID: "m1", Name: "memory.remember", Arguments: args}}},
		{Text: "已记住"},
	})
	store := newFakeStore()
	// fakeStore.AppendEvents 会回写 run.LastSeq，所以 run 必须先存在。
	store.runs["r-ev"] = &domain.Run{ID: "r-ev", TenantID: "t1", Status: domain.Running}
	svc := New(store, plainSpecDir(t), fakeLLM{}, nil, nil)
	sink := newEventSink(svc, &domain.Run{ID: "r-ev", TenantID: "t1"}, "", 0)

	h, _ := newHarnessForTest(&dsl.AgentSpec{
		Identity: dsl.AgentIdentity{DisplayName: "T", SoulMD: "x"},
		Memory:   dsl.AgentMemoryConfig{LongTermEnabled: true},
	}, model, okOutcome(func(context.Context, dsl.HCToolCall) (string, bool) { return "已记住", false }))
	h.Tools = []dsl.HarnessToolSchema{{Name: "memory.remember", Write: true,
		Schema: json.RawMessage(`{"type":"object","properties":{"fact":{"type":"string"}},"required":["fact"]}`)}}
	h.Emit = sink.emit

	st := dsl.NewHarnessState("sys", "记住", time.Unix(0, 0))
	if out := h.Run(context.Background(), st, nil); out.Status != "succeeded" {
		t.Fatalf("应成功: %+v", out)
	}
	events, err := store.ListEvents(context.Background(), "r-ev", 0)
	if err != nil {
		t.Fatal(err)
	}
	wantHash := dsl.ArgsHash(args)
	var sawCall, sawResult, sawPaused bool
	for _, e := range events {
		raw := string(e.Data)
		if strings.Contains(raw, "hunter2") {
			t.Fatalf("事件里绝不能出现明文参数: %s", raw)
		}
		switch e.Type {
		case "run.tool.call":
			sawCall = strings.Contains(raw, wantHash)
		case "run.tool.result":
			sawResult = strings.Contains(raw, wantHash) && strings.Contains(raw, `"decision":"allow"`)
		}
	}
	if !sawCall || !sawResult {
		t.Fatalf("tool 事件缺 args_hash/decision: call=%v result=%v", sawCall, sawResult)
	}
	_ = sawPaused
}

// 计划里还有 in_progress 就收口 → 打回一次（显式 max_retries: 0 时允许关掉）。
func TestOnStopRetriesWhenTodoInProgress(t *testing.T) {
	model := newScriptedModel([]dsl.HarnessModelResult{
		{ToolCalls: []dsl.HCToolCall{{ID: "t1", Name: dsl.BuiltinTodoWrite,
			Arguments: `{"items":[{"content":"查日志","status":"in_progress"}]}`}}},
		{Text: "做完了"},
		{Text: "其实还没做完：第二条日志还没查，先说明原因。"},
	})
	svc := New(newFakeStore(), plainSpecDir(t), fakeLLM{}, nil, nil)
	h, events := newHarnessForTest(testSpecRuntime(), model, okOutcome(func(context.Context, dsl.HCToolCall) (string, bool) {
		return "", false
	}))
	h.Hooks = &agentHooks{run: &domain.Run{ID: "r1", TenantID: "t1", ChatType: "p2p"}, spec: testSpecRuntime(),
		sink: newEventSink(svc, &domain.Run{ID: "r1", TenantID: "t1"}, "", 0)}
	st := dsl.NewHarnessState("sys", "排查", time.Unix(0, 0))
	out := h.Run(context.Background(), st, nil)
	if out.Status != "succeeded" || st.OnStopRetries != 1 {
		t.Fatalf("应打回一次: %+v retries=%d", out, st.OnStopRetries)
	}
	if !strings.Contains(out.Text, "还没做完") {
		t.Fatalf("应返回修正后的答案: %q", out.Text)
	}
	if !strings.Contains(strings.Join(*events, ","), "run.agent.on_stop_retry") {
		t.Fatalf("缺 on_stop_retry 事件: %v", *events)
	}

	// 显式 max_retries: 0 → 不打回（关闭也有留痕：事件不发生、状态不涨）。
	spec := testSpecRuntime()
	spec.Guardrails.Hooks = []dsl.HookSpec{{Event: dsl.HookOnStop, Handler: "builtin:verify", MaxRetries: 0}}
	h2, _ := newHarnessForTest(spec, newScriptedModel([]dsl.HarnessModelResult{
		{ToolCalls: []dsl.HCToolCall{{ID: "t2", Name: dsl.BuiltinTodoWrite,
			Arguments: `{"items":[{"content":"查日志","status":"in_progress"}]}`}}},
		{Text: "先这样"},
	}), okOutcome(func(context.Context, dsl.HCToolCall) (string, bool) { return "", false }))
	h2.Hooks = h.Hooks
	st2 := dsl.NewHarnessState("sys", "排查", time.Unix(0, 0))
	out2 := h2.Run(context.Background(), st2, nil)
	if out2.Status != "succeeded" || st2.OnStopRetries != 0 {
		t.Fatalf("max_retries=0 时不得打回: %+v retries=%d", out2, st2.OnStopRetries)
	}
}

// 运行时侧 L1 微压缩：预算超了但没得切整轮时，把旧 tool 正文压成占位并留痕。
func TestBeforeModelMicroCompactsShortHistory(t *testing.T) {
	store := newFakeStore()
	store.runs["r-micro"] = &domain.Run{ID: "r-micro", TenantID: "t1", Status: domain.Running}
	svc := New(store, plainSpecDir(t), fakeLLM{}, nil, nil)
	spec := testSpecRuntime()
	spec.Memory.AutoCompact = true
	spec.Memory.CompactThresholdTokens = 200
	sink := newEventSink(svc, &domain.Run{ID: "r-micro", TenantID: "t1"}, "", 0)
	h := &agentHooks{svc: svc, run: &domain.Run{ID: "r-micro", TenantID: "t1"}, spec: spec, sink: sink}

	long := strings.Repeat("日志", 2000)
	st := dsl.NewHarnessState("sys", "查", time.Unix(0, 0))
	for i, id := range []string{"c1", "c2", "c3", "c4", "c5"} {
		st.Messages = append(st.Messages,
			dsl.HCMessage{Role: "assistant", ToolCalls: []dsl.HCToolCall{{ID: id, Name: "now"}}},
			dsl.HCMessage{Role: "tool", ToolCallID: id, Content: long})
		_ = i
	}
	before := dsl.EstimateTokens(st.Messages)
	if err := h.BeforeModel(context.Background(), st); err != nil {
		t.Fatal(err)
	}
	after := dsl.EstimateTokens(st.Messages)
	if after >= before {
		t.Fatalf("微压缩应省下 token: %d -> %d", before, after)
	}
	events, _ := store.ListEvents(context.Background(), "r-micro", 0)
	var sawMicro bool
	for _, e := range events {
		if e.Type == "run.agent.micro_compacted" {
			sawMicro = true
		}
	}
	if !sawMicro {
		t.Fatal("微压缩必须留痕（禁止静默改动上下文）")
	}
	// 配对完整性：assistant(tool_calls) 后必须紧跟同一个 tool_call_id。
	for i, m := range st.Messages {
		if len(m.ToolCalls) == 0 {
			continue
		}
		if i+1 >= len(st.Messages) || st.Messages[i+1].ToolCallID != m.ToolCalls[0].ID {
			t.Fatalf("微压缩破坏了配对: %+v", st.Messages)
		}
	}
}

// testSpecRuntime 是运行时用例的最小规格。
func testSpecRuntime() *dsl.AgentSpec {
	return &dsl.AgentSpec{
		Identity:   dsl.AgentIdentity{DisplayName: "T", SoulMD: "你是测试 Agent。"},
		Model:      dsl.AgentModelConfig{Route: "route:default-chat"},
		Guardrails: dsl.AgentGuardrails{DefaultPermissionMode: "accept_edits"},
	}
}

// ---------- 本文件用的最小替身（package app 侧，不复用 dsl 包的测试私有件） ----------

// scriptedModel 按脚本回放：用完最后一个后重复它。
type scriptedModel struct {
	mu      sync.Mutex
	results []dsl.HarnessModelResult
}

func newScriptedModel(results []dsl.HarnessModelResult) *scriptedModel {
	return &scriptedModel{results: results}
}

func (m *scriptedModel) fn() func(context.Context, dsl.HarnessModelRequest) (dsl.HarnessModelResult, error) {
	return func(context.Context, dsl.HarnessModelRequest) (dsl.HarnessModelResult, error) {
		m.mu.Lock()
		defer m.mu.Unlock()
		if len(m.results) == 0 {
			return dsl.HarnessModelResult{Text: "空"}, nil
		}
		r := m.results[0]
		if len(m.results) > 1 {
			m.results = m.results[1:]
		}
		return r, nil
	}
}

// okOutcome 把「纯文本结果」包成成功分类。
func okOutcome(fn func(context.Context, dsl.HCToolCall) (string, bool)) func(context.Context, dsl.HCToolCall) (dsl.ToolOutcome, error) {
	return func(ctx context.Context, call dsl.HCToolCall) (dsl.ToolOutcome, error) {
		out, isErr := fn(ctx, call)
		return dsl.ToolOutcome{Output: out, IsError: isErr}, nil
	}
}

func newHarnessForTest(spec *dsl.AgentSpec, model *scriptedModel,
	tool func(context.Context, dsl.HCToolCall) (dsl.ToolOutcome, error)) (*dsl.Harness, *[]string) {
	var events []string
	h := &dsl.Harness{
		Spec: spec, Model: model.fn(), Tool: tool,
		Emit: func(typ string, _ map[string]any) { events = append(events, typ) },
		Now:  func() time.Time { return time.Unix(0, 0) },
	}
	return h, &events
}
