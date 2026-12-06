package app

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"staffbot/contracts/dsl"
	"staffbot/services/runtime/domain"
	"staffbot/services/runtime/ports"
)

// skillCap 是带技能的 capability-hub 替身。
func skillCap() *fakeCap {
	return &fakeCap{skills: map[string]ports.CapSkill{
		"incident-triage": {Name: "incident-triage", Description: "值班告警降噪与初判",
			Version: "v1", Body: "# 告警初判\n1. 先看簇\n2. 只有 P1 才建议停机\n"},
		"weekly-report": {Name: "weekly-report", Description: "周报三段式",
			Version: "v1", Body: "# 周报\n进展/风险/下周\n"},
	}}
}

// 渐进式 Skill：系统提示只给 name+description；skill.read 才取正文；未授权一律拒绝。
func TestAgentSkillProgressiveLoadAndWhitelist(t *testing.T) {
	svc := New(newFakeStore(), plainSpecDir(t), fakeLLM{}, nil, nil)
	svc.Cap = skillCap()
	spec := testSpecRuntime()
	spec.Skills = []dsl.AgentSkillRef{{Name: "incident-triage", Version: "v1"}}
	run := &domain.Run{ID: "r1", TenantID: "t1", EmployeeID: "e1", ChatType: "p2p"}

	system, err := svc.agentSystemPrompt(context.Background(), run, spec, "看下告警", svc.agentSkills(context.Background(), run, spec))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(system, "incident-triage") || !strings.Contains(system, "值班告警降噪") {
		t.Fatalf("技能目录应含名字与简介: %q", system)
	}
	if strings.Contains(system, "先看簇") {
		t.Fatal("系统提示里绝不能预先灌入正文（那就失去渐进加载的意义）")
	}
	if strings.Contains(system, "weekly-report") {
		t.Fatal("未在 spec.skills 里的技能不得出现在目录里")
	}

	// skill.read 命中白名单 → 返回正文
	out, isErr, _, _, err := svc.agentTool(context.Background(), run, spec,
		dsl.HCToolCall{ID: "k1", Name: "skill.read", Arguments: `{"name":"incident-triage"}`})
	if err != nil || isErr {
		t.Fatalf("白名单内应可读: err=%v isErr=%v out=%q", err, isErr, out)
	}
	if !strings.Contains(out, "先看簇") {
		t.Fatalf("应返回 SKILL.md 正文: %q", out)
	}

	// 未授权 → fail-closed（不调下游）
	before := len(svc.Cap.(*fakeCap).skillReads)
	out, isErr, _, _, err = svc.agentTool(context.Background(), run, spec,
		dsl.HCToolCall{ID: "k2", Name: "skill.read", Arguments: `{"name":"weekly-report"}`})
	if err != nil || !isErr {
		t.Fatalf("未授权技能必须拒绝: err=%v isErr=%v", err, isErr)
	}
	if !strings.Contains(out, "未授权") {
		t.Fatalf("拒绝理由要能指导模型: %q", out)
	}
	if len(svc.Cap.(*fakeCap).skillReads) != before {
		t.Fatal("未授权时不得打下游（否则等于泄露技能是否存在）")
	}
}

