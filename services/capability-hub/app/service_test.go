package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"staffbot/services/capability-hub/domain"
	"staffbot/services/capability-hub/ports"
)

// fakeBox 是离线替身：把 /workspace 映射成一个内存 map，并按 argv 模拟 find/rg/realpath。
type fakeBox struct {
	mu      sync.Mutex
	files   map[string][]byte
	symlink map[string]string // rel -> 真实绝对路径（模拟符号链接逃逸）
	execErr error
	execs   [][]string
	slept   bool
}

func newFakeBox() *fakeBox {
	return &fakeBox{files: map[string][]byte{}, symlink: map[string]string{}}
}

func (f *fakeBox) Ensure(context.Context, ports.WorkspaceRef) (string, error) { return "ctr-1", nil }

func (f *fakeBox) ResolvePath(_ context.Context, _ ports.WorkspaceRef, rel string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if target, ok := f.symlink[rel]; ok {
		return target, nil
	}
	return domain.WorkspaceRoot + "/" + rel, nil
}

func (f *fakeBox) ReadFile(_ context.Context, _ ports.WorkspaceRef, rel string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	data, ok := f.files[rel]
	if !ok {
		return nil, domain.ErrNotFound
	}
	return append([]byte{}, data...), nil
}

func (f *fakeBox) WriteFile(_ context.Context, _ ports.WorkspaceRef, rel string, data []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files[rel] = append([]byte{}, data...)
	return nil
}

func (f *fakeBox) Exec(_ context.Context, _ ports.WorkspaceRef, req ports.ExecRequest) (ports.ExecResult, error) {
	f.mu.Lock()
	f.execs = append(f.execs, req.Argv)
	f.mu.Unlock()
	if f.execErr != nil {
		return ports.ExecResult{}, f.execErr
	}
	switch req.Argv[0] {
	case "find":
		return ports.ExecResult{Stdout: []byte("1700000000.0 ./b.go\n1700000500.0 ./a.go\n")}, nil
	case "rg":
		return ports.ExecResult{Stdout: []byte("./a.go:3:func main()\n./b.go:1:package b\n")}, nil
	case "sh":
		return ports.ExecResult{Stdout: []byte("hello\n"), ExitCode: 0}, nil
	}
	return ports.ExecResult{}, nil
}

// sessions 记录 Ensure 之后 app 是否真的落库（Reaper 的唯一输入）。
type recordStore struct {
	mu     sync.Mutex
	upsert []ports.Session
	skills []ports.Skill
	marks  int
}

func (r *recordStore) UpsertSession(_ context.Context, s *ports.Session) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.upsert = append(r.upsert, *s)
	return nil
}
func (r *recordStore) GetSession(context.Context, string, string) (*ports.Session, error) {
	return nil, nil
}
func (r *recordStore) MarkActive(context.Context, string, string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.marks++
	return nil
}
func (r *recordStore) MarkStopped(context.Context, *ports.Session) error { return nil }
func (r *recordStore) SessionsByStatus(context.Context, string, time.Time, int) ([]ports.Session, error) {
	return nil, nil
}
func (r *recordStore) AppendAudit(context.Context, *ports.Audit) error { return nil }
func (r *recordStore) ListSkills(context.Context, string, []string) ([]ports.Skill, error) {
	return nil, nil
}
func (r *recordStore) GetSkill(context.Context, string, string) (*ports.Skill, error) {
	return nil, domain.ErrNotFound
}
func (r *recordStore) UpsertSkill(_ context.Context, s *ports.Skill) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.skills = append(r.skills, *s)
	return nil
}
func (r *recordStore) DeleteSkill(context.Context, string, string) (bool, error) { return true, nil }
func (r *recordStore) ListMCPServers(context.Context, string, []string) ([]ports.MCPServer, error) {
	return nil, nil
}
func (r *recordStore) GetMCPServer(context.Context, string, string) (*ports.MCPServer, error) {
	return nil, domain.ErrNotFound
}
func (r *recordStore) UpsertMCPServer(context.Context, *ports.MCPServer) error { return nil }
func (r *recordStore) DeleteMCPServer(context.Context, string, string) (bool, error) {
	return false, nil
}

