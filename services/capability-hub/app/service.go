// Package app 是 capability-hub 的用例层：工具派发、路径校验、大输出落盘、执行审计。
//
// 权限判定不在这里（Stage C 之前就定死了）：PreToolUse / 审批 / 熔断 / 只读并行都在 runtime，
// 本层只回答「这条工具调用在沙箱里怎么执行、错误属于哪一类」。
package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"staffbot/kit/idgen"
	"staffbot/kit/objstore"
	"staffbot/services/capability-hub/domain"
	"staffbot/services/capability-hub/ports"
)

type Service struct {
	Box ports.Sandbox
	// MCP 是外部 MCP 客户端端口（实现：adapters/mcp；app 不直接 import adapters）。
	MCP ports.MCPClient
	// Outbound 是出站策略（SSRF 守卫）：明文 http 放行与域名校验都走它。
	Outbound ports.OutboundPolicy
	// CryptoKey 是凭据信封加密主密钥材料（SB_CRYPTO_KEY）。
	CryptoKey string
	// Objects 是对象存储（附件/产物/基线 manifest）；为 nil 时工作区文件功能明确不可用。
	Objects objstore.Store
	Store   ports.Store
	// Enabled=false 时工具与执行整体不可用（ListTools 返回空 → runtime 不暴露，
	// 禁止「配置关了但工具还能跑」这种自相矛盾的状态）。
	Enabled bool
	Log     *slog.Logger
	Now     func() time.Time
}

func New(box ports.Sandbox, store ports.Store, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	return &Service{Box: box, Store: store, Enabled: true, Log: log, Now: time.Now}
}

// ListTools 返回工具清单：**空白名单 = 一个都不返回**（最小暴露）。
//
// 「空 = 全部」看起来方便，实际是提权面：只想挂 MCP 的 Agent（builtin 为空或只有 now）
// 会顺带拿到全部 6 个沙箱工具。目录类需求（控制台/搜索）必须显式列出名字。
func (s *Service) ListTools(names []string) []domain.Tool {
	if len(names) == 0 {
		return nil
	}
	want := make(map[string]bool, len(names))
	for _, n := range names {
		want[n] = true
	}
	out := make([]domain.Tool, 0, len(names))
	if !s.Enabled {
		return nil
	}
	for _, t := range domain.Tools() {
		if !want[t.Name] {
			continue
		}
		out = append(out, t)
	}
	return out
}

// CallRequest 是一次工具调用（权限已由 runtime 收口）。
type CallRequest struct {
	TenantID    string
	RunID       string
	CallID      string
	WorkspaceID string
	Tool        string
	// Args 是模型给的 JSON 原文（runtime 已做 schema 必填校验）。
	Args      []byte
	SubjectID string
	Decision  string // allow | approved（审计口径）
}

// CallResult 是执行结果；ErrorKind 非空表示失败，Kind 决定 runtime 的重试/熔断行为。
type CallResult struct {
	Content     []byte
	IsError     bool
	ErrorKind   string
	ArtifactRef string
	// Degraded/DegradedReason：结果可用但执行条件降级（如部分产物未上传）。
	Degraded       bool
	DegradedReason string
}

// Call 是工具执行的唯一入口：派发 → 结果整理 → 大输出落盘 → 审计。
func (s *Service) Call(ctx context.Context, req CallRequest) CallResult {
	start := s.Now()
	res := s.dispatch(ctx, req)
	// 大输出落盘：完整正文进工作区，上下文只给首尾预览（模型可用 fs.read 分页看）。
	if !res.IsError && s.Enabled && len(res.Content) > domain.SpillThreshold && req.WorkspaceID != "" {
		ref := domain.SpillRef(pick(req.CallID, req.RunID))
		if err := s.writeSpill(ctx, req, ref, res.Content); err == nil {
			res.ArtifactRef = ref
			res.Content = []byte(domain.SpillPreview(string(res.Content), "/workspace/"+ref, 2000))
		} else {
			// 落盘失败不静默：降级为 runtime 侧截断，并在错误里写明（fail-open 但留痕）。
			s.Log.Warn("spill failed", "tool", req.Tool, "run", req.RunID, "err", err)
			res.Content = []byte(domain.SpillPreview(string(res.Content), "（落盘失败，仅展示预览）", 4000))
		}
	}
	s.audit(ctx, req, res, int(s.Now().Sub(start).Milliseconds()))
	if res.IsError && res.ErrorKind == "" {
		res.ErrorKind = domain.ErrBusiness
	}
	return res
}

