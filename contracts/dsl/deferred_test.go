package dsl

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// deferredFixture 造一个「核心工具 + 3 个延迟工具」的 harness。
func deferredFixture() (*Harness, *fakeModel) {
	model := &fakeModel{results: []HarnessModelResult{
		// 第一轮：模型还没见过延迟工具的 schema，先调 tool_search。
		{ToolCalls: []HCToolCall{{ID: "s1", Name: BuiltinToolSearch, Arguments: `{"query":"仓库","top_k":2}`}}},
		// 第二轮：命中后直接调被激活的工具。
		{ToolCalls: []HCToolCall{{ID: "g1", Name: "git.status", Arguments: `{"path":"."}`}}},
		{Text: "工作区干净。"},
	}}
	h, _ := newTestHarness(testSpec(), model, okTool(func(_ context.Context, call HCToolCall) (string, bool) {
		return "clean", false
	}))
	h.Tools = []HarnessToolSchema{
		{Name: "now", ReadOnly: true, Schema: json.RawMessage(`{"type":"object","properties":{}}`)},
	}
	h.DeferredTools = []HarnessToolSchema{
		{Name: "git.status", ReadOnly: true, Description: "查看仓库状态与改动",
			Schema: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}}}`)},
		{Name: "git.log", ReadOnly: true, Description: "查看仓库提交历史",
			Schema: json.RawMessage(`{"type":"object","properties":{"n":{"type":"integer"}}}`)},
		{Name: "http.fetch", ReadOnly: true, Description: "抓取网页内容",
			Schema: json.RawMessage(`{"type":"object","properties":{"url":{"type":"string"}}}`)},
	}
	return h, model
}

// 首轮不灌 deferred schema → tool_search 命中 → 下轮带上；挂起恢复后 ActiveTools 仍在（不重搜）。
func TestHarnessDeferredToolSearchActivatesAndPersistsAcrossPauseResume(t *testing.T) {
	h, model := deferredFixture()
	st := NewHarnessState("sys", "看下仓库", time.Unix(0, 0))
	out := h.Run(context.Background(), st, nil)
	if out.Status != "succeeded" {
		t.Fatalf("应成功: %+v", out)
	}
	// 1) 首轮工具清单：只有核心工具 + tool_search，绝不含 deferred schema。
	first := model.calls[0].Tools
	for _, tt := range first {
		if tt.Name == "git.status" || tt.Name == "git.log" || tt.Name == "http.fetch" {
			t.Fatalf("首轮不得下发延迟工具的 schema: %+v", first)
		}
	}
	if !hasToolNamed(first, BuiltinToolSearch) {
		t.Fatalf("有延迟工具时必须暴露 tool_search: %+v", first)
	}
	// 2) 命中后下一轮带上了 schema。
	if !hasToolNamed(model.calls[1].Tools, "git.status") {
		t.Fatalf("tool_search 命中后应激活 git.status: %+v", model.calls[1].Tools)
	}
	if !strings.Contains(joinedToolNames(model.calls[1].Tools), "git.status") {
		t.Fatal("激活结果应体现在下一轮声明里")
	}
	if len(st.ActiveTools) == 0 || st.ActiveTools[0] != "git.status" {
		t.Fatalf("ActiveTools 应记录命中项: %+v", st.ActiveTools)
	}

	// 3) 模拟 HITL 挂起 → 恢复：ActiveTools 随 checkpoint 往返后不必重搜。
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	var back HarnessState
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if len(back.ActiveTools) == 0 || back.ActiveTools[0] != "git.status" {
		t.Fatalf("ActiveTools 未随状态持久化: %+v", back.ActiveTools)
	}
	// 用恢复出来的状态再跑一轮：第一轮就该带 git.status（不需要再 tool_search）。
	model2 := &fakeModel{results: []HarnessModelResult{{Text: "ok"}}}
	h2, _ := newTestHarness(testSpec(), model2, okTool(func(context.Context, HCToolCall) (string, bool) { return "", false }))
	h2.Tools, h2.DeferredTools = h.Tools, h.DeferredTools
	if out := h2.Run(context.Background(), &back, nil); out.Status != "succeeded" {
		t.Fatalf("恢复后应成功: %+v", out)
	}
	if !hasToolNamed(model2.calls[0].Tools, "git.status") {
		t.Fatalf("恢复后首次调用就该带已激活工具（无需重搜）: %+v", model2.calls[0].Tools)
	}
}

func hasToolNamed(tools []HarnessToolSchema, name string) bool {
	for _, t := range tools {
		if t.Name == name {
			return true
		}
	}
	return false
}

func joinedToolNames(tools []HarnessToolSchema) string {
	names := make([]string, 0, len(tools))
	for _, t := range tools {
		names = append(names, t.Name)
	}
	return strings.Join(names, ",")
}

// 无命中：明确提示、不报错、不计熔断、不激活任何工具。
func TestHarnessDeferredToolSearchNoMatchReturnsClearHint(t *testing.T) {
	h, events := newTestHarness(testSpec(), &fakeModel{results: []HarnessModelResult{
		{ToolCalls: []HCToolCall{{ID: "s1", Name: BuiltinToolSearch, Arguments: `{"query":"量子纠缠"}`}}},
		{Text: "没有这个工具，我直接回答。"},
	}}, okTool(func(context.Context, HCToolCall) (string, bool) { return "", false }))
	h.Tools = []HarnessToolSchema{{Name: "now", ReadOnly: true, Schema: json.RawMessage(`{"type":"object","properties":{}}`)}}
	h.DeferredTools = []HarnessToolSchema{
		{Name: "git.status", ReadOnly: true, Description: "查看仓库状态",
			Schema: json.RawMessage(`{"type":"object","properties":{}}`)},
	}
	st := NewHarnessState("sys", "随便问", time.Unix(0, 0))
	out := h.Run(context.Background(), st, nil)
	if out.Status != "succeeded" {
		t.Fatalf("无命中不应失败: %+v", out)
	}
	if len(st.ActiveTools) != 0 || st.Degraded || len(st.ToolFailures) != 0 {
		t.Fatalf("无命中不得激活/降级/计熔断: %+v degraded=%v failures=%+v", st.ActiveTools, st.Degraded, st.ToolFailures)
	}
	found := false
	for _, m := range st.Messages {
		if m.Role == "tool" && strings.Contains(m.Content, "没有匹配的工具") {
			found = true
		}
	}
	if !found {
		t.Fatalf("应回填明确提示让模型换词: %+v", st.Messages)
	}
	if !strings.Contains(strings.Join(*events, ","), "run.tool.deferred_loaded") {
		t.Fatalf("缺少 deferred_loaded 事件: %v", *events)
	}
}

// 兜底：模型没先搜就直接调延迟工具 → 允许执行并自动激活（不制造死循环）。
func TestHarnessDirectDeferredCallAutoActivates(t *testing.T) {
	var called []string
	h, _ := newTestHarness(testSpec(), &fakeModel{results: []HarnessModelResult{
		{ToolCalls: []HCToolCall{{ID: "g1", Name: "git.status", Arguments: `{}`}}},
		{Text: "ok"},
	}}, okTool(func(_ context.Context, call HCToolCall) (string, bool) {
		called = append(called, call.Name)
		return "clean", false
	}))
	h.Tools = nil
	h.DeferredTools = []HarnessToolSchema{
		{Name: "git.status", ReadOnly: true, Description: "查看仓库状态",
			Schema: json.RawMessage(`{"type":"object","properties":{}}`)},
	}
	st := NewHarnessState("sys", "看仓库", time.Unix(0, 0))
	if out := h.Run(context.Background(), st, nil); out.Status != "succeeded" {
		t.Fatalf("应成功: %+v", out)
	}
	if len(called) != 1 || called[0] != "git.status" {
		t.Fatalf("直接调用应被执行: %v", called)
	}
	if len(st.ActiveTools) != 1 || st.ActiveTools[0] != "git.status" {
		t.Fatalf("直接调用应自动激活: %+v", st.ActiveTools)
	}
}

// 没有延迟工具时不额外暴露 tool_search（避免无意义工具占上下文）。
func TestHarnessNoDeferredToolsNoToolSearch(t *testing.T) {
	model := &fakeModel{results: []HarnessModelResult{{Text: "ok"}}}
	h, _ := newTestHarness(testSpec(), model,
		okTool(func(context.Context, HCToolCall) (string, bool) { return "", false }))
	h.Tools = []HarnessToolSchema{{Name: "now", ReadOnly: true}}
	st := NewHarnessState("sys", "hi", time.Unix(0, 0))
	if out := h.Run(context.Background(), st, nil); out.Status != "succeeded" {
		t.Fatalf("应成功: %+v", out)
	}
	if hasToolNamed(model.calls[0].Tools, BuiltinToolSearch) {
		t.Fatal("没有延迟工具时不该暴露 tool_search")
	}
}
