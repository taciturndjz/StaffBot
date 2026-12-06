// Package objstore 是对象存储的纯基础设施（零业务依赖，由 kit/archtest 守卫）。
//
// 默认后端是本地文件系统（SB_OBJSTORE_DIR，compose 里是多个服务共享的命名卷）：
// 本机镜像源拉不到 MinIO 时也必须能跑通全栈，不能因为「测试专用依赖」把主链路卡死。
// S3 兼容后端走 SB_OBJSTORE_BACKEND=s3（OpenStore → NewS3；配不全即明确报错，禁止假成功）。
// 生产多副本必须 s3：local 的目录不跨副本/跨机共享。
package objstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
)

// ErrNotFound 表示对象不存在（调用方据此回 404，不泄露存在性给他人）。
var ErrNotFound = errors.New("object not found")

// ErrInvalidKey 表示 key 不合规（穿越、绝对路径、控制字符、超限）。
var ErrInvalidKey = errors.New("invalid object key")

// ErrTooLarge 表示对象超过 MaxObjectBytes（调用方据此回 413/422，而不是 500）。
var ErrTooLarge = errors.New("object too large")

// Meta 是对象的元信息（不含正文）。
type Meta struct {
	Key         string
	Size        int64
	ContentType string
	SHA256      string
}

// Store 是对象存储端口（Put/Get/Delete/Stat/List）。
type Store interface {
	// Put 写入对象；size<0 表示未知（读到 EOF 为止），实现仍然强制上限。
	Put(ctx context.Context, key string, r io.Reader, size int64, contentType string) (Meta, error)
	Get(ctx context.Context, key string) (io.ReadCloser, Meta, error)
	Delete(ctx context.Context, key string) error
	// Stat 只取元信息（下载前判断大小/存在性，不必把正文读进来）。
	Stat(ctx context.Context, key string) (Meta, error)
	// ListLimit 列出某个前缀下的对象（只给运维用：用量统计）。
	// limit<=0 不限量；truncated=true 表示「还有更多但已够 limit」。
	ListLimit(ctx context.Context, prefix string, limit int) (items []Meta, truncated bool, err error)
	// Walk 流式遍历（迁移用）：内存恒为「一页 / 一棵子树」，不把清单全量塞进切片。
	// fn 返回错误即中止（迁移用它把取消传下去）。
	Walk(ctx context.Context, prefix string, fn func(Meta) error) error
}

// MaxObjectBytes 是单个对象的上限（20MB，与附件上限一致）。
const MaxObjectBytes = 20 << 20

// ValidateKey 是 key 的唯一校验：拒绝空串、绝对路径、`..`、反斜杠、控制字符。
// 这一层必须在「所有后端」之前生效——本地后端会把它拼进文件路径，漏了就是任意文件读写。
func ValidateKey(key string) error {
	if key == "" {
		return fmt.Errorf("%w: 空 key", ErrInvalidKey)
	}
	if len(key) > 512 {
		return fmt.Errorf("%w: key 过长（>512）", ErrInvalidKey)
	}
	if strings.HasPrefix(key, "/") {
		return fmt.Errorf("%w: 不允许绝对路径 %q", ErrInvalidKey, key)
	}
	// 控制字符（NUL / LF / CR / BS 等）一律拒绝：以前靠「URL 里带控制字符会让
	// newRequest 失败」兜着，改成逐字节转义后这层没了，必须在 key 校验这里显式拦掉
	// （所有后端共享同一道门）。
	for i := 0; i < len(key); i++ {
		if key[i] < 0x20 || key[i] == 0x7f {
			return fmt.Errorf("%w: 含控制字符 %q", ErrInvalidKey, key)
		}
	}
	if strings.Contains(key, "\\") {
		return fmt.Errorf("%w: 含反斜杠 %q", ErrInvalidKey, key)
	}
	for _, seg := range strings.Split(key, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("%w: 非法路径段 %q", ErrInvalidKey, key)
		}
	}
	// 双保险：Clean 之后必须与原值一致（防 `a//b`、`a/./b` 这类绕法）。
	if path.Clean(key) != key {
		return fmt.Errorf("%w: key 未规范化 %q", ErrInvalidKey, key)
	}
	return nil
}

// TenantKey 拼「租户隔离前缀」的 key：所有写入都必须经过它，
// 这样下载侧的 BelongsToTenant 校验才有意义。
func TenantKey(tenantID, kind, sub, filename string) string {
	segs := []string{"tenants", tenantID, kind}
	if sub != "" {
		segs = append(segs, sub)
	}
	segs = append(segs, filename)
	return path.Join(segs...)
}

// BelongsToTenant 判断 key 是否属于该租户（下载/同步入口的强制校验）。
func BelongsToTenant(key, tenantID string) bool {
	if tenantID == "" {
		return false
	}
	return strings.HasPrefix(key, "tenants/"+tenantID+"/")
}

// Enabled 回答「这套参数算不算配了对象存储」：s3 只要指定 backend 就算（配错让启动失败，不吞）；
// local 必须有目录。
func (o Options) Enabled() bool {
	if strings.EqualFold(o.Backend, "s3") {
		return true
	}
	return o.Dir != ""
}
