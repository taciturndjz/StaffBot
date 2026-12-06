package http

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"staffbot/kit/objstore"
	"staffbot/services/control-plane/app"
	"staffbot/services/control-plane/domain"
	"staffbot/services/control-plane/ports"
)

// fakeStore 只兜住审计写入；头像链路不碰其它 Store 方法。
type fakeStore struct{ ports.Store }

func (fakeStore) AppendAudit(context.Context, string, *domain.Audit) error { return nil }

func avatarPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{B: 200, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// 上传 → 拿 url → 免登录取回同一张图；附件 key 走同一个公开入口必须 404。
func TestAvatarUploadThenPublicServe(t *testing.T) {
	objs, err := objstore.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	svc := app.New(fakeStore{}, nil, nil, "t1", nil)
	svc.Objects = objs
	h := &Handler{Svc: svc}

	r := gin.New()
	r.POST("/api/console/v1/avatars", func(c *gin.Context) {
		c.Set(principalKey, domain.Principal{TenantID: "t1", MemberID: "m1"})
		h.uploadAvatar(c)
	})
	r.GET("/api/console/v1/avatars/*key", h.serveAvatar)

	raw := avatarPNG(t, 24, 24)
	body := &bytes.Buffer{}
	mw := multipart.NewWriter(body)
	fw, err := mw.CreateFormFile("file", "icon.png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(raw); err != nil {
		t.Fatal(err)
	}
	mw.Close()

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/console/v1/avatars", body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	r.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("上传失败: %d %s", w.Code, w.Body.String())
	}
	var got struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || !strings.HasPrefix(got.URL, "/api/console/v1/avatars/tenants/t1/avatars/") {
		t.Fatalf("url 不合法: %q (%v)", got.URL, err)
	}

	// 免登录取回（<img> 场景：不带 Authorization）。
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, got.URL, nil))
	if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), raw) {
		t.Fatalf("读回失败: %d len=%d", w.Code, w.Body.Len())
	}
	if ct := w.Header().Get("Content-Type"); ct != "image/png" {
		t.Fatalf("content-type 不对: %s", ct)
	}
	if w.Header().Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(w.Header().Get("Cache-Control"), "immutable") {
		t.Fatalf("缺少安全/缓存头: %v", w.Header())
	}

	// 附件即使真实存在，从公开入口也必须 404（白名单不是只靠 key 猜不到）。
	key := objstore.TenantKey("t1", "uploads", "", "private.txt")
	if _, err := objs.Put(context.Background(), key, strings.NewReader("机密"), -1, "text/plain"); err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/console/v1/avatars/"+key, nil))
	if w.Code != 404 {
		t.Fatalf("附件被公开读了: %d", w.Code)
	}
}
