package app

import (
	"context"
	"errors"
	"io"
	"strings"

	"staffbot/kit/idgen"
	"staffbot/kit/objstore"
	"staffbot/services/control-plane/domain"
)

// WorkspaceFiles 是控制面的工作区文件端口（实现在 adapters/capclient）。
type WorkspaceFiles interface {
	SyncInputs(ctx context.Context, tenantID, workspaceID string, files []WorkspaceFileRef) (paths, skipped []string, err error)
	CollectOutputs(ctx context.Context, tenantID, workspaceID, runID string) ([]WorkspaceFileRef, []string, error)
}

// WorkspaceFileRef 是对象存储里的文件引用。
type WorkspaceFileRef struct {
	ObjectKey   string `json:"object_key"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type,omitempty"`
	SizeBytes   int64  `json:"size_bytes,omitempty"`
	SHA256      string `json:"sha256,omitempty"`
}

type FileDigestView struct {
	RelPath   string `json:"rel_path"`
	SHA256    string `json:"sha256"`
	SizeBytes int64  `json:"size_bytes"`
}

type LocalPatchView struct {
	RelPath string `json:"rel_path"`
	Content string `json:"content,omitempty"`
	Delete  bool   `json:"delete,omitempty"`
	SHA256  string `json:"sha256,omitempty"`
}

type FileDiffView struct {
	RelPath     string `json:"rel_path"`
	Status      string `json:"status"`
	BaseSHA256  string `json:"base_sha256,omitempty"`
	NewSHA256   string `json:"new_sha256,omitempty"`
	UnifiedDiff string `json:"unified_diff,omitempty"`
	NewContent  string `json:"new_content,omitempty"`
	IsBinary    bool   `json:"is_binary,omitempty"`
	Truncated   bool   `json:"truncated,omitempty"`
	SizeBytes   int64  `json:"size_bytes,omitempty"`
}

// UploadWorkspaceFile 保存一个上传附件到对象存储的租户隔离前缀。
// 大小限制在读的时候兜（io.LimitReader）：Content-Length 可以是伪造的。
func (s *Service) UploadWorkspaceFile(ctx context.Context, p domain.Principal, filename string, r io.Reader, contentType string) (*WorkspaceFileRef, error) {
	if s.Objects == nil {
		return nil, Err(503, "SB-CAP-1010", "对象存储未启用（未配置 SB_OBJSTORE_DIR）")
	}
	// 不加 PermEmployeeCreate：任何已登录租户成员都能给自己的聊天挂附件。
	// 租户隔离由 key 前缀（objstore.TenantKey）保证，大小上限在读侧兜。
	name := sanitizeUploadName(filename)
	if name == "" {
		return nil, Err(422, "SB-CAP-1011", "文件名不合法")
	}
	key := objstore.TenantKey(p.TenantID, "uploads", idgen.New(), name)
	meta, err := s.Objects.Put(ctx, key, r, -1, contentType)
	if err != nil {
		if errors.Is(err, objstore.ErrInvalidKey) {
			return nil, Err(422, "SB-CAP-1012", "附件超过 20MB 或内容非法")
		}
		return nil, Err(503, "SB-CAP-1013", "附件保存失败")
	}
	s.audit(ctx, p, "workspace.file.upload", "workspace_file", meta.Key, "allow",
		map[string]any{"size": meta.Size, "sha256": meta.SHA256})
	return &WorkspaceFileRef{
		ObjectKey: meta.Key, Filename: name, ContentType: contentType,
		SizeBytes: meta.Size, SHA256: meta.SHA256,
	}, nil
}

// DownloadWorkspaceFile 打开对象（**强校验租户前缀**：跨租户一律 ErrNotFound）。
func (s *Service) DownloadWorkspaceFile(ctx context.Context, p domain.Principal, key string) (io.ReadCloser, objstore.Meta, error) {
	if s.Objects == nil {
		return nil, objstore.Meta{}, Err(503, "SB-CAP-1010", "对象存储未启用")
	}
	// 顺序很重要：先判租户归属（不泄露 key 是否存在），再判 key 合法性。
	if !objstore.BelongsToTenant(key, p.TenantID) {
		return nil, objstore.Meta{}, ErrNotFound
	}
	if err := objstore.ValidateKey(key); err != nil {
		return nil, objstore.Meta{}, ErrNotFound
	}
	rc, meta, err := s.Objects.Get(ctx, key)
	if err != nil {
		if errors.Is(err, objstore.ErrNotFound) {
			return nil, objstore.Meta{}, ErrNotFound
		}
		return nil, objstore.Meta{}, Err(503, "SB-CAP-1014", "读取文件失败")
	}
	return rc, meta, nil
}

// sanitizeUploadName 把上传文件名收敛成安全的一段名字（去掉目录段、限制长度）。
func sanitizeUploadName(raw string) string {
	name := strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." {
		return ""
	}
	r := []rune(name)
	if len(r) > 128 {
		r = r[:128]
	}
	return string(r)
}