// 工具数超过 deferred_threshold 时：核心工具常驻、其余进 deferred，并暴露 tool_search。
func TestAgentDeferredThresholdSplitsTools(t *testing.T) {
	svc := New(newFakeStore(), plainSpecDir(t), fakeLLM{}, nil, nil)
	svc.Cap = skillCap()
	spec := testSpecRuntime()
	spec.Skills = []dsl.AgentSkillRef{{Name: "incident-triage"}}
	spec.Tools = dsl.AgentToolsConfig{Builtin: []string{
		"knowledge.search", "memory.remember", "fs.read", "fs.glob", "fs.grep", "fs.write", "fs.edit", "shell.exec",
	}, DeferredThreshold: 3}
	spec.Knowledge = dsl.AgentKnowledgeConfig{SourceIDs: []string{"ks1"}, TopK: 3}
	spec.Memory.LongTermEnabled = true
	run := &domain.Run{ID: "r1", TenantID: "t1", EmployeeID: "e1", ChatType: "p2p"}

	core, deferred := svc.agentToolPlan(context.Background(), spec, run)
	if len(deferred) == 0 {
		t.Fatalf("超过阈值时应有延迟工具: core=%d", len(core))
	}
	coreNames := map[string]bool{}
	for _, s := range core {
		coreNames[s.Name] = true
	}
	for _, must := range []string{"todo_write", "sys:ask_user", "now", "skill.read"} {
		if !coreNames[must] {
			t.Fatalf("核心工具 %s 必须常驻（否则模型连规划/追问都做不了）", must)
		}
	}
	for _, s := range deferred {
		if coreNames[s.Name] {
			t.Fatalf("%s 不该同时在核心与延迟里", s.Name)
		}
	}
	// 目录只给名字+简介，不含 schema。
	cat := deferredCatalog(deferred)
	if !strings.Contains(cat, "tool_search") {
		t.Fatalf("目录必须教模型怎么加载: %q", cat)
	}
	if strings.Contains(cat, `"required"`) {
		t.Fatal("目录里不能带 JSON Schema（那等于没延迟）")
	}

	// 阈值很大时不分流：全给，省一次 tool_search 往返。
	spec.Tools.DeferredThreshold = 50
	core2, deferred2 := svc.agentToolPlan(context.Background(), spec, run)
	if len(deferred2) != 0 || len(core2) < 4 {
		t.Fatalf("低于阈值应全部直给: core=%d deferred=%d", len(core2), len(deferred2))
	}
}

// 端到端（离线）：首轮不带 deferred schema → tool_search 激活 → 下一轮执行该工具。
func TestAgentDeferredSearchActivatesOnDemand(t *testing.T) {
	st := newFakeStore()
	llm := &scriptLLM{results: []dsl.LLMResult{
		{ToolCalls: []dsl.ToolCall{{ID: "s1", Name: dsl.BuiltinToolSearch, Arguments: `{"query":"glob","top_k":2}`}}},
		{ToolCalls: []dsl.ToolCall{{ID: "g1", Name: "fs.glob", Arguments: `{"pattern":"*"}`}}},
		{Text: "列完了。"},
	}}
	cap := &fakeCap{content: "a.txt\nb.txt", skills: map[string]ports.CapSkill{}}
	svc := New(st, agentSpecDir(t, func(s *dsl.AgentSpec) {
		s.Tools = dsl.AgentToolsConfig{Builtin: []string{"fs.glob", "fs.read", "fs.grep"}, DeferredThreshold: 1}
	}), llm, nil, nil)
	svc.Cap = cap
	svc.Now = func() time.Time { return time.UnixMilli(1763500000000) }

	out, err := svc.SubmitTurn(context.Background(), SubmitInput{
		TenantID: "t1", EmployeeID: "e1", IdempotencyKey: "k-d1", Text: "列一下文件",
		Source: "im", Principal: []byte(`{"memberId":"m1"}`),
	})
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	run := waitTerminal(t, st, out.RunID)
	if run.Status != "succeeded" {
		t.Fatalf("应成功: %s/%s", run.Status, run.ErrorDetail)
	}
	// 首轮请求里不得出现 fs.* 的 schema。
	first := llm.reqs[0].ToolSchemas
	for _, s := range first {
		if s.Name == "fs.glob" || s.Name == "fs.read" || s.Name == "fs.grep" {
			t.Fatalf("首轮不得下发延迟工具 schema: %+v", first)
		}
	}
	sawSearch := false
	for _, s := range first {
		if s.Name == dsl.BuiltinToolSearch {
			sawSearch = true
		}
	}
	if !sawSearch {
		t.Fatalf("首轮必须暴露 tool_search: %+v", first)
	}
	// tool_search 命中后：工具真的被执行了（cap 收到过 fs.glob）。
	if cap.count() == 0 {
		t.Fatal("激活后应真的执行 fs.glob")
	}
	var active bool
	for _, req := range llm.reqs[1:] {
		for _, s := range req.ToolSchemas {
			if s.Name == "fs.glob" {
				active = true
			}
		}
	}
	if !active {
		t.Fatal("激活后下一轮应携带 fs.glob 的 schema")
	}
	_ = json.Valid
}

