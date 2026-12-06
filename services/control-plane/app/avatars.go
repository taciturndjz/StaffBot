package app

import (
	"bytes"
	"context"
	"errors"
	"image"
	_ "image/jpeg" // 注册解码器：DecodeConfig 只认已注册的格式
	_ "image/png"
	"io"
	"path"
	"strings"

	"staffbot/kit/idgen"
	"staffbot/kit/objstore"
	"staffbot/services/control-plane/domain"
)

const (
	// MaxAvatarBytes 是图标体积上限：图标只是装饰，200KB 足够 1024×1024 的 PNG/JPEG。
	MaxAvatarBytes = 200 << 10
	// maxAvatarSide 是长宽上限：挡住「一张 8000×8000 的纯色图」用体积检查混过去。
	maxAvatarSide = 1024
	// avatarKind 是对象 key 的第三段（tenants/<tid>/avatars/<uuid>.<ext>）。
	avatarKind = "avatars"
)

// IsAvatarKey 只放行「租户图标」这一类 key。
//
// 公开读入口（<img> 带不上 Authorization）绝不能读到别的东西：
// tenants/<tid>/uploads/... 是用户的聊天附件与工作区产物，泄露面完全不同。
func IsAvatarKey(key string) bool {
	segs := strings.Split(key, "/")
	if len(segs) != 4 || segs[0] != "tenants" || segs[1] == "" || segs[2] != avatarKind {
		return false
	}
	// 扩展名白名单：挡住本地后端的 .meta.json 旁挂文件（那里有 sha256/content_type）。
	name := segs[3]
	base, ext := name[:len(name)-len(path.Ext(name))], path.Ext(name)
	return base != "" && (ext == ".png" || ext == ".jpg")
}

// UploadAvatar 校验并保存一张图标，返回对象元信息（key 由 TenantKey 拼，天然带租户前缀）。
//
// 校验只看字节本身：客户端 Content-Type 与扩展名都可以撒谎，所以用 image.DecodeConfig
// 真解码；只认 PNG/JPEG（SVG 可内联脚本，一律不收）。
func (s *Service) UploadAvatar(ctx context.Context, p domain.Principal, r io.Reader) (objstore.Meta, error) {
	if s.Objects == nil {
		return objstore.Meta{}, Err(503, "SB-CAP-1010", "对象存储未启用（未配置 SB_OBJSTORE_DIR）")
	}
	raw, err := io.ReadAll(io.LimitReader(r, MaxAvatarBytes+1))
	if err != nil {
		return objstore.Meta{}, Err(422, "SB-CAP-1017", "读取图标内容失败")
	}
	if len(raw) > MaxAvatarBytes {
		return objstore.Meta{}, Err(422, "SB-CAP-1017", "图标不能超过 200KB")
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return objstore.Meta{}, Err(422, "SB-CAP-1017", "图标必须是 PNG 或 JPEG 图片")
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxAvatarSide || cfg.Height > maxAvatarSide {
		return objstore.Meta{}, Err(422, "SB-CAP-1017", "图标长宽不能超过 1024 像素")
	}
	var ext, contentType string
	switch format {
	case "png":
		ext, contentType = "png", "image/png"
	case "jpeg":
		ext, contentType = "jpg", "image/jpeg"
	default:
		return objstore.Meta{}, Err(422, "SB-CAP-1017", "图标必须是 PNG 或 JPEG 图片")
	}

	key := objstore.TenantKey(p.TenantID, avatarKind, "", idgen.New()+"."+ext)
	meta, err := s.Objects.Put(ctx, key, bytes.NewReader(raw), int64(len(raw)), contentType)
	if err != nil {
		s.Log.Warn("avatar put failed", "err", err)
		return objstore.Meta{}, Err(503, "SB-CAP-1018", "图标保存失败")
	}
	s.audit(ctx, p, "avatar.upload", "avatar", meta.Key, "allow",
		map[string]any{"size": meta.Size, "sha256": meta.SHA256})
	return meta, nil
}

// OpenAvatar 打开一张图标（公开入口：靠不可猜测的 key + IsAvatarKey 白名单）。
// 任何非头像 key、跨服务路径、非法 key 一律 ErrNotFound，不泄露存在性。
func (s *Service) OpenAvatar(ctx context.Context, key string) (io.ReadCloser, objstore.Meta, error) {
	if s.Objects == nil {
		return nil, objstore.Meta{}, Err(503, "SB-CAP-1010", "对象存储未启用")
	}
	if objstore.ValidateKey(key) != nil || !IsAvatarKey(key) {
		return nil, objstore.Meta{}, ErrNotFound
	}
	rc, meta, err := s.Objects.Get(ctx, key)
	if err != nil {
		if errors.Is(err, objstore.ErrNotFound) {
			return nil, objstore.Meta{}, ErrNotFound
		}
		return nil, objstore.Meta{}, Err(503, "SB-CAP-1014", "读取图标失败")
	}
	return rc, meta, nil
}
