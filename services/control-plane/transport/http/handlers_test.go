package http

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/gin-gonic/gin"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"staffbot/kit/bootstrap"
	jwtkit "staffbot/kit/jwt"
	"staffbot/services/control-plane/app"
	"staffbot/services/control-plane/domain"
	"staffbot/services/control-plane/ports"
)

// 验证 Gin 路由树无冲突注册、JSON 校验失败返回 400、受保护接口无 Token 短路 401。
func TestControlPlaneGinRoutes(t *testing.T) {
	svc := app.New(nil, nil, jwtkit.New([]byte("test-secret"), time.Hour), "t1", nil)
	r := bootstrap.NewEngine("control-plane-test")
	(&Handler{Svc: svc}).Register(r.Group("/api/console/v1"))

	// 1. 公开接口非法 JSON → 400 + SB-REQ-1001 + X-Request-Id
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/console/v1/auth/dev-login", strings.NewReader("{bad"))
	req.Header.Set("X-Request-Id", "req-cp-1")
	r.ServeHTTP(w, req)
	if w.Code != 400 {
		t.Fatalf("dev-login bad json: want 400, got %d (%s)", w.Code, w.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["code"] != "SB-REQ-1001" || body["request_id"] != "req-cp-1" {
		t.Fatalf("unexpected error body: %+v", body)
	}

	// 2. 受保护接口无 Authorization → 401（authMiddleware 短路）
	for _, path := range []string{"/api/console/v1/agents", "/api/console/v1/runs/pending-approvals", "/api/console/v1/runs/r1"} {
		w = httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != 401 {
			t.Fatalf("GET %s without token: want 401, got %d", path, w.Code)
		}
	}
}

// permStore 只实现 /me/permissions 需要的两个方法。
type permStore struct {
	ports.Store
	member *domain.Member
	keys   []string
}

func (p permStore) MemberByID(context.Context, string, string) (*domain.Member, error) {
	return p.member, nil
}

func (p permStore) PermissionKeys(context.Context, string, []string) ([]string, error) {
	return p.keys, nil
}

// 回归：/me/permissions 必须暴露 is_admin（前端据此裁剪导航），且绝不能回传 password_hash。
func TestMePermissionsExposesIsAdminWithoutPassword(t *testing.T) {
	signer := jwtkit.New([]byte("test-secret"), time.Hour)
	store := permStore{
		member: &domain.Member{ID: "m1", TenantID: "t1", Email: "a@b.c", DisplayName: "管理员",
			Roles: []string{domain.RoleAdmin}, PermEpoch: 1, Status: "active", PasswordHash: "$2a$10$secret"},
		keys: []string{domain.PermApprovalDecide},
	}
	svc := app.New(store, nil, signer, "t1", nil)
	r := bootstrap.NewEngine("control-plane-test")
	(&Handler{Svc: svc}).Register(r.Group("/api/console/v1"))

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/console/v1/me/permissions", nil)
	req.Header.Set("Authorization", "Bearer "+signer.Sign(jwtkit.Claims{Sub: "m1", Tid: "t1", Epoch: 1, Exp: time.Now().Add(time.Hour).Unix()}))
	r.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("want 200, got %d (%s)", w.Code, w.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["is_admin"] != true {
		t.Fatalf("必须返回 is_admin=true: %v", body)
	}
	raw := w.Body.String()
	if strings.Contains(strings.ToLower(raw), "password") || strings.Contains(raw, "$2a$") {
		t.Fatalf("响应泄露了密码字段: %s", raw)
	}
}

// 契约与实现对齐：api/openapi.json 里每条控制台路径都必须真的注册在 Gin 路由树里。
//
// 迁移期删了 60+ 条路径：「handler 还在、spec 删了」由前端 tsc（PathsWithMethod）挡住，
// 但「spec 还在、handler 已删」只会在控制台 404 时才暴露 —— 这条补上前一个方向。
func TestOpenAPIPathsHaveHandlers(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "api", "openapi.json"))
	if err != nil {
		t.Fatalf("读取 openapi.json: %v", err)
	}
	var spec struct {
		Paths map[string]map[string]any `json:"paths"`
	}
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatalf("openapi.json 不是合法 JSON: %v", err)
	}

	svc := app.New(nil, nil, jwtkit.New([]byte("test-secret"), time.Hour), "t1", nil)
	r := bootstrap.NewEngine("control-plane-openapi")
	(&Handler{Svc: svc}).Register(r.Group("/api/console/v1"))

	// "/agents/{id}" ↔ "/agents/:id"：先把两种参数写法归一，再比。
	braceRe := regexp.MustCompile(`\{[^}]+\}`)
	paramRe := regexp.MustCompile(`[:*][^/]+`)
	norm := func(p string) string {
		return paramRe.ReplaceAllString(braceRe.ReplaceAllString(p, ":p"), ":p")
	}
	// OpenAPI 的 path item 里除方法外还有 parameters 等键，只比真正的 HTTP 方法。
	methods := map[string]bool{"get": true, "post": true, "put": true, "patch": true, "delete": true, "head": true, "options": true}
	have := map[string]bool{}
	for _, rt := range r.Routes() {
		have[rt.Method+" "+norm(rt.Path)] = true
	}

	var missing []string
	for path, ops := range spec.Paths {
		// im-gateway 的渠道面（/channels*）由 8081 提供，不注册在 control-plane。
		if strings.HasPrefix(path, "/channels") {
			continue
		}
		for method := range ops {
			if !methods[method] {
				continue
			}
			if !have[strings.ToUpper(method)+" "+norm("/api/console/v1"+path)] {
				missing = append(missing, strings.ToUpper(method)+" "+path)
			}
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Fatalf("openapi.json 声明了 %d 条未注册的路由（spec 与实现不一致）:\n%s",
			len(missing), strings.Join(missing, "\n"))
	}
}

// 回归：路径/请求体里的 id 不是 uuid（PG 22P02）必须是 422，不能是 500，也不能冒充 404。
//
// 冒充 404 曾把「审批已通过但副作用失败」伪装成"单子不存在"（审批人因此查不到单）。
// 变异自证：把 invalidUUID 分支删掉 / 状态改回 500，本用例红。
func TestWriteErrMapsInvalidUUIDTo422(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/x", nil)

	writeErr(c, errors.New(`ERROR: invalid input syntax for type uuid: "not-a-uuid" (SQLSTATE 22P02)`))
	if w.Code != 422 {
		t.Fatalf("22P02 应映射 422，实际 %d body=%s", w.Code, w.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["code"] != "SB-REQ-1002" {
		t.Fatalf("错误码应为 SB-REQ-1002，实际 %v", body["code"])
	}
	if strings.Contains(w.Body.String(), "invalid input syntax") {
		t.Fatalf("不得回显驱动原文: %s", w.Body.String())
	}
}
