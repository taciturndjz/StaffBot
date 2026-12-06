package domain

import (
	"strings"
	"unicode"
)

// 工作区文件处理的硬上限（都写在这里，避免散落到多个服务里各定一套）。
const (
	// MaxAttachmentBytes 是单个附件上限（20MB，与 objstore.MaxObjectBytes 一致）。
	MaxAttachmentBytes = 20 << 20
	// MaxInputFiles 是单次同步的附件数量上限。
	MaxInputFiles = 5
	// MaxOutputFiles 是单次回收的产物数量上限。
	MaxOutputFiles = 10
	// MaxSyncFiles 是 E2 单次本地同步的文件数上限。
	MaxSyncFiles = 200
	// MaxSyncFileBytes 是 E2 单文件上限（2MB）。
	MaxSyncFileBytes = 2 << 20
	// MaxFilenameRunes 是文件名字符数上限。
	MaxFilenameRunes = 128
)

// SanitizeFilename 把外部文件名收敛成一个安全的 basename。
//
// 只保留 basename 是核心：`../../x.sh`、`/etc/passwd`、`C:\Windows\x` 都必须退化成
// 一个普通文件名（或直接拒绝为空），绝不允许路径分隔符进入工作区路径拼接。
func SanitizeFilename(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", Business("文件名为空")
	}
	// 反斜杠也是分隔符（Windows/攻击者常用）。
	name = strings.ReplaceAll(name, "\\", "/")
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	name = strings.TrimSpace(name)
	// 去掉控制字符与 NUL；保留空格/中文/点/中划线。
	name = strings.Map(func(r rune) rune {
		if r == 0 || unicode.IsControl(r) {
			return -1
		}
		return r
	}, name)
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." {
		return "", Business("文件名不合法（清洗后为空）")
	}
	// 隐藏文件也无所谓（.env 是用户的文件），但不能是纯点。
	if len([]rune(name)) > MaxFilenameRunes {
		r := []rune(name)
		name = string(r[:MaxFilenameRunes])
	}
	return name, nil
}

// UniqueName 处理同名冲突：`a.csv` → `a_1.csv`（按给定已用集合）。
// 不用随机后缀：模型/用户需要能从路径认出是哪个文件。
func UniqueName(name string, used map[string]bool) string {
	if !used[name] {
		used[name] = true
		return name
	}
	base, ext := splitExt(name)
	for i := 1; i < 1000; i++ {
		cand := base + "_" + itoa(i) + ext
		if !used[cand] {
			used[cand] = true
			return cand
		}
	}
	cand := base + "_" + itoa(len(used)) + ext
	used[cand] = true
	return cand
}

func splitExt(name string) (string, string) {
	if i := strings.LastIndex(name, "."); i > 0 {
		return name[:i], name[i:]
	}
	return name, ""
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

// IsProtectedWorkspacePath 判断相对路径是否属于「内部目录」（本地同步/回收都必须跳过）。
func IsProtectedWorkspacePath(rel string) bool {
	rel = strings.TrimPrefix(rel, "/")
	for _, seg := range strings.Split(rel, "/") {
		switch seg {
		case ".git", "node_modules", ".tool-outputs", ".sb-base":
			return true
		}
	}
	return false
}

// IsBinaryContent 判断内容是否二进制（含 NUL 即视为二进制）。
// 与 aci.go 的 IsBinary 同一语义，独立命名便于工作区路径复用。
func IsBinaryContent(data []byte) bool {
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
