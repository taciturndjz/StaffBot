// Package domain 是能力层的纯逻辑：工具声明、路径规则、文本编辑语义、大输出摘要策略。
// 不 import 任何驱动（pgx/docker/grpc/gin），由 kit/archtest 强制。
package domain

import (
	"errors"
	"fmt"
	"path"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// 工具错误四分类：与 runtime 的 ToolOutcome.Kind、proto ToolResult.error_kind 同一口径。
// business 让模型自愈，transient 可重试，auth fail-closed，fatal 计入熔断。
const (
	ErrNone      = ""
	ErrBusiness  = "business"
	ErrTransient = "transient"
	ErrAuth      = "auth"
	ErrFatal     = "fatal"
)

// WorkspaceRoot 是沙箱内唯一允许 Agent 触碰的目录。
const WorkspaceRoot = "/workspace"

// ToolError 是带分类的执行错误（app 层据此填 ToolResult.error_kind）。
type ToolError struct {
	Kind string
	Msg  string
}

func (e *ToolError) Error() string { return e.Msg }

// Business 是「模型能自己改」的错误：参数不对、锚点不唯一、文件不存在。
func Business(format string, args ...any) *ToolError {
	return &ToolError{Kind: ErrBusiness, Msg: fmt.Sprintf(format, args...)}
}

// Fatal 是不可恢复的执行错误（缺依赖、容器崩了）。
func Fatal(format string, args ...any) *ToolError {
	return &ToolError{Kind: ErrFatal, Msg: fmt.Sprintf(format, args...)}
}

// Tool 是 6 大 ACI 工具之一。
//
// ReadOnly / Write / Untrusted 是 runtime 侧「只读并行、熔断提示、注入边界」的唯一事实源，
// 通过 ToolInfo 透传给 runtime（判定看语义，不看工具名）。
type Tool struct {
	Name        string
	Description string
	Schema      string
	ReadOnly    bool
	Write       bool
	Untrusted   bool
}

// CategorySandbox 是 ToolInfo.category 的取值（Stage C 只有沙箱工具）。
const CategorySandbox = "sandbox"

// Tools 返回内置沙箱工具清单（顺序稳定，便于测试与前端排序）。
func Tools() []Tool {
	obj := func(props string, required ...string) string {
		req := ""
		if len(required) > 0 {
			quoted := make([]string, 0, len(required))
			for _, r := range required {
				quoted = append(quoted, `"`+r+`"`)
			}
			req = `,"required":[` + strings.Join(quoted, ",") + `]`
		}
		return `{"type":"object","properties":{` + props + `}` + req + `}`
	}
	return []Tool{
		{Name: "fs.read", ReadOnly: true, Untrusted: true,
			Description: "读取工作区内的文本文件（带行号）。大文件用 offset/limit 分页，单次最多 2000 行。",
			Schema: obj(`"path":{"type":"string","description":"相对 /workspace 的路径"}`+
				`,"offset":{"type":"integer","description":"起始行号（1 起）"}`+
				`,"limit":{"type":"integer","description":"读取行数，默认 400，上限 2000"}`, "path")},
		{Name: "fs.glob", ReadOnly: true, Untrusted: true,
			Description: "按 glob 匹配工作区文件，按修改时间倒序返回（最多 200 条）。",
			Schema: obj(`"pattern":{"type":"string","description":"如 *.go / src/* / *"}`+
				`,"path":{"type":"string","description":"限定子目录，默认工作区根"}`, "pattern")},
		{Name: "fs.grep", ReadOnly: true, Untrusted: true,
			Description: "在工作区内按正则搜索文件内容，返回 文件:行号:文本（最多 100 条命中）。",
			Schema: obj(`"pattern":{"type":"string","description":"ripgrep 正则"}`+
				`,"path":{"type":"string","description":"限定子目录，默认工作区根"}`+
				`,"glob":{"type":"string","description":"文件名过滤，如 *.py"}`, "pattern")},
		{Name: "fs.write", Write: true,
			Description: "写入（覆盖）工作区内文件，自动创建父目录，返回字节数与行数。",
			Schema: obj(`"path":{"type":"string"}`+`,"content":{"type":"string"}`,
				"path", "content")},
		{Name: "fs.edit", Write: true,
			Description: "按精确文本锚点替换文件内容。old_string 必须唯一命中（或显式 replace_all）。",
			Schema: obj(`"path":{"type":"string"}`+
				`"old_string":{"type":"string","description":"要替换的原文（需唯一命中）"}`+
				`"new_string":{"type":"string","description":"替换后的内容"}`+
				`"replace_all":{"type":"boolean","description":"允许替换全部命中"}`,
				"path", "old_string", "new_string")},
		{Name: "shell.exec", Write: true, Untrusted: true,
			Description: "在工作区内执行 shell 命令（沙箱断网、只读根文件系统），返回退出码与输出。",
			Schema: obj(`"command":{"type":"string"}`+
				`"timeout_ms":{"type":"integer","description":"默认 30000，上限 120000"}`, "command")},
	}
}

// ToolByName 取工具声明（不存在返回 false：未知工具一律当作不可执行）。
func ToolByName(name string) (Tool, bool) {
	for _, t := range Tools() {
		if t.Name == name {
			return t, true
		}
	}
	return Tool{}, false
}

// CleanRelPath 把模型给的路径归一化到「相对 /workspace」的形式，并挡掉一切逃逸写法。
//
// 纯词法校验：`..` 段、绝对路径、NUL 一律拒绝；符号链接逃逸由容器内 realpath 兜底
// （见 app.Service.resolvePath）——词法校验挡不住 symlink，两层缺一不可。
func CleanRelPath(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", Business("缺少参数 path")
	}
	if strings.ContainsRune(p, 0) {
		return "", Business("路径不能包含 NUL 字符")
	}
	if strings.HasPrefix(p, "/") {
		if !strings.HasPrefix(p, WorkspaceRoot) {
			return "", Business("路径必须位于工作区 %s 内，收到 %q", WorkspaceRoot, p)
		}
		// 允许显式写 /workspace/xxx：剥掉前缀后按相对路径处理。
		p = strings.TrimPrefix(p, WorkspaceRoot)
	}
	// 任何 `..` 段一律拒绝（而不是归一化后放行）：`../etc/passwd` 归一化后落在
	// `/workspace/etc/passwd` 虽然没真逃出去，但那是「模型以为在读 /etc」的语义陷阱，
	// 而且这种写法在 99% 的情况下就是逃逸尝试。宁可直接拒。
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return "", Business("路径不能包含 ..（禁止越出工作区 %s）", WorkspaceRoot)
		}
	}
	cleaned := path.Clean("/" + p) // 先钉在根上，避免起点被相对路径带偏
	cleaned = strings.TrimPrefix(cleaned, "/")
	if cleaned == "" || cleaned == "." {
		return "", Business("路径必须是具体文件或目录")
	}
	return cleaned, nil
}