func (s *Service) dispatch(ctx context.Context, req CallRequest) CallResult {
	// MCP 工具不进沙箱目录：名字前缀就是路由键（mcp:<server>.<tool>）。
	// 它不依赖 Docker，必须在 sandbox.enabled 判断**之前**分流，否则关沙箱就连 MCP 一起废掉。
	if strings.HasPrefix(req.Tool, "mcp:") {
		return s.CallMCP(ctx, req)
	}
	if !s.Enabled {
		return fail(domain.ErrBusiness, "沙箱能力未启用（SB_SANDBOX_ENABLED=false）")
	}
	tool, ok := domain.ToolByName(req.Tool)
	if !ok {
		return fail(domain.ErrBusiness, "未知工具："+req.Tool)
	}
	var args map[string]any
	raw := strings.TrimSpace(string(req.Args))
	if raw == "" {
		raw = "{}"
	}
	if err := json.Unmarshal([]byte(raw), &args); err != nil {
		return fail(domain.ErrBusiness, "参数不是合法 JSON 对象")
	}
	ref := ports.WorkspaceRef{TenantID: req.TenantID, WorkspaceID: req.WorkspaceID}
	if req.WorkspaceID == "" {
		return fail(domain.ErrBusiness, "缺少 workspace_id（沙箱工具必须有工作区）")
	}
	containerID, err := s.Box.Ensure(ctx, ref)
	if err != nil {
		return s.sandboxError(err)
	}
	// 会话行是 Reaper 的唯一输入：不写 = 容器永远不会被回收（白占内存直到重启）。
	// 顺带把 last_active_at 推到 now()，这就是「闲置 15 分钟」的计时起点。
	s.touchSession(ctx, req, containerID)

	switch tool.Name {
	case "fs.read":
		return s.fsRead(ctx, ref, args)
	case "fs.glob":
		return s.fsGlob(ctx, ref, args)
	case "fs.grep":
		return s.fsGrep(ctx, ref, args)
	case "fs.write":
		return s.fsWrite(ctx, ref, args)
	case "fs.edit":
		return s.fsEdit(ctx, ref, args)
	case "shell.exec":
		return s.shellExec(ctx, ref, args)
	}
	return fail(domain.ErrBusiness, "工具未实现："+tool.Name)
}

// resolvePath 做两层防逃逸：纯词法（domain.CleanRelPath）+ 容器内 realpath。
// 缺前者会被 `../../etc/passwd` 蒙混；缺后者会被工作区里的符号链接蒙混。
func (s *Service) resolvePath(ctx context.Context, ref ports.WorkspaceRef, raw any) (string, CallResult, bool) {
	rel, err := domain.CleanRelPath(asString(raw))
	if err != nil {
		kind := domain.ErrBusiness
		var te *domain.ToolError
		if errors.As(err, &te) {
			kind = te.Kind
		}
		return "", fail(kind, err.Error()), false
	}
	real, err := s.Box.ResolvePath(ctx, ref, rel)
	if err != nil {
		return "", s.sandboxError(err), false
	}
	if real != domain.WorkspaceRoot && !strings.HasPrefix(real, domain.WorkspaceRoot+"/") {
		return "", fail(domain.ErrBusiness,
			"路径解析后越出工作区（可能是符号链接逃逸）："+real), false
	}
	return rel, CallResult{}, true
}

func (s *Service) fsRead(ctx context.Context, ref ports.WorkspaceRef, args map[string]any) CallResult {
	rel, res, ok := s.resolvePath(ctx, ref, args["path"])
	if !ok {
		return res
	}
	data, err := s.Box.ReadFile(ctx, ref, rel)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return fail(domain.ErrBusiness, "文件不存在："+rel)
		}
		if errors.Is(err, domain.ErrTooLarge) {
			return fail(domain.ErrBusiness, err.Error())
		}
		return s.sandboxError(err)
	}
	if domain.IsBinary(data) {
		return fail(domain.ErrBusiness, "这是二进制文件（含 NUL 字节），fs.read 只读文本；请用 shell.exec 处理")
	}
	body, total, more := domain.SliceLines(string(data), asInt(args["offset"]), asInt(args["limit"]))
	if body == "" {
		return ok2(fmt.Sprintf("（%s 共 %d 行，offset 超出范围）", rel, total))
	}
	head := fmt.Sprintf("### %s（共 %d 行）\n", rel, total)
	if more {
		head += "…（还有更多，用 offset 继续）\n"
	}
	return ok2(head + body)
}

