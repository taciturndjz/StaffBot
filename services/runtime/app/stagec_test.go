package app

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"staffbot/contracts/dsl"
	"staffbot/services/runtime/domain"
	"staffbot/services/runtime/ports"
)

// fakeCap 是 capability-hub 的离线替身：记录调用次数并按脚本返回四分类。
type fakeCap struct {
	mu       sync.Mutex
	calls    []string
	kind     string
	content  string
	artRef   string
	listErr  error
	lastWork string
	// skills：按 name 提供技能（GetSkill 命中；ListSkills 按白名单过滤）。
	skills     map[string]ports.CapSkill
	skillReads []string
	// degraded：让 Call 返回「降级」标记（OBO 降级场景）。
	degraded bool
	// E1：同步/回收的替身数据。
	synced      []ports.WorkspaceFile
	syncSkipped []string
	syncErr     error
	outputs     []ports.WorkspaceFile
	collectErr  error
}

func (f *fakeCap) ListTools(_ context.Context, _ string, names, mcpServers []string) ([]ports.CapTool, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	all := map[string]ports.CapTool{
		"fs.read":    {Name: "fs.read", Description: "读文件", ReadOnly: true, Untrusted: true, Schema: []byte(`{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`)},
		"fs.glob":    {Name: "fs.glob", Description: "列文件", ReadOnly: true, Untrusted: true, Schema: []byte(`{"type":"object","properties":{"pattern":{"type":"string"}},"required":["pattern"]}`)},
		"fs.grep":    {Name: "fs.grep", Description: "搜内容", ReadOnly: true, Untrusted: true, Schema: []byte(`{"type":"object","properties":{"pattern":{"type":"string"}},"required":["pattern"]}`)},
		"fs.write":   {Name: "fs.write", Description: "写文件", Write: true, Schema: []byte(`{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`)},
		"fs.edit":    {Name: "fs.edit", Description: "改文件", Write: true, Schema: []byte(`{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`)},
		"shell.exec": {Name: "shell.exec", Description: "跑命令", Write: true, Untrusted: true, Schema: []byte(`{"type":"object","properties":{"command":{"type":"string"}},"required":["command"]}`)},
	}
	out := make([]ports.CapTool, 0, len(names))
	for _, n := range names {
		if t, ok := all[n]; ok {
			out = append(out, t)
		}
	}
	for _, srv := range mcpServers {
		out = append(out, ports.CapTool{
			Name: "mcp:" + srv + ".echo", Description: "外部回显", Category: "mcp",
			Write: true, Untrusted: true,
			Schema: []byte(`{"type":"object","properties":{"q":{"type":"string"}}}`),
		})
	}
	return out, nil
}

func (f *fakeCap) Call(_ context.Context, in ports.CapToolCall) (string, bool, string, string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, in.Tool)
	f.lastWork = in.WorkspaceID
	if f.kind != "" && f.kind != dsl.ToolErrBusiness {
		// transient/auth/fatal：返回分类让 runtime 决定重试/熔断。
		return f.content, true, f.kind, f.artRef, f.degraded, nil
	}
	return f.content, f.kind == dsl.ToolErrBusiness, f.kind, f.artRef, f.degraded, nil
}

// SearchTools / ListSkills / GetSkill 是 Stage D1 新增的端口方法（沙箱用例里保持空实现）。
func (f *fakeCap) SearchTools(_ context.Context, _ string, _ string, _ []string, _ int) ([]ports.CapTool, error) {
	return nil, nil
}

func (f *fakeCap) ListSkills(_ context.Context, _ string, names []string) ([]ports.CapSkill, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]ports.CapSkill, 0, len(names))
	for _, n := range names {
		if sk, ok := f.skills[n]; ok {
			out = append(out, ports.CapSkill{Name: n, Description: sk.Description, Version: sk.Version})
		}
	}
	return out, nil
}

func (f *fakeCap) GetSkill(_ context.Context, _ string, name string) (*ports.CapSkill, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.skillReads = append(f.skillReads, name)
	if sk, ok := f.skills[name]; ok {
		return &sk, nil
	}
	return nil, errors.New("skill not found")
}

// Workspace（E1）替身：记录同步/回收调用，供单测断言。
func (f *fakeCap) SyncInputs(_ context.Context, _ string, _ string, files []ports.WorkspaceFile) ([]string, []string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.synced = append(f.synced, files...)
	paths := make([]string, 0, len(files))
	for _, file := range files {
		paths = append(paths, "/workspace/inputs/"+file.Filename)
	}
	return paths, f.syncSkipped, f.syncErr
}

func (f *fakeCap) CollectOutputs(_ context.Context, _ string, _ string, _ string) ([]ports.WorkspaceFile, []string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.collectErr != nil {
		return nil, nil, f.collectErr
	}
	return f.outputs, nil, nil
}