// ApplyEdit 是 fs.edit 的纯语义：精确锚点替换。
// 零命中 → business（让模型重新读文件后再改）；多命中且不允许 replace_all → business（不允许猜）。
func ApplyEdit(content, oldStr, newStr string, replaceAll bool) (out string, replaced int, err error) {
	if oldStr == "" {
		return "", 0, Business("old_string 不能为空（要替换什么？）")
	}
	n := strings.Count(content, oldStr)
	if n == 0 {
		return "", 0, Business("old_string 在文件里找不到，请先用 fs.read 确认原文（注意缩进与换行）")
	}
	if n > 1 && !replaceAll {
		return "", 0, Business("old_string 命中 %d 处，不唯一；请把上下文写长一些，或显式设置 replace_all=true", n)
	}
	if replaceAll {
		return strings.ReplaceAll(content, oldStr, newStr), n, nil
	}
	return strings.Replace(content, oldStr, newStr, 1), 1, nil
}

// IsBinary 判断前 8KB 是否含 NUL（文本文件几乎不会有）。
func IsBinary(data []byte) bool {
	head := data
	if len(head) > 8192 {
		head = head[:8192]
	}
	for _, b := range head {
		if b == 0 {
			return true
		}
	}
	return false
}

// ReadWindows 是 fs.read 的分页语义：1 起算的行窗口 + 硬上限。
const (
	ReadDefaultLines = 400
	ReadMaxLines     = 2000
	ReadMaxBytes     = 256 * 1024
)

