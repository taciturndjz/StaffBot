package domain

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// 路径逃逸是沙箱的第一道门：词法层必须挡住 `..`、绝对路径、NUL。
func TestCleanRelPathRejectsEscapes(t *testing.T) {
	bad := []string{
		"", " ", "../etc/passwd", "a/../../etc/passwd", "/etc/passwd",
		"/tmp/x", "a\x00b", ".", "./",
	}
	for _, in := range bad {
		if got, err := CleanRelPath(in); err == nil {
			t.Fatalf("%q 必须被拒绝，却得到 %q", in, got)
		}
	}
	ok := map[string]string{
		"a.txt":               "a.txt",
		"./a.txt":             "a.txt",
		"src/main.go":         "src/main.go",
		"/workspace/a.txt":    "a.txt",
		"/workspace/src/x.go": "src/x.go",
		"a//b":                "a/b",
	}
	for in, want := range ok {
		got, err := CleanRelPath(in)
		if err != nil || got != want {
			t.Fatalf("%q 应归一化为 %q，得到 %q (%v)", in, want, got, err)
		}
	}
}

// fs.edit 的三种语义：零命中、多命中（默认拒绝）、replace_all。
func TestApplyEditSemantics(t *testing.T) {
	content := "a=1\nb=2\na=1\n"

	if _, _, err := ApplyEdit(content, "c=3", "d=4", false); err == nil ||
		!strings.Contains(err.Error(), "找不到") {
		t.Fatalf("零命中必须报 business，得到 %v", err)
	}
	if _, _, err := ApplyEdit(content, "a=1", "a=9", false); err == nil ||
		!strings.Contains(err.Error(), "不唯一") {
		t.Fatalf("多命中且未开 replace_all 必须拒绝，得到 %v", err)
	}
	out, n, err := ApplyEdit(content, "a=1", "a=9", true)
	if err != nil || n != 2 {
		t.Fatalf("replace_all 应替换 2 处: n=%d err=%v", n, err)
	}
	if strings.Contains(out, "a=1") || strings.Count(out, "a=9") != 2 {
		t.Fatalf("替换结果不对: %q", out)
	}
	// 唯一命中时只替换一处，且不动其它内容。
	out, n, err = ApplyEdit("x\ny=1\nz\n", "y=1", "y=2", false)
	if err != nil || n != 1 || out != "x\ny=2\nz\n" {
		t.Fatalf("唯一命中替换错误: %q n=%d err=%v", out, n, err)
	}
	// 空 old_string 是危险输入（会把 "" 插满全文），必须拒绝。
	if _, _, err := ApplyEdit(content, "", "x", true); err == nil {
		t.Fatal("old_string 为空必须拒绝")
	}
	// 错误分类必须是 business（模型能自愈），不是 fatal。
	var te *ToolError
	if _, _, err := ApplyEdit(content, "nope", "x", false); err != nil {
		if ok := asToolError(err, &te); !ok || te.Kind != ErrBusiness {
			t.Fatalf("应是 business 分类: %v", err)
		}
	}
}

func asToolError(err error, out **ToolError) bool {
	te, ok := err.(*ToolError)
	if ok {
		*out = te
	}
	return ok
}

func TestSliceLinesWindow(t *testing.T) {
	content := "l1\nl2\nl3\nl4\nl5\n"
	body, total, more := SliceLines(content, 2, 2)
	if total != 5 || !more {
		t.Fatalf("总数/更多标记错误: total=%d more=%v", total, more)
	}
	if body != "2\tl2\n3\tl3\n" {
		t.Fatalf("行号窗口错误: %q", body)
	}
	// offset 越界：返回空正文但不报错（让模型自己调整）。
	if body, _, more := SliceLines(content, 99, 10); body != "" || more {
		t.Fatalf("越界应返回空正文: %q more=%v", body, more)
	}
	// limit 上限被夹紧到 2000 行。
	big := strings.Repeat("x\n", 5000)
	body, _, _ = SliceLines(big, 1, 99999)
	if n := strings.Count(body, "\n"); n != ReadMaxLines {
		t.Fatalf("limit 应夹到 %d 行，实际 %d", ReadMaxLines, n)
	}
}

func TestIsBinary(t *testing.T) {
	if IsBinary([]byte("普通文本\n第二行")) {
		t.Fatal("文本不应判为二进制")
	}
	if !IsBinary([]byte("abc\x00def")) {
		t.Fatal("含 NUL 必须判为二进制")
	}
}