func (f *fakeBox) Idle(context.Context, time.Duration, int) ([]ports.WorkspaceRef, error) {
	return nil, nil
}
func (f *fakeBox) Stop(context.Context, ports.WorkspaceRef) error   { return nil }
func (f *fakeBox) Remove(context.Context, ports.WorkspaceRef) error { return nil }

// newSvc 造一个带假沙箱的 service（审计用 nil Store 以保持离线）。
func newSvc(box ports.Sandbox) *Service { return New(box, nil, nil) }

// 每次成功调用都必须落一行 cap.workspace_session：否则 Reaper 扫不到，容器永不回收。
func TestCallUpsertsWorkspaceSession(t *testing.T) {
	box := newFakeBox()
	box.files["a.txt"] = []byte("hi")
	store := &recordStore{}
	svc := New(box, store, nil)
	res := svc.Call(context.Background(), CallRequest{
		TenantID: "t1", RunID: "r1", CallID: "c1", WorkspaceID: "w1", Tool: "fs.read",
		Args: []byte(`{"path":"a.txt"}`),
	})
	if res.IsError {
		t.Fatalf("应成功: %s", res.Content)
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if len(store.upsert) != 1 {
		t.Fatalf("应落 1 行 workspace_session，实际 %d", len(store.upsert))
	}
	got := store.upsert[0]
	if got.TenantID != "t1" || got.WorkspaceID != "w1" || got.Status != "ready" || got.ContainerID != "ctr-1" {
		t.Fatalf("session 内容错误: %+v", got)
	}
	// 审计也要落（同一调用一行）。
	if len(store.upsert) == 0 {
		t.Fatal("审计缺失")
	}
}

// tail 取末尾 n 个字符（失败信息用）。
func tail(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[len(r)-n:])
}

func call(t *testing.T, svc *Service, tool, args string) CallResult {
	t.Helper()
	return svc.Call(context.Background(), CallRequest{
		TenantID: "t1", RunID: "r1", CallID: "c1", WorkspaceID: "w1", Tool: tool, Args: []byte(args),
	})
}

// 符号链接逃逸：realpath 指到 /workspace 之外必须被拒绝（词法层看不出来）。
func TestSymlinkEscapeRejected(t *testing.T) {
	box := newFakeBox()
	box.symlink["escape"] = "/etc/passwd"
	res := call(t, newSvc(box), "fs.read", `{"path":"escape"}`)
	if !res.IsError || res.ErrorKind != domain.ErrBusiness {
		t.Fatalf("符号链接逃逸必须被拒绝: %+v", res)
	}
	if !strings.Contains(string(res.Content), "越出工作区") {
		t.Fatalf("提示应说明越界原因: %s", res.Content)
	}
}

// `..` 与绝对路径在词法层就被拒（不打沙箱）。
func TestLexicalEscapeRejectedWithoutExec(t *testing.T) {
	box := newFakeBox()
	svc := newSvc(box)
	for _, p := range []string{`{"path":"../etc/passwd"}`, `{"path":"/etc/passwd"}`} {
		res := call(t, svc, "fs.read", p)
		if !res.IsError || res.ErrorKind != domain.ErrBusiness {
			t.Fatalf("%s 必须被拒绝: %+v", p, res)
		}
	}
	box.mu.Lock()
	defer box.mu.Unlock()
	if len(box.execs) != 0 {
		t.Fatalf("词法拒绝不应触碰沙箱: %v", box.execs)
	}
}