func (s *Service) fsGlob(ctx context.Context, ref ports.WorkspaceRef, args map[string]any) CallResult {
	pattern := strings.TrimSpace(asString(args["pattern"]))
	if pattern == "" {
		return fail(domain.ErrBusiness, "缺少参数 pattern")
	}
	// 只在工作区内找：子目录先过词法校验，pattern 原样作为 find 的参数（argv 传参，不经 shell）。
	workDir := "/workspace"
	if sub := strings.TrimSpace(asString(args["path"])); sub != "" {
		rel, err := domain.CleanRelPath(sub)
		if err != nil {
			return fail(domain.ErrBusiness, err.Error())
		}
		real, rerr := s.Box.ResolvePath(ctx, ref, rel)
		if rerr != nil {
			return s.sandboxError(rerr)
		}
		if real != domain.WorkspaceRoot && !strings.HasPrefix(real, domain.WorkspaceRoot+"/") {
			return fail(domain.ErrBusiness, "路径越出工作区："+real)
		}
		workDir = real
	}
	res, err := s.Box.Exec(ctx, ref, ports.ExecRequest{
		Argv:    []string{"find", ".", "-type", "f", "-path", pattern, "-printf", "%T@ %p\n"},
		WorkDir: workDir, Timeout: 15 * time.Second,
	})
	if err != nil {
		return s.sandboxError(err)
	}
	if res.ExitCode != 0 && len(res.Stdout) == 0 {
		return fail(domain.ErrBusiness, "glob 执行失败："+strings.TrimSpace(string(res.Stderr)))
	}
	hits := make([]domain.FileHit, 0, 64)
	for _, line := range strings.Split(strings.TrimSpace(string(res.Stdout)), "\n") {
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, " ", 2)
		if len(parts) != 2 {
			continue
		}
		mt, _ := strconv.ParseFloat(parts[0], 64)
		hits = append(hits, domain.FileHit{Path: strings.TrimPrefix(parts[1], "./"), Mtime: mt})
	}
	if len(hits) == 0 {
		return ok2("（没有匹配的文件：" + pattern + "）")
	}
	hits = domain.SortHits(hits, 200)
	var b strings.Builder
	b.WriteString(fmt.Sprintf("### %d 个匹配（按修改时间倒序，最多 200）\n", len(hits)))
	for _, h := range hits {
		b.WriteString(h.Path + "\n")
	}
	return ok2(b.String())
}

func (s *Service) fsGrep(ctx context.Context, ref ports.WorkspaceRef, args map[string]any) CallResult {
	pattern := asString(args["pattern"])
	if strings.TrimSpace(pattern) == "" {
		return fail(domain.ErrBusiness, "缺少参数 pattern")
	}
	workDir := "/workspace"
	if sub := strings.TrimSpace(asString(args["path"])); sub != "" {
		rel, err := domain.CleanRelPath(sub)
		if err != nil {
			return fail(domain.ErrBusiness, err.Error())
		}
		real, rerr := s.Box.ResolvePath(ctx, ref, rel)
		if rerr != nil {
			return s.sandboxError(rerr)
		}
		if real != domain.WorkspaceRoot && !strings.HasPrefix(real, domain.WorkspaceRoot+"/") {
			return fail(domain.ErrBusiness, "路径越出工作区："+real)
		}
		workDir = real
	}
	argv := []string{"rg", "--line-number", "--no-heading", "--color", "never",
		"--max-columns", "400", "--max-count", "50", "--no-messages"}
	if g := strings.TrimSpace(asString(args["glob"])); g != "" {
		argv = append(argv, "-g", g)
	}
	argv = append(argv, "--", pattern, ".")
	res, err := s.Box.Exec(ctx, ref, ports.ExecRequest{Argv: argv, WorkDir: workDir, Timeout: 20 * time.Second})
	if err != nil {
		return s.sandboxError(err)
	}
	// rg：0=有命中，1=无命中，2=出错（缺二进制/正则非法）。
	if res.ExitCode == 1 {
		return ok2("（没有匹配：" + pattern + "）")
	}
	if res.ExitCode == 2 && len(res.Stdout) == 0 {
		return fail(domain.ErrFatal, "grep 执行失败（沙箱缺 ripgrep 或正则非法）："+
			strings.TrimSpace(string(res.Stderr)))
	}
	lines := strings.Split(strings.TrimSpace(string(res.Stdout)), "\n")
	truncated := false
	if len(lines) > 100 {
		lines, truncated = lines[:100], true
	}
	var b strings.Builder
	for _, l := range lines {
		if l == "" {
			continue
		}
		b.WriteString(strings.TrimPrefix(l, "./") + "\n")
	}
	if truncated {
		b.WriteString("…（命中过多，仅列出前 100 条；请缩小 pattern 或指定 path/glob）\n")
	}
	if b.Len() == 0 {
		return ok2("（没有匹配：" + pattern + "）")
	}
	return ok2("### grep " + pattern + "\n" + b.String())
}