func (f *fakeCap) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// 沙箱工具只在「capability-hub 已接入 + AgentSpec 勾选」时暴露给模型；
// 未接入时不暴露（而不是暴露后报错）。
func TestSandboxToolsExposedOnlyWhenSelected(t *testing.T) {
	st := newFakeStore()
	spec := testSpecRuntime()
	spec.Tools.Builtin = []string{"fs.read"}

	// 1) 没接 capability-hub：一个沙箱工具都不暴露。
	noCap := New(st, plainSpecDir(t), fakeLLM{}, nil, nil)
	for _, s := range noCap.agentToolSchemas(context.Background(), spec, &domain.Run{}) {
		if isSandboxTool(s.Name) {
			t.Fatalf("未接入沙箱时不得暴露 %s", s.Name)
		}
	}

	// 2) 接入 + 勾选 fs.read：只暴露 fs.read（含 ReadOnly/Untrusted 语义）。
	withCap := New(st, plainSpecDir(t), fakeLLM{}, nil, nil)
	withCap.Cap = &fakeCap{}
	names := map[string]dsl.HarnessToolSchema{}
	for _, s := range withCap.agentToolSchemas(context.Background(), spec, &domain.Run{}) {
		names[s.Name] = s
	}
	if _, ok := names["fs.write"]; ok {
		t.Fatal("未勾选的 fs.write 不得暴露")
	}
	got, ok := names["fs.read"]
	if !ok {
		t.Fatal("勾选的 fs.read 必须暴露")
	}
	if !got.ReadOnly || !got.Untrusted || got.Write {
		t.Fatalf("fs.read 的语义标记错误: %+v", got)
	}

	// 3) ListTools 失败：沙箱工具整体隐藏（不假装可用），但内置工具照常。
	withCap.Cap = &fakeCap{listErr: errors.New("capability-hub 不可用")}
	out := withCap.agentToolSchemas(context.Background(), spec, &domain.Run{})
	for _, s := range out {
		if isSandboxTool(s.Name) {
			t.Fatalf("拉取失败时不得暴露沙箱工具: %s", s.Name)
		}
	}
	if len(out) == 0 {
		t.Fatal("内置工具（now/todo/ask_user）必须仍然可用")
	}
}

// 写工具永不自动重试；只读工具瞬态会重试。
func TestSandboxWriteToolNeverRetried(t *testing.T) {
	spec := testSpecRuntime()
	spec.Guardrails.DefaultPermissionMode = "accept_edits"

	newSvc := func(tool string) (*Service, *fakeCap) {
		cap := &fakeCap{kind: dsl.ToolErrTransient, content: "沙箱暂不可用，请稍后重试"}
		svc := New(newFakeStore(), plainSpecDir(t), fakeLLM{}, nil, nil)
		svc.Cap = cap
		_ = tool
		return svc, cap
	}

	// 只读工具：瞬态失败 → 退避重试 2 次（共 3 次调用）。
	svc, cap := newSvc("fs.read")
	st := dsl.NewHarnessState("sys", "读", time.Unix(0, 0))
	out := svc.runTool(context.Background(), &domain.Run{ID: "r1", TenantID: "t1"}, spec,
		dsl.HCToolCall{ID: "c1", Name: "fs.read", Arguments: `{"path":"a.txt"}`}, st, nil, nil)
	if out.Kind != dsl.ToolErrTransient {
		t.Fatalf("只读工具瞬态应保持 transient: %+v", out)
	}
	if cap.count() != 3 {
		t.Fatalf("只读工具应重试 2 次（共 3 次），实际 %d", cap.count())
	}

	// 写工具：一次都不重试（一次超时不代表没生效）。
	svc2, cap2 := newSvc("fs.write")
	out2 := svc2.runTool(context.Background(), &domain.Run{ID: "r2", TenantID: "t1"}, spec,
		dsl.HCToolCall{ID: "c2", Name: "fs.write", Arguments: `{"path":"a.txt"}`}, st, nil, nil)
	if out2.Kind != dsl.ToolErrTransient {
		t.Fatalf("写工具瞬态也应标 transient: %+v", out2)
	}
	if cap2.count() != 1 {
		t.Fatalf("写工具绝不允许自动重试，实际调用 %d 次", cap2.count())
	}
}