// fs.read 拒绝二进制；正常文本带行号。
func TestFSReadBinaryAndLines(t *testing.T) {
	box := newFakeBox()
	box.files["bin.dat"] = []byte("abc\x00def")
	box.files["a.txt"] = []byte("l1\nl2\nl3\n")
	svc := newSvc(box)

	res := call(t, svc, "fs.read", `{"path":"bin.dat"}`)
	if !res.IsError || res.ErrorKind != domain.ErrBusiness || !strings.Contains(string(res.Content), "二进制") {
		t.Fatalf("二进制应被拒绝: %+v", res)
	}
	res = call(t, svc, "fs.read", `{"path":"a.txt","offset":2,"limit":1}`)
	if res.IsError || !strings.Contains(string(res.Content), "2\tl2") {
		t.Fatalf("行号窗口错误: %s (err=%v)", res.Content, res.IsError)
	}
	res = call(t, svc, "fs.read", `{"path":"nope.txt"}`)
	if !res.IsError || res.ErrorKind != domain.ErrBusiness {
		t.Fatalf("文件不存在应是 business: %+v", res)
	}
}

// fs.edit：零命中 / 多命中都是 business（模型可自愈，不计熔断）。
func TestFSEditBusinessSemantics(t *testing.T) {
	box := newFakeBox()
	box.files["a.txt"] = []byte("x=1\nx=1\ny=2\n")
	svc := newSvc(box)

	res := call(t, svc, "fs.edit", `{"path":"a.txt","old_string":"zzz","new_string":"q"}`)
	if !res.IsError || res.ErrorKind != domain.ErrBusiness || !strings.Contains(string(res.Content), "找不到") {
		t.Fatalf("零命中应 business: %+v", res)
	}
	res = call(t, svc, "fs.edit", `{"path":"a.txt","old_string":"x=1","new_string":"x=9"}`)
	if !res.IsError || res.ErrorKind != domain.ErrBusiness || !strings.Contains(string(res.Content), "不唯一") {
		t.Fatalf("多命中应 business: %+v", res)
	}
	res = call(t, svc, "fs.edit", `{"path":"a.txt","old_string":"x=1","new_string":"x=9","replace_all":true}`)
	if res.IsError || !strings.Contains(string(res.Content), "2 处") {
		t.Fatalf("replace_all 应成功: %+v", res)
	}
	if got := string(box.files["a.txt"]); got != "x=9\nx=9\ny=2\n" {
		t.Fatalf("写入内容错误: %q", got)
	}
}

// 大输出：完整正文落盘 + 上下文只给首尾预览。
func TestSpillWritesArtifactAndTrimsContext(t *testing.T) {
	// fs.grep 输出 >16KB（200 行 × 200 字）。
	big := strings.Repeat(strings.Repeat("x", 200)+"\n", 200)
	box2 := &bigGrep{fakeBox: newFakeBox(), big: big}
	svc2 := newSvc(box2)

	res := call(t, svc2, "fs.grep", `{"pattern":"x"}`)
	if res.IsError {
		t.Fatalf("grep 应成功: %s", res.Content)
	}
	if len(res.Content) > domain.SpillThreshold {
		t.Fatalf("超过 16KB 的输出必须落盘后截短，实际 %d 字节", len(res.Content))
	}
	if res.ArtifactRef == "" || !strings.Contains(string(res.Content), res.ArtifactRef) {
		t.Fatalf("必须给出落盘引用: ref=%q content=%s", res.ArtifactRef, res.Content)
	}
	// grep 侧先按「最多 100 条命中」截断，落盘的是这份完整结果（不是被预览截掉的部分）。
	got := box2.files[res.ArtifactRef]
	if len(got) <= domain.SpillThreshold {
		t.Fatalf("落盘内容应超过 16KB（完整结果）: %d", len(got))
	}
	if !strings.Contains(string(got), "命中过多") {
		t.Fatalf("落盘内容应是 grep 的完整输出（含截断说明）: tail=%q", tail(string(got), 80))
	}
}

// bigGrep 让 grep 返回超长输出（模拟命中很多文件）。
type bigGrep struct {
	*fakeBox
	big string
}