func (s *Service) fsWrite(ctx context.Context, ref ports.WorkspaceRef, args map[string]any) CallResult {
	rel, res, ok := s.resolvePath(ctx, ref, args["path"])
	if !ok {
		return res
	}
	content := asString(args["content"])
	if err := s.Box.WriteFile(ctx, ref, rel, []byte(content)); err != nil {
		return s.sandboxError(err)
	}
	return ok2(fmt.Sprintf("已写入 %s（%d 字节，%d 行）", rel, len(content), countLines(content)))
}

func (s *Service) fsEdit(ctx context.Context, ref ports.WorkspaceRef, args map[string]any) CallResult {
	rel, res, ok := s.resolvePath(ctx, ref, args["path"])
	if !ok {
		return res
	}
	oldStr := asString(args["old_string"])
	newStr := asString(args["new_string"])
	replaceAll, _ := args["replace_all"].(bool)

	current, err := s.Box.ReadFile(ctx, ref, rel)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return fail(domain.ErrBusiness, "文件不存在："+rel)
		}
		if errors.Is(err, domain.ErrTooLarge) {
			// 大文件改不了就该说清楚（别让模型反复试同一个文件把熔断点着）。
			return fail(domain.ErrBusiness, err.Error()+"；fs.edit 只支持 ≤4MB 的文件")
		}
		return s.sandboxError(err)
	}
	out, n, err := domain.ApplyEdit(string(current), oldStr, newStr, replaceAll)
	if err != nil {
		var te *domain.ToolError
		if errors.As(err, &te) {
			return fail(te.Kind, te.Msg)
		}
		return fail(domain.ErrBusiness, err.Error())
	}
	if err := s.Box.WriteFile(ctx, ref, rel, []byte(out)); err != nil {
		return s.sandboxError(err)
	}
	return ok2(fmt.Sprintf("已替换 %s 的 %d 处（现 %d 行）", rel, n, countLines(out)))
}

func (s *Service) shellExec(ctx context.Context, ref ports.WorkspaceRef, args map[string]any) CallResult {
	command := asString(args["command"])
	if strings.TrimSpace(command) == "" {
		return fail(domain.ErrBusiness, "缺少参数 command")
	}
	ms := asInt(args["timeout_ms"])
	if ms <= 0 {
		ms = 30000
	}
	if ms > 120000 {
		ms = 120000
	}
	res, err := s.Box.Exec(ctx, ref, ports.ExecRequest{
		// 唯一进 shell 的工具（它本来就是干这个的）：容器本身就是边界（断网/只读根/非 root）。
		Argv:    []string{"sh", "-c", command},
		WorkDir: "/workspace",
		Timeout: time.Duration(ms) * time.Millisecond,
	})
	if err != nil {
		return s.sandboxError(err)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "exit_code=%d", res.ExitCode)
	if res.TimedOut {
		b.WriteString("（命令超时，已强制终止）")
	}
	b.WriteString("\n")
	if len(res.Stdout) > 0 {
		b.WriteString("--- stdout ---\n")
		b.Write(res.Stdout)
		if res.Stdout[len(res.Stdout)-1] != '\n' {
			b.WriteString("\n")
		}
	}
	if len(res.Stderr) > 0 {
		b.WriteString("--- stderr ---\n")
		b.Write(res.Stderr)
	}
	out := b.String()
	if res.TimedOut {
		// 超时是可重试的瞬态（不是参数错）：让 runtime 的只读重试/熔断策略生效。
		return CallResult{Content: []byte(out), IsError: true, ErrorKind: domain.ErrTransient}
	}
	if res.ExitCode != 0 {
		// 非零退出是「命令自己的结果」，交回模型判断（属于业务观察，不是工具故障）。
		return CallResult{Content: []byte(out), IsError: true, ErrorKind: domain.ErrBusiness}
	}
	return ok2(out)
}

