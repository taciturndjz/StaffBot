package objstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Local 是基于本地目录的对象存储（默认后端）。
//
// 写入用「临时文件 + os.Rename」保证原子：读者永远看不到半个文件
// （容器重启/进程被杀在写一半时尤其重要）。
type Local struct {
	root string
	mu   sync.Mutex
}

// NewLocal 建立本地后端；root 为空即报错（禁止「默认写到当前目录」这种隐患）。
func NewLocal(root string) (*Local, error) {
	if strings.TrimSpace(root) == "" {
		return nil, fmt.Errorf("objstore: 未配置 SB_OBJSTORE_DIR（本地后端必须指定目录）")
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, fmt.Errorf("objstore: 创建目录失败: %w", err)
	}
	return &Local{root: root}, nil
}

// path 把 key 映射到磁盘路径；key 已通过 ValidateKey，这里再做一次前缀断言。
func (l *Local) path(key string) (string, error) {
	if err := ValidateKey(key); err != nil {
		return "", err
	}
	p := filepath.Join(l.root, filepath.FromSlash(key))
	absRoot, err := filepath.Abs(l.root)
	if err != nil {
		return "", err
	}
	absPath, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	// 双保险：Clean + Join 之后仍然必须在 root 之内。
	if absPath != absRoot && !strings.HasPrefix(absPath, absRoot+string(os.PathSeparator)) {
		return "", fmt.Errorf("%w: 越出存储根目录 %q", ErrInvalidKey, key)
	}
	return absPath, nil
}

func (l *Local) metaPath(key string) (string, error) {
	p, err := l.path(key)
	if err != nil {
		return "", err
	}
	return p + ".meta.json", nil
}

// Put 原子写入 + 落 .meta.json。
func (l *Local) Put(_ context.Context, key string, r io.Reader, size int64, contentType string) (Meta, error) {
	p, err := l.path(key)
	if err != nil {
		return Meta{}, err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return Meta{}, err
	}
	l.mu.Lock()
	tmp, err := os.CreateTemp(filepath.Dir(p), ".sb-obj-*")
	l.mu.Unlock()
	if err != nil {
		return Meta{}, err
	}
	tmpName := tmp.Name()
	// Windows 上「打开的文件不能被 Rename」：必须先 Close 再原子改名。
	// defer 只负责清理失败残留（成功路径已 close + rename，Remove 会失败但无害）。
	closed := false
	defer func() {
		if !closed {
			_ = tmp.Close()
		}
		_ = os.Remove(tmpName)
	}()

	// 上限必须在这里挡：Reader 可能来自外部网络（附件/产物），没有 limit 就是 OOM 入口。
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(r, MaxObjectBytes+1))
	if err != nil {
		return Meta{}, err
	}
	if n > MaxObjectBytes {
		return Meta{}, fmt.Errorf("%w: 对象超过 %d 字节上限", ErrInvalidKey, MaxObjectBytes)
	}
	if size >= 0 && n != size {
		return Meta{}, fmt.Errorf("objstore: 声明大小 %d 与实际 %d 不一致", size, n)
	}
	if err := tmp.Sync(); err != nil {
		return Meta{}, err
	}
	if err := tmp.Close(); err != nil {
		return Meta{}, err
	}
	closed = true
	if err := os.Rename(tmpName, p); err != nil {
		return Meta{}, err
	}
	m := Meta{Key: key, Size: n, ContentType: contentType, SHA256: hex.EncodeToString(h.Sum(nil))}
	raw, _ := json.Marshal(m)
	if mp, err := l.metaPath(key); err == nil {
		_ = os.WriteFile(mp, raw, 0o644)
	}
	return m, nil
}

// Get 打开对象正文（调用方负责 Close）。
func (l *Local) Get(ctx context.Context, key string) (io.ReadCloser, Meta, error) {
	m, err := l.Stat(ctx, key)
	if err != nil {
		return nil, Meta{}, err
	}
	p, err := l.path(key)
	if err != nil {
		return nil, Meta{}, err
	}
	f, err := os.Open(p)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, Meta{}, ErrNotFound
		}
		return nil, Meta{}, err
	}
	return f, m, nil
}

// Stat 读 .meta.json；缺失时按实际文件补齐（手工放入的文件仍可读）。
func (l *Local) Stat(_ context.Context, key string) (Meta, error) {
	p, err := l.path(key)
	if err != nil {
		return Meta{}, err
	}
	fi, err := os.Stat(p)
	if err != nil {
		if os.IsNotExist(err) {
			return Meta{}, ErrNotFound
		}
		return Meta{}, err
	}
	if fi.IsDir() {
		return Meta{}, ErrNotFound
	}
	m := Meta{Key: key, Size: fi.Size()}
	if mp, err := l.metaPath(key); err == nil {
		if raw, err := os.ReadFile(mp); err == nil {
			var stored Meta
			if json.Unmarshal(raw, &stored) == nil {
				stored.Key, stored.Size = key, fi.Size()
				return stored, nil
			}
		}
	}
	return m, nil
}

