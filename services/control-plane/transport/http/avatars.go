package http

import (
	"mime"
	"net/http"
	"path"
	"strings"

	"github.com/gin-gonic/gin"

	"staffbot/services/control-plane/app"
)

// avatarURLPrefix 是图标的同源访问前缀（前端直接放进 <img src>，不能带 Authorization）。
const avatarURLPrefix = "/api/console/v1/avatars/"

// uploadAvatar：multipart 上传一张图标（≤200KB），返回可直接用的 url。
// 图标本身也落对象存储，不进 DB —— spec/版本 JSONB 不背二进制，事件 32KB 上限也不会被撑爆。
func (h *Handler) uploadAvatar(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, app.MaxAvatarBytes+1024)
	file, _, err := c.Request.FormFile("file")
	if err != nil {
		writeErr(c, app.Err(422, "SB-CAP-1017", "缺少 file 字段或图标超过 200KB"))
		return
	}
	defer file.Close()
	meta, err := h.Svc.UploadAvatar(c.Request.Context(), principal(c), file)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, gin.H{"url": avatarURLPrefix + meta.Key, "object_key": meta.Key, "size_bytes": meta.Size})
}

// serveAvatar：公开读图标（唯一不鉴权的 GET）。
// 白名单在 app 层（只放行 tenants/*/avatars/*），公开面不会被放大成「按 key 读附件」。
func (h *Handler) serveAvatar(c *gin.Context) {
	key := strings.TrimPrefix(c.Param("key"), "/")
	rc, meta, err := h.Svc.OpenAvatar(c.Request.Context(), key)
	if err != nil {
		writeErr(c, err)
		return
	}
	defer rc.Close()
	ct := meta.ContentType
	if !strings.HasPrefix(ct, "image/") {
		ct = mime.TypeByExtension(path.Ext(meta.Key))
		if !strings.HasPrefix(ct, "image/") {
			ct = "application/octet-stream"
		}
	}
	// nosniff + 一年不可变缓存：key 每次上传都是新的 uuid，内容永不改。
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Cache-Control", "public, max-age=31536000, immutable")
	c.DataFromReader(200, meta.Size, ct, rc, nil)
}