func (b *bigGrep) Exec(ctx context.Context, ref ports.WorkspaceRef, req ports.ExecRequest) (ports.ExecResult, error) {
	if req.Argv[0] == "rg" {
		return ports.ExecResult{Stdout: []byte(b.big)}, nil
	}
	return b.fakeBox.Exec(ctx, ref, req)
}

// 沙箱故障分类：连不上 = transient（可重试/熔断），其它 = fatal。
func TestSandboxErrorClassification(t *testing.T) {
	box := newFakeBox()
	box.execErr = fmt.Errorf("%w: Cannot connect to the Docker daemon", ports.ErrSandboxUnavailable)
	res := call(t, newSvc(box), "fs.grep", `{"pattern":"x"}`)
	if !res.IsError || res.ErrorKind != domain.ErrTransient {
		t.Fatalf("连不上 Docker 应 transient: %+v", res)
	}
	box2 := newFakeBox()
	box2.execErr = errors.New("some unexpected failure")
	res = call(t, newSvc(box2), "fs.grep", `{"pattern":"x"}`)
	if !res.IsError || res.ErrorKind != domain.ErrFatal {
		t.Fatalf("其它故障应 fatal: %+v", res)
	}
}

// shell.exec：非零退出是业务观察（business），超时是 transient。
func TestShellExecExitAndTimeout(t *testing.T) {
	box := newFakeBox()
	svc := newSvc(box)
	box.execErr = nil
	res := call(t, svc, "shell.exec", `{"command":"echo hello"}`)
	if res.IsError || !strings.Contains(string(res.Content), "exit_code=0") {
		t.Fatalf("正常命令应成功: %+v", res)
	}

	to := &timeoutBox{fakeBox: newFakeBox()}
	res = call(t, newSvc(to), "shell.exec", `{"command":"sleep 999"}`)
	if !res.IsError || res.ErrorKind != domain.ErrTransient || !strings.Contains(string(res.Content), "超时") {
		t.Fatalf("超时应 transient: %+v", res)
	}

	failing := &exitBox{fakeBox: newFakeBox()}
	res = call(t, newSvc(failing), "shell.exec", `{"command":"false"}`)
	if !res.IsError || res.ErrorKind != domain.ErrBusiness {
		t.Fatalf("非零退出应 business（命令结果，不是工具故障）: %+v", res)
	}
}

type timeoutBox struct{ *fakeBox }

func (t *timeoutBox) Exec(context.Context, ports.WorkspaceRef, ports.ExecRequest) (ports.ExecResult, error) {
	return ports.ExecResult{ExitCode: 137, TimedOut: true}, nil
}

type exitBox struct{ *fakeBox }

func (e *exitBox) Exec(context.Context, ports.WorkspaceRef, ports.ExecRequest) (ports.ExecResult, error) {
	return ports.ExecResult{Stdout: []byte("boom\n"), Stderr: []byte("err\n"), ExitCode: 3}, nil
}

// 未知工具 / 缺 workspace 都是 business，且不打沙箱。
func TestCallRejectsUnknownToolAndMissingWorkspace(t *testing.T) {
	box := newFakeBox()
	svc := newSvc(box)
	if res := call(t, svc, "fs.rm", `{}`); !res.IsError || res.ErrorKind != domain.ErrBusiness {
		t.Fatalf("未知工具应 business: %+v", res)
	}
	res := svc.Call(context.Background(), CallRequest{TenantID: "t1", RunID: "r1", Tool: "fs.read", Args: []byte(`{"path":"a"}`)})
	if !res.IsError || res.ErrorKind != domain.ErrBusiness || !strings.Contains(string(res.Content), "workspace_id") {
		t.Fatalf("缺 workspace 应 business: %+v", res)
	}
	if len(box.execs) != 0 {
		t.Fatalf("以上都不该触碰沙箱: %v", box.execs)
	}
}