// Delete 删除对象与元信息（不存在不算错，便于幂等清理）。
func (l *Local) Delete(_ context.Context, key string) error {
	p, err := l.path(key)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return err
	}
	if mp, err := l.metaPath(key); err == nil {
		_ = os.Remove(mp)
	}
	return nil
}

// List 列出 root 下某前缀的全部对象（跳过 .meta.json 旁挂与临时文件）。
func (l *Local) ListLimit(ctx context.Context, prefix string, limit int) ([]Meta, bool, error) {
	if prefix != "" {
		if err := ValidateKey(strings.TrimSuffix(prefix, "/")); err != nil {
			return nil, false, err
		}
	}
	// 从 prefix 能落到的最深目录开始扫：不做「整根目录遍历再按前缀过滤」，
	// 存储根下可能有别的租户/别的 kind，白扫一遍既慢又吃 IO。
	root := l.prefixDir(prefix)
	out := []Meta{}
	truncated := false
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(l.root, p)
		if rerr != nil {
			return rerr
		}
		key := filepath.ToSlash(rel)
		if strings.HasSuffix(key, ".meta.json") || strings.HasPrefix(d.Name(), ".sb-obj-") {
			return nil
		}
		if prefix != "" && !strings.HasPrefix(key, prefix) {
			return nil
		}
		m, serr := l.Stat(ctx, key)
		if serr != nil {
			return nil // 并发删除：跳过，不因单个文件失败整次列出
		}
		out = append(out, m)
		if limit > 0 && len(out) > limit {
			truncated = true
			return filepath.SkipAll
		}
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	if truncated {
		out = out[:limit]
	}
	return out, truncated, nil
}

// prefixDir 找出「扫描起点」：prefix 路径上最深的已存在目录。
//
// 必须回退到父目录，不能「不存在就返回空」：prefix 可能是半截名字
// （"tenants/t1/avat" 命中 "tenants/t1/avatars/x.png"），返回空等于漏列对象，
// 而漏列在迁移里就是「以为搬完了」——静默错。
func (l *Local) prefixDir(prefix string) string {
	cur := l.root
	for _, seg := range strings.Split(strings.TrimSuffix(prefix, "/"), "/") {
		if seg == "" {
			continue
		}
		next := filepath.Join(cur, seg)
		if fi, err := os.Stat(next); err == nil && fi.IsDir() {
			cur = next
			continue
		}
		return cur // 该段不存在或不是目录：从父目录起扫，靠前缀过滤收敛
	}
	return cur
}

// Walk 流式遍历前缀下的对象（迁移用）：不把清单聚成切片，内存只跟目录深度相关。
func (l *Local) Walk(ctx context.Context, prefix string, fn func(Meta) error) error {
	if prefix != "" {
		if err := ValidateKey(strings.TrimSuffix(prefix, "/")); err != nil {
			return err
		}
	}
	root := l.prefixDir(prefix)
	return filepath.WalkDir(root, func(p string, d os.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(l.root, p)
		if rerr != nil {
			return rerr
		}
		key := filepath.ToSlash(rel)
		if strings.HasSuffix(key, ".meta.json") || strings.HasPrefix(d.Name(), ".sb-obj-") {
			return nil
		}
		if prefix != "" && !strings.HasPrefix(key, prefix) {
			return nil
		}
		m, serr := l.Stat(ctx, key)
		if serr != nil {
			return nil // 并发删除：跳过（迁移不该因为一个刚被删的文件整体失败）
		}
		return fn(m)
	})
}

// Options 是建 Store 的全部参数：local 只要 Dir；s3 要 Endpoint/Bucket/凭据。
type Options struct {
	Backend string
	Dir     string
	S3      S3Config
}

// OpenStore 按后端类型建 Store。
//   - 空/local → 本地目录（必须配 Dir；只适合单机/dev，多副本共享不了）
//   - s3 → S3 兼容后端（AWS S3 / MinIO / 任何 SigV4 兼容存储；配不全启动即报错）
//
// 两条路都不允许「配了 s3 却静默用本地」这种假成功。
func OpenStore(o Options) (Store, error) {
	switch strings.ToLower(strings.TrimSpace(o.Backend)) {
	case "", "local":
		return NewLocal(o.Dir)
	case "s3":
		s3, err := NewS3(o.S3)
		if err != nil {
			return nil, err
		}
		return s3, nil
	default:
		return nil, fmt.Errorf("objstore: 未知 backend %q", o.Backend)
	}
}

// 编译期断言。
var _ Store = (*Local)(nil)
