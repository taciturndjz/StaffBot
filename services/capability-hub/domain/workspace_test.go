package domain

import (
	"strings"
	"testing"
)

// 文件名清洗是「路径穿越」的第一道门：只留 basename。
func TestSanitizeFilenameRejectsTraversal(t *testing.T) {
	cases := map[string]string{
		"../../etc/passwd":   "passwd",
		"/etc/passwd":        "passwd",
		`C:\Windows\win.ini`: "win.ini",
		"a/b/../../c.csv":    "c.csv",
		"正常文件.csv":           "正常文件.csv",
		"  空格.txt  ":         "空格.txt",
	}
	for in, want := range cases {
		got, err := SanitizeFilename(in)
		if err != nil || got != want {
			t.Fatalf("%q 应清洗为 %q，得到 %q (%v)", in, want, got, err)
		}
	}
	// NUL/控制字符会被清洗掉（"a\x00b" → "ab" 仍安全）；真正的拒绝条件是「清洗后为空」或「纯点名」。
	for _, in := range []string{"", "   ", ".", "..", "\x00", "\x01\x02"} {
		if got, err := SanitizeFilename(in); err == nil {
			t.Fatalf("%q 必须被拒绝，得到 %q", in, got)
		}
	}
	// 超长截断到 128 字符。
	long := strings.Repeat("字", 300) + ".txt"
	got, err := SanitizeFilename(long)
	if err != nil || len([]rune(got)) != MaxFilenameRunes {
		t.Fatalf("超长应截断到 %d: %d", MaxFilenameRunes, len([]rune(got)))
	}
}

func TestUniqueName(t *testing.T) {
	used := map[string]bool{}
	if got := UniqueName("a.csv", used); got != "a.csv" {
		t.Fatalf("首个不需要改: %q", got)
	}
	if got := UniqueName("a.csv", used); got != "a_1.csv" {
		t.Fatalf("同名应加序号: %q", got)
	}
	if got := UniqueName("a.csv", used); got != "a_2.csv" {
		t.Fatalf("第三个应加 2: %q", got)
	}
	// 无扩展名
	u2 := map[string]bool{}
	UniqueName("README", u2)
	if got := UniqueName("README", u2); got != "README_1" {
		t.Fatalf("无扩展名应追加序号: %q", got)
	}
}

func TestIsProtectedWorkspacePath(t *testing.T) {
	for _, p := range []string{".git/config", "node_modules/x/y.js", ".tool-outputs/c1.txt", "a/.sb-base/x"} {
		if !IsProtectedWorkspacePath(p) {
			t.Fatalf("%q 必须被视为内部路径", p)
		}
	}
	for _, p := range []string{"src/main.go", "outputs/report.md", "a/b.txt"} {
		if IsProtectedWorkspacePath(p) {
			t.Fatalf("%q 不应被当作内部路径", p)
		}
	}
}
