package bootstrap

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

// 回归：端口被占用时 Serve 必须返回错误，让 main 非零退出。
// 旧实现在监听失败时 cancel ctx 后正常返回，进程 exit 0，容器静默重启。
func TestServeFailsWhenPortBusy(t *testing.T) {
	ln, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port

	done := make(chan error, 1)
	go func() { done <- Serve(Options{Name: "test", HTTPPort: port}, NewEngine("test")) }()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("端口冲突时 Serve 返回了 nil，进程会以 0 退出")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("端口冲突时 Serve 未返回，进程会静默常驻")
	}
}

func TestNewEngineMiddleware(t *testing.T) {
	r := NewEngine("test")
	r.GET("/ping", func(c *gin.Context) { c.JSON(200, gin.H{"req": c.GetString("request_id")}) })
	r.GET("/boom", func(c *gin.Context) { panic("boom") })

	// 1. 自动生成 X-Request-Id
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/ping", nil))
	if w.Code != 200 || w.Header().Get("X-Request-Id") == "" {
		t.Fatalf("status=%d req_id=%q", w.Code, w.Header().Get("X-Request-Id"))
	}

	// 2. 透传客户端 X-Request-Id + panic 恢复返回统一 500 JSON
	w = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/boom", nil)
	req.Header.Set("X-Request-Id", "req-custom-1")
	r.ServeHTTP(w, req)
	if w.Code != 500 {
		t.Fatalf("want 500, got %d", w.Code)
	}
	var body map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["code"] != "SB-INTERNAL-0001" || body["request_id"] != "req-custom-1" {
		t.Fatalf("unexpected recovery body: %+v", body)
	}
}