// touchSession 落/刷新 cap.workspace_session（同 workspace 只有一行）。
func (s *Service) touchSession(ctx context.Context, req CallRequest, containerID string) {
	if s.Store == nil || req.TenantID == "" || req.WorkspaceID == "" {
		return
	}
	if err := s.Store.UpsertSession(ctx, &ports.Session{
		ID: idgen.New(), TenantID: req.TenantID, WorkspaceID: req.WorkspaceID,
		ContainerID: containerID, Status: "ready",
	}); err != nil {
		// 写失败不阻断工具执行（结果已产生），但 Reaper 会漏掉这个 workspace，必须留 WARN。
		s.Log.Warn("upsert workspace session failed", "workspace", req.WorkspaceID, "err", err)
	}
}

// writeSpill 把完整输出写进工作区（.tool-outputs/<id>.txt）。
func (s *Service) writeSpill(ctx context.Context, req CallRequest, ref string, content []byte) error {
	return s.Box.WriteFile(ctx, ports.WorkspaceRef{TenantID: req.TenantID, WorkspaceID: req.WorkspaceID}, ref, content)
}

// sandboxError 把底层错误映射成四分类：沙箱不可达 = transient，其余 fatal。
// 判定只看 ports.ErrSandboxUnavailable（adapters 负责识别 Docker 的具体症状），
// app 因此不需要认识 Docker（AGENTS §5.3）。
// transient 也要留日志：否则「一直重试一直失败」在审计里只剩一行 error_kind，无从定位。
func (s *Service) sandboxError(err error) CallResult {
	if errors.Is(err, ports.ErrSandboxUnavailable) || errors.Is(err, context.DeadlineExceeded) {
		s.Log.Warn("sandbox unavailable (transient)", "err", err)
		return fail(domain.ErrTransient, "沙箱暂不可用，请稍后重试")
	}
	s.Log.Error("sandbox failure", "err", err)
	return fail(domain.ErrFatal, "沙箱执行失败（请联系管理员）")
}

func (s *Service) audit(ctx context.Context, req CallRequest, res CallResult, durMS int) {
	if s.Store == nil || req.TenantID == "" {
		return
	}
	decision := req.Decision
	if decision == "" {
		decision = "allow"
	}
	if err := s.Store.AppendAudit(ctx, &ports.Audit{
		ID: idgen.New(), TenantID: req.TenantID, RunID: req.RunID, WorkspaceID: req.WorkspaceID,
		ToolName: req.Tool, ArgsHash: argsHash(req.Args), SubjectID: req.SubjectID,
		Decision: decision, ErrorKind: res.ErrorKind, DurationMS: durMS, ArtifactRef: res.ArtifactRef,
		Degraded: res.Degraded,
	}); err != nil {
		// 审计写失败不阻断执行（工具结果已产生），但必须留 WARN。
		s.Log.Warn("append tool audit failed", "run", req.RunID, "tool", req.Tool, "err", err)
	}
}

func fail(kind, msg string) CallResult {
	return CallResult{Content: []byte(msg), IsError: true, ErrorKind: kind}
}

func ok2(msg string) CallResult { return CallResult{Content: []byte(msg)} }

func asString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func asInt(v any) int {
	switch t := v.(type) {
	case float64:
		return int(t)
	case int:
		return t
	case json.Number:
		n, _ := t.Int64()
		return int(n)
	}
	return 0
}

func countLines(s string) int {
	if s == "" {
		return 0
	}
	n := strings.Count(s, "\n")
	if !strings.HasSuffix(s, "\n") {
		n++
	}
	return n
}

func pick(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// argsHash 与 runtime 的 dsl.ArgsHash 同算法（sha256 前 16 位），便于跨服务比对。
func argsHash(args []byte) string {
	sum := sha256.Sum256(args)
	return hex.EncodeToString(sum[:])[:16]
}