// SliceLines 按 1 起算的行窗口切文本，返回带行号的正文与「是否还有更多」。
func SliceLines(content string, offset, limit int) (string, int, bool) {
	if offset <= 0 {
		offset = 1
	}
	if limit <= 0 {
		limit = ReadDefaultLines
	}
	if limit > ReadMaxLines {
		limit = ReadMaxLines
	}
	lines := strings.Split(content, "\n")
	// 末尾换行会产生一个空元素，不算一行。
	if n := len(lines); n > 0 && lines[n-1] == "" {
		lines = lines[:n-1]
	}
	total := len(lines)
	start := offset - 1
	if start >= total {
		return "", total, false
	}
	end := start + limit
	if end > total {
		end = total
	}
	var b strings.Builder
	for i := start; i < end; i++ {
		b.WriteString(strconv.Itoa(i + 1))
		b.WriteString("\t")
		b.WriteString(lines[i])
		b.WriteString("\n")
	}
	body := b.String()
	if len(body) > ReadMaxBytes {
		// 按 rune 边界退回，避免把多字节字符切成半个（非法 UTF-8 会污染整段上下文）。
		cut := ReadMaxBytes
		for cut > 0 && !utf8.RuneStart(body[cut]) {
			cut--
		}
		body = body[:cut] + "\n…（本次读取已达字节上限，请用 offset 继续）\n"
	}
	return body, total, end < total
}

// SpillThreshold 是「大输出落盘」的阈值：与 runtime 的 ToolOutputLimit 对齐（16KB）。
const SpillThreshold = 16 * 1024

// SpillPreview 返回首尾预览（各 keep 字节），中间用引用提示占位。
func SpillPreview(output, ref string, keep int) string {
	if keep <= 0 {
		keep = 2000
	}
	r := []rune(output)
	if len(r) <= keep*2 {
		return "（输出较长，完整内容见 " + ref + "）\n" + output
	}
	head := string(r[:keep])
	tail := string(r[len(r)-keep:])
	return head + "\n…（中间 " + strconv.Itoa(len(r)-keep*2) + " 字已省略；完整内容见 " +
		ref + "，可用 fs.read 分页查看）…\n" + tail
}

// SpillRef 是大输出落盘后的沙箱内路径（相对 /workspace）：`/workspace/.tool-outputs/<id>.txt`。
func SpillRef(callID string) string {
	return ".tool-outputs/" + sanitizeID(callID) + ".txt"
}

// sanitizeID 只保留字母数字与 -_，防止 call_id 里混入路径分隔或 `..`。
func sanitizeID(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "out"
	}
	return b.String()
}

// SortByMtimeDesc 供 fs.glob 排序（find 输出里带 %T@ 时间戳）。
type FileHit struct {
	Path string
	// Mtime 是 Unix 秒（含小数）；越大越新。
	Mtime float64
}

// SortHits 按修改时间倒序，返回最多 limit 条。
func SortHits(hits []FileHit, limit int) []FileHit {
	sort.Slice(hits, func(i, j int) bool { return hits[i].Mtime > hits[j].Mtime })
	if limit > 0 && len(hits) > limit {
		hits = hits[:limit]
	}
	return hits
}

// ErrNotFound 让 app 层区分「文件不存在」与「执行失败」。
var ErrNotFound = errors.New("not found")

// ErrTooLarge 表示文件超过单次读取上限（模型应改用 shell.exec 分段处理）。
var ErrTooLarge = errors.New("file too large")
