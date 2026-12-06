package http

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"staffbot/kit/objstore"
	"staffbot/services/control-plane/app"
)

// uploadWorkspaceFile：multipart 上传一个附件（≤20MB），返回对象存储引用。
func (h *Handler) uploadWorkspaceFile(c *gin.Context) {
	// 先限制请求体大小：Content-Length 可以伪造，必须用 MaxBytesReader 兜住。
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, objstore.MaxObjectBytes+1024)
	file, header, err := c.Request.FormFile("file")
	if err != nil {
		writeErr(c, app.Err(400, "SB-CAP-1016", "缺少 file 字段或请求体超过 20MB"))
		return
	}
	defer file.Close()
	ct := header.Header.Get("Content-Type")
	if ct == "" {
		ct = "application/octet-stream"
	}
	ref, err := h.Svc.UploadWorkspaceFile(c.Request.Context(), principal(c), header.Filename, file, ct)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, ref)
}

// downloadWorkspaceFile：按 key 下载（租户前缀强校验，跨租户 404）。
func (h *Handler) downloadWorkspaceFile(c *gin.Context) {
	key := c.Query("key")
	rc, meta, err := h.Svc.DownloadWorkspaceFile(c.Request.Context(), principal(c), key)
	if err != nil {
		writeErr(c, err)
		return
	}
	defer rc.Close()
	name := meta.Key
	if i := len(name) - 1; i >= 0 {
		for j := i; j >= 0; j-- {
			if name[j] == '/' {
				name = name[j+1:]
				break
			}
		}
	}
	// 下载头三件套：attachment（不内联渲染）+ nosniff（禁 MIME 嗅探）+ 显式长度。
	c.Header("Content-Disposition", "attachment; filename=\""+name+"\"")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Cache-Control", "private, max-age=300")
	ct := meta.ContentType
	if ct == "" {
		ct = "application/octet-stream"
	}
	c.DataFromReader(200, meta.Size, ct, rc, nil)
}