// MCP 工具：默认按「写 + 不可信」处理（不进只读并行/重试），降级必须合并进 state 并事件化。
func TestMCPToolSemanticsAndDegradedMerge(t *testing.T) {
	cap := &fakeCap{content: "外部结果", degraded: true}
	svc := New(newFakeStore(), plainSpecDir(t), fakeLLM{}, nil, nil)
	svc.Cap = cap
	spec := testSpecRuntime()
	// 只勾一个 MCP server（不带沙箱工具）→ 目录里只应有 mcp:* 工具。
	spec.Tools = dsl.AgentToolsConfig{MCPServers: []string{"demo"}}

	core, deferred := svc.agentToolPlan(context.Background(), spec, &domain.Run{ID: "r1", TenantID: "t1"})
	all := append(append([]dsl.HarnessToolSchema{}, core...), deferred...)
	var mcpTool *dsl.HarnessToolSchema
	for i := range all {
		if strings.HasPrefix(all[i].Name, "mcp:") {
			mcpTool = &all[i]
		}
	}
	if mcpTool == nil {
		t.Fatalf("勾了 MCP server 应暴露 mcp:* 工具: %+v", all)
	}
	if mcpTool.ReadOnly || !mcpTool.Write || !mcpTool.Untrusted {
		t.Fatalf("MCP 默认必须是「写 + 不可信」（fail-closed）: %+v", mcpTool)
	}
	// 写工具不进只读白名单（否则会被并行执行 + 自动重试）。
	if readOnlyTool(mcpTool.Name) {
		t.Fatalf("MCP 未声明 readOnlyHint 时不得进只读并行/重试: %s", mcpTool.Name)
	}

	// 降级必须体现在 ToolOutcome（harness 据此合并进 state + 发 run.tool.degraded）。
	outcome := svc.runTool(context.Background(), &domain.Run{ID: "r1", TenantID: "t1"}, spec,
		dsl.HCToolCall{ID: "m1", Name: "mcp:demo.echo", Arguments: `{}`},
		dsl.NewHarnessState("s", "q", time.Unix(0, 0)), nil, nil)
	if !outcome.Degraded {
		t.Fatalf("capability-hub 报降级时必须透传 Degraded: %+v", outcome)
	}
}

// E1：附件同步进沙箱 + 产物回收；回收失败必须 fail-open 且标 degraded。
func TestAgentRunSyncsInputsAndCollectsOutputs(t *testing.T) {
	st := newFakeStore()
	llm := &scriptLLM{results: []dsl.LLMResult{
		{ToolCalls: []dsl.ToolCall{{ID: "w1", Name: "fs.write", Arguments: `{"path":"outputs/r.txt","content":"hi"}`}}},
		{Text: "已生成产物。"},
	}}
	cap := &fakeCap{content: "ok"}
	cap.outputs = []ports.WorkspaceFile{{ObjectKey: "tenants/t1/artifacts/r1/r.txt", Filename: "r.txt", SizeBytes: 2}}
	svc := New(st, agentSpecDir(t, func(s *dsl.AgentSpec) {
		s.Tools = dsl.AgentToolsConfig{Builtin: []string{"fs.write"}}
	}), llm, nil, nil)
	svc.Cap = cap
	svc.Now = func() time.Time { return time.UnixMilli(1763500000000) }

	out, err := svc.SubmitTurn(context.Background(), SubmitInput{
		TenantID: "t1", EmployeeID: "e1", IdempotencyKey: "k-e1a", Text: "生成文件",
		Source: "console", Principal: []byte(`{"memberId":"m1"}`),
		Attachments: []Attachment{{ObjectKey: "tenants/t1/uploads/u1/data.csv", Filename: "data.csv", SizeBytes: 10}},
	})
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	run := waitTerminal(t, st, out.RunID)
	if run.Status != "succeeded" {
		t.Fatalf("应成功: %s/%s", run.Status, run.ErrorDetail)
	}
	// 附件必须被同步（且首条 user 消息里带清单）。
	cap.mu.Lock()
	synced := len(cap.synced)
	cap.mu.Unlock()
	if synced != 1 {
		t.Fatalf("应同步 1 个附件，实际 %d", synced)
	}
	foundNote := false
	for _, e := range mustEvents(t, st, out.RunID) {
		if e.Type == "run.agent.artifacts" && strings.Contains(string(e.Data), "r.txt") {
			foundNote = true
		}
	}
	if !foundNote {
		t.Fatal("产物清单必须进事件（IM 卡片靠它渲染下载）")
	}
	var outs struct {
		Artifacts []map[string]any `json:"artifacts"`
	}
	_ = json.Unmarshal(run.Outputs, &outs)
	if len(outs.Artifacts) != 1 || outs.Artifacts[0]["filename"] != "r.txt" {
		t.Fatalf("产物应写进 outputs: %+v", outs.Artifacts)
	}
}