// capability-hub 给的四分类必须原样生效（不能被通用错误分类覆盖）。
func TestSandboxErrorKindPassthrough(t *testing.T) {
	spec := testSpecRuntime()
	spec.Guardrails.DefaultPermissionMode = "accept_edits"
	cases := map[string]string{
		dsl.ToolErrAuth:     dsl.ToolErrAuth,
		dsl.ToolErrFatal:    dsl.ToolErrFatal,
		dsl.ToolErrBusiness: dsl.ToolErrBusiness,
	}
	for kind, want := range cases {
		svc := New(newFakeStore(), plainSpecDir(t), fakeLLM{}, nil, nil)
		svc.Cap = &fakeCap{kind: kind, content: "沙箱说：" + kind}
		out := svc.runTool(context.Background(), &domain.Run{ID: "r1", TenantID: "t1"}, spec,
			dsl.HCToolCall{ID: "c1", Name: "fs.write", Arguments: `{"path":"a.txt"}`},
			dsl.NewHarnessState("sys", "x", time.Unix(0, 0)), nil, nil)
		if out.Kind != want {
			t.Fatalf("%s 应原样透传，得到 %q", kind, out.Kind)
		}
		if kind == dsl.ToolErrBusiness && out.Output != "沙箱说：business" {
			t.Fatalf("business 应原文回填让模型自愈: %q", out.Output)
		}
	}
}

// workspace 按草稿/生产物理隔离：草稿碰不到生产文件。
func TestWorkspaceIDIsolatesDraftFromProd(t *testing.T) {
	prod := &domain.Run{ID: "r1", TenantID: "t1", EmployeeID: "e1", Source: "im",
		Inputs: []byte(`{"conversation_key":"conv-a"}`), Principal: []byte(`{"memberId":"m1"}`)}
	draft := &domain.Run{ID: "r2", TenantID: "t1", EmployeeID: "e1", Source: "console_draft",
		Inputs: []byte(`{"conversation_key":"conv-a"}`), Principal: []byte(`{"memberId":"m1"}`)}

	gotProd, gotDraft := workspaceIDOf(prod), workspaceIDOf(draft)
	if gotProd == gotDraft {
		t.Fatalf("草稿与生产必须物理隔离，却都是 %q", gotProd)
	}
	if gotDraft != "draft:e1:m1" || gotProd != "prod:e1:conv-a" {
		t.Fatalf("workspace 命名规则错误: prod=%q draft=%q", gotProd, gotDraft)
	}
	// 同一生产会话的两条 run 必须落到同一 workspace（多轮共享文件）。
	prod2 := &domain.Run{ID: "r3", TenantID: "t1", EmployeeID: "e1", Source: "im",
		Inputs: []byte(`{"conversation_key":"conv-a"}`), Principal: []byte(`{"memberId":"m1"}`)}
	if workspaceIDOf(prod2) != gotProd {
		t.Fatal("同一会话应复用同一 workspace")
	}
	// 缺 conversation_key 时退回 runID（不会把不同会话混在一起）。
	noConv := &domain.Run{ID: "r4", TenantID: "t1", EmployeeID: "e1", Source: "trigger", Inputs: []byte(`{}`)}
	if workspaceIDOf(noConv) != "prod:e1:r4" {
		t.Fatalf("缺会话键应退回 runID: %q", workspaceIDOf(noConv))
	}
}

// 沙箱工具走 capability-hub 时，artifact_ref 必须回填给模型（大输出落盘引用）。
func TestSandboxArtifactRefSurfaced(t *testing.T) {
	spec := testSpecRuntime()
	svc := New(newFakeStore(), plainSpecDir(t), fakeLLM{}, nil, nil)
	// capability-hub 的 SpillPreview 已经把引用写进正文（runtime 不再重复拼）。
	svc.Cap = &fakeCap{content: "预览…\n…（中间 999 字已省略；完整内容见 /workspace/.tool-outputs/c1.txt，可用 fs.read 分页查看）…\n尾",
		artRef: ".tool-outputs/c1.txt"}
	out, isErr, restricted, _, err := svc.agentTool(context.Background(),
		&domain.Run{ID: "r1", TenantID: "t1", EmployeeID: "e1", Source: "im", Inputs: []byte(`{"conversation_key":"c"}`)},
		spec, dsl.HCToolCall{ID: "c1", Name: "fs.read", Arguments: `{"path":"big.log"}`})
	if err != nil || isErr || restricted {
		t.Fatalf("应成功: err=%v isErr=%v", err, isErr)
	}
	// 落盘提示只由 capability-hub 生成一次：runtime 再拼一遍就是重复文案（真实踩过）。
	if n := strings.Count(out, "完整内容见"); n != 1 {
		t.Fatalf("落盘提示应恰好出现 1 次（当前 %d 次）: %q", n, out)
	}
}

// 空 tools.builtin 的老 Agent 不得因为「部署了沙箱」就自动获得写文件/跑命令能力。
func TestSandboxToolsAreOptIn(t *testing.T) {
	spec := testSpecRuntime()
	spec.Tools.Builtin = nil // 老 spec：没写清单
	svc := New(newFakeStore(), plainSpecDir(t), fakeLLM{}, nil, nil)
	svc.Cap = &fakeCap{}
	for _, s := range svc.agentToolSchemas(context.Background(), spec, &domain.Run{}) {
		if isSandboxTool(s.Name) {
			t.Fatalf("未显式勾选时绝不能暴露沙箱工具 %s（静默提权）", s.Name)
		}
	}
}