// 大输出：首尾保留 + 中间指向落盘引用（不是虚假的「已截断」）。
func TestSpillPreviewKeepsHeadAndTailWithRef(t *testing.T) {
	long := strings.Repeat("甲", 5000)
	got := SpillPreview(long, "/workspace/.tool-outputs/c1.txt", 100)
	if !strings.HasPrefix(got, "甲甲") || !strings.Contains(got, ".tool-outputs/c1.txt") {
		t.Fatalf("预览应保留头部并给出引用: %q", got[:60])
	}
	if !strings.Contains(got, "已省略") {
		t.Fatal("必须说明中间被省略")
	}
	// 参考路径只保留安全字符：call_id 混入 ../ 也必须退化成「.tool-outputs 下的单个文件名」。
	if ref := SpillRef("../../etc/passwd"); strings.Count(ref, "/") != 1 || strings.Contains(ref, "..") {
		t.Fatalf("SpillRef 必须清洗 call_id（不得出现多余分隔符或 ..）: %q", ref)
	}
	if ref := SpillRef("call_1-2"); ref != ".tool-outputs/call_1-2.txt" {
		t.Fatalf("正常 call_id 不应被改写: %q", ref)
	}
}

func TestToolsCatalogShape(t *testing.T) {
	all := Tools()
	if len(all) != 6 {
		t.Fatalf("应有 6 个 ACI 工具，实际 %d", len(all))
	}
	write := map[string]bool{}
	readonly := map[string]bool{}
	untrusted := map[string]bool{}
	for _, tl := range all {
		if tl.Schema == "" || tl.Description == "" {
			t.Fatalf("%s 缺 schema/描述（会让模型无从调用）", tl.Name)
		}
		if tl.Write {
			write[tl.Name] = true
		}
		if tl.ReadOnly {
			readonly[tl.Name] = true
		}
		if tl.Untrusted {
			untrusted[tl.Name] = true
		}
		if tl.ReadOnly && tl.Write {
			t.Fatalf("%s 不能同时只读与写", tl.Name)
		}
	}
	for _, n := range []string{"fs.write", "fs.edit", "shell.exec"} {
		if !write[n] {
			t.Fatalf("%s 必须标记为写工具（否则会被并行/重试）", n)
		}
		if readonly[n] {
			t.Fatalf("%s 绝不能标为只读（写工具永不自动重试）", n)
		}
	}
	for _, n := range []string{"fs.read", "fs.glob", "fs.grep"} {
		if !readonly[n] || !untrusted[n] {
			t.Fatalf("%s 应只读 + untrusted（内容来自工作区=外部数据）", n)
		}
	}
	if _, ok := ToolByName("nope"); ok {
		t.Fatal("未知工具不应命中")
	}
}

// SortHits 按 mtime 倒序并截断（fs.glob 的「最新优先」语义）。
func TestSortHits(t *testing.T) {
	hits := []FileHit{{Path: "a", Mtime: 1}, {Path: "b", Mtime: 3}, {Path: "c", Mtime: 2}}
	got := SortHits(hits, 2)
	if len(got) != 2 || got[0].Path != "b" || got[1].Path != "c" {
		t.Fatalf("排序/截断错误: %+v", got)
	}
}

// 字节上限截断必须落在 rune 边界：否则模型收到的是一段非法 UTF-8。
func TestSliceLinesByteCapKeepsRunes(t *testing.T) {
	// 2000 行 × 750 字节（约 1.5MB）远超 256KB 字节上限；
	// 用汉字保证「按字节截断」必然切在多字节字符中间（不处理就是非法 UTF-8）。
	line := strings.Repeat("汉字", 125)
	var b strings.Builder
	for i := 0; i < ReadMaxLines; i++ {
		b.WriteString(line + "\n")
	}
	body, _, _ := SliceLines(b.String(), 1, ReadMaxLines)
	if !utf8.ValidString(body) {
		t.Fatal("截断后必须是合法 UTF-8（不能切半个汉字）")
	}
	if !strings.Contains(body, "字节上限") {
		t.Fatal("必须说明已达字节上限")
	}
	if len(body) > ReadMaxBytes+200 {
		t.Fatalf("截断后不应继续膨胀: %d", len(body))
	}
}