// 产物回收失败：fail-open（run 仍成功）+ degraded（卡片可见），不能把回答判失败。
func TestAgentCollectOutputsFailureIsDegraded(t *testing.T) {
	st := newFakeStore()
	llm := &scriptLLM{results: []dsl.LLMResult{
		{ToolCalls: []dsl.ToolCall{{ID: "w1", Name: "fs.write", Arguments: `{"path":"a.txt","content":"x"}`}}},
		{Text: "完成。"},
	}}
	cap := &fakeCap{content: "ok", collectErr: errors.New("对象存储不可用")}
	svc := New(st, agentSpecDir(t, func(s *dsl.AgentSpec) {
		s.Tools = dsl.AgentToolsConfig{Builtin: []string{"fs.write"}}
	}), llm, nil, nil)
	svc.Cap = cap
	out, _ := svc.SubmitTurn(context.Background(), SubmitInput{
		TenantID: "t1", EmployeeID: "e1", IdempotencyKey: "k-e1b", Text: "写文件",
		Source: "console", Principal: []byte(`{"memberId":"m1"}`),
	})
	run := waitTerminal(t, st, out.RunID)
	if run.Status != "succeeded" {
		t.Fatalf("回收失败必须 fail-open: %s/%s", run.Status, run.ErrorDetail)
	}
	degraded := false
	for _, e := range mustEvents(t, st, out.RunID) {
		if e.Type == "run.succeeded" && strings.Contains(string(e.Data), `"degraded":true`) {
			degraded = true
		}
	}
	if !degraded {
		t.Fatal("回收失败必须显式 degraded（禁止静默）")
	}
}

// MCP/记忆类 run 不该去扫工作区：那会凭空创建沙箱容器，并把失败误标成 degraded。
func TestMCPOnlyRunDoesNotTouchSandbox(t *testing.T) {
	st := newFakeStore()
	llm := &scriptLLM{results: []dsl.LLMResult{
		{ToolCalls: []dsl.ToolCall{{ID: "m1", Name: "mcp:demo.echo", Arguments: `{}`}}},
		{Text: "外部结果已处理。"},
	}}
	cap := &fakeCap{content: "ok"}
	// 回收若被调用会返回输出，用来断言「压根没调」。
	cap.outputs = []ports.WorkspaceFile{{ObjectKey: "tenants/t1/artifacts/r1/x.txt", Filename: "x.txt"}}
	svc := New(st, agentSpecDir(t, func(s *dsl.AgentSpec) {
		s.Tools = dsl.AgentToolsConfig{MCPServers: []string{"demo"}}
	}), llm, nil, nil)
	svc.Cap = cap
	out, _ := svc.SubmitTurn(context.Background(), SubmitInput{
		TenantID: "t1", EmployeeID: "e1", IdempotencyKey: "k-mcp-only", Text: "调外部",
		Source: "console", Principal: []byte(`{"memberId":"m1"}`),
	})
	run := waitTerminal(t, st, out.RunID)
	if run.Status != "succeeded" {
		t.Fatalf("应成功: %s/%s", run.Status, run.ErrorDetail)
	}
	cap.mu.Lock()
	collectErr := cap.collectErr
	cap.mu.Unlock()
	_ = collectErr
	// 关键断言：没有产物事件、没有 degraded（说明没走 CollectOutputs）。
	for _, e := range mustEvents(t, st, out.RunID) {
		if e.Type == "run.agent.artifacts" {
			t.Fatalf("只用 MCP 的 run 不该回收沙箱产物: %s", e.Data)
		}
		if e.Type == "run.succeeded" && strings.Contains(string(e.Data), `"degraded":true`) {
			t.Fatalf("不该因「扫描不存在的沙箱」而 degraded: %s", e.Data)
		}
	}
}