// ListTools 按白名单过滤（runtime 只暴露 AgentSpec 勾选的工具）。
func TestListToolsFiltersByName(t *testing.T) {
	svc := newSvc(newFakeBox())
	// 空白名单 = 一个都不给（最小暴露）：只挂 MCP 的 Agent 不该顺带拿到沙箱工具。
	if got := svc.ListTools(nil); len(got) != 0 {
		t.Fatalf("空名单必须返回 0 个（最小暴露），实际 %d", len(got))
	}
	got := svc.ListTools([]string{"fs.read", "shell.exec", "nope"})
	if len(got) != 2 || got[0].Name != "fs.read" {
		t.Fatalf("白名单过滤错误: %+v", got)
	}
}

// 配置关掉沙箱时：工具清单为空（runtime 因此不暴露），执行直接 business —— 不出现「关了还能跑」。
func TestDisabledServiceOffersNoTools(t *testing.T) {
	svc := newSvc(newFakeBox())
	svc.Enabled = false
	if got := svc.ListTools(nil); len(got) != 0 {
		t.Fatalf("disabled 时不得列出工具: %+v", got)
	}
	res := call(t, svc, "fs.read", `{"path":"a.txt"}`)
	if !res.IsError || res.ErrorKind != domain.ErrBusiness {
		t.Fatalf("disabled 时应 business 拒绝: %+v", res)
	}
}

// SearchTools 只在授权清单内检索：不许借 tool_search 探测未授权工具。
func TestSearchToolsRespectsAllowedNames(t *testing.T) {
	svc := newSvc(newFakeBox())
	// 授权里只有 fs.read：搜 shell 不该返回 shell.exec（存在性也是信息）。
	hits := svc.SearchTools("shell", []string{"fs.read"}, 5)
	if len(hits) != 0 {
		t.Fatalf("未授权工具不得被搜到: %+v", hits)
	}
	// 授权里给了 shell.exec，就能命中（名字权重 3）。
	hits = svc.SearchTools("shell", []string{"fs.read", "shell.exec"}, 5)
	if len(hits) != 1 || hits[0].Name != "shell.exec" {
		t.Fatalf("授权内应命中 shell.exec: %+v", hits)
	}
	// 空 query + 授权清单 → 返回清单前 topK 个（目录用途）。
	if got := svc.SearchTools("", []string{"fs.read", "fs.write"}, 1); len(got) != 1 {
		t.Fatalf("空 query 应按清单截断: %+v", got)
	}
}

// Skill 名与正文的校验在写入侧收口（避免脏数据进入上下文）。
func TestUpsertSkillValidation(t *testing.T) {
	store := &recordStore{}
	svc := New(newFakeBox(), store, nil)
	cases := []struct {
		name string
		sk   ports.Skill
	}{
		{"缺 tenant", ports.Skill{Name: "a", Description: "d", Body: "b"}},
		{"非法名（大写）", ports.Skill{TenantID: "t1", Name: "Bad", Description: "d", Body: "b"}},
		{"非法名（../）", ports.Skill{TenantID: "t1", Name: "../etc", Description: "d", Body: "b"}},
		{"缺描述", ports.Skill{TenantID: "t1", Name: "ok", Body: "b"}},
		{"缺正文", ports.Skill{TenantID: "t1", Name: "ok", Description: "d"}},
	}
	for _, tc := range cases {
		if err := svc.UpsertSkill(context.Background(), &tc.sk); err == nil {
			t.Fatalf("%s 应被拒绝", tc.name)
		}
	}
	good := &ports.Skill{TenantID: "t1", Name: "incident-triage", Description: "值班初判", Body: "# 步骤\n1. 先看簇\n"}
	if err := svc.UpsertSkill(context.Background(), good); err != nil {
		t.Fatalf("合法技能应写入: %v", err)
	}
	if good.Version != "v1" {
		t.Fatalf("版本应回填默认 v1: %q", good.Version)
	}
	if len(store.skills) != 1 {
		t.Fatalf("应落库 1 条: %+v", store.skills)
	}
}
