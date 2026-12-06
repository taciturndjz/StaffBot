package http

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"staffbot/kit/bootstrap"
	"staffbot/kit/jwt"
	"staffbot/services/im-gateway/app"
	"staffbot/services/im-gateway/domain"
	"staffbot/services/im-gateway/ports"
)

type stubAuthz struct {
	allowed bool
	err     error
}

func (s stubAuthz) Check(_ context.Context, _ ports.Principal, _, _, _ string) (bool, string, error) {
	return s.allowed, "stub", s.err
}

// 验证 im-gateway Gin 路由、JWT 中间件（401）与单向鉴权中间件（fail-closed 403）。
func TestIMGatewayGinRoutes(t *testing.T) {
	signer := jwt.New([]byte("test-secret"), time.Hour)
	h := &Handler{
		Svc:   &app.Service{Log: slog.New(slog.NewTextHandler(io.Discard, nil))},
		JWT:   signer,
		Authz: stubAuthz{allowed: false},
	}
	r := bootstrap.NewEngine("im-gateway-test")
	h.Register(r)

	// 1. Webhook GET 探活 → 200 ok
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/im/v1/webhook/feishu/wh1", nil))
	if w.Code != 200 || w.Body.String() != "ok" {
		t.Fatalf("webhook GET: status=%d body=%q", w.Code, w.Body.String())
	}

	// 2. 渠道管理无 Token → 401
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/console/v1/channels", nil))
	if w.Code != 401 {
		t.Fatalf("channels no token: want 401, got %d", w.Code)
	}

	// 3. 合法 Token 但 Authz 拒绝 → 403 fail-closed
	tok := signer.Sign(jwt.Claims{Tid: "t1", Sub: "m1", Roles: []string{"member"}, Epoch: 1})
	w = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/console/v1/channels", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	r.ServeHTTP(w, req)
	if w.Code != 403 {
		t.Fatalf("channels denied: want 403, got %d (%s)", w.Code, w.Body.String())
	}
}

// stubChannelStore 只实现删除渠道所需的方法。
type stubChannelStore struct {
	ports.Store
	deleted []string
	missing bool
}

func (s *stubChannelStore) DeleteChannel(_ context.Context, tenantID, id string) error {
	if s.missing {
		return domain.ErrNotFound
	}
	s.deleted = append(s.deleted, tenantID+"/"+id)
	return nil
}

// DELETE /channels/:id 必须走 requireChannelManage：普通用户 403（fail-closed），管理员可删，缺失 404。
func TestDeleteChannelRequiresChannelManage(t *testing.T) {
	signer := jwt.New([]byte("test-secret"), time.Hour)
	store := &stubChannelStore{}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	// 1. 鉴权失败（普通用户）→ 403，且不得触达存储。
	denied := bootstrap.NewEngine("im-gateway-test")
	(&Handler{Svc: &app.Service{Store: store, Log: log}, JWT: signer, Authz: stubAuthz{allowed: false}}).Register(denied)
	tok := signer.Sign(jwt.Claims{Tid: "t1", Sub: "m1", Roles: []string{"member"}, Epoch: 1})
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodDelete, "/api/console/v1/channels/ch-1", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	denied.ServeHTTP(w, req)
	if w.Code != 403 || len(store.deleted) != 0 {
		t.Fatalf("普通用户删除渠道应 403 且不触达存储: status=%d deleted=%v", w.Code, store.deleted)
	}

	// 2. 管理员 → 200 {"ok":true} 且真正调用存储。
	allowed := bootstrap.NewEngine("im-gateway-test")
	(&Handler{Svc: &app.Service{Store: store, Log: log}, JWT: signer, Authz: stubAuthz{allowed: true}}).Register(allowed)
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodDelete, "/api/console/v1/channels/ch-1", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	allowed.ServeHTTP(w, req)
	if w.Code != 200 || len(store.deleted) != 1 || store.deleted[0] != "t1/ch-1" {
		t.Fatalf("管理员删除渠道应 200: status=%d deleted=%v body=%s", w.Code, store.deleted, w.Body.String())
	}

	// 3. 不存在 → 404。
	store.missing = true
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodDelete, "/api/console/v1/channels/nope", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	allowed.ServeHTTP(w, req)
	if w.Code != 404 {
		t.Fatalf("删除不存在渠道应 404: %d", w.Code)
	}
}

// 群登记（列表/新增/删除/入群）必须走 requireChannelManage：
// 否则任何登录成员都能删掉管理员登记的审批通知群（C3 回归）。
func TestChatGroupRoutesRequireChannelManage(t *testing.T) {
	signer := jwt.New([]byte("test-secret"), time.Hour)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	tok := signer.Sign(jwt.Claims{Tid: "t1", Sub: "m1", Roles: []string{"member"}, Epoch: 1})

	cases := []struct{ method, path, body string }{
		{http.MethodGet, "/api/console/v1/channels/groups", ""},
		{http.MethodPost, "/api/console/v1/channels/groups", `{"channel_id":"c1","chat_id":"g1"}`},
		{http.MethodPost, "/api/console/v1/channels/groups/join", `{"channel_id":"c1","chat_id":"g1"}`},
		{http.MethodDelete, "/api/console/v1/channels/groups/g1", ""},
	}
	for _, tc := range cases {
		denied := bootstrap.NewEngine("im-gateway-test")
		(&Handler{Svc: &app.Service{Log: log}, JWT: signer, Authz: stubAuthz{allowed: false}}).Register(denied)
		var rdr io.Reader
		if tc.body != "" {
			rdr = strings.NewReader(tc.body)
		}
		req := httptest.NewRequest(tc.method, tc.path, rdr)
		req.Header.Set("Authorization", "Bearer "+tok)
		w := httptest.NewRecorder()
		denied.ServeHTTP(w, req)
		if w.Code != 403 {
			t.Fatalf("%s %s 普通成员应 403，得 %d", tc.method, tc.path, w.Code)
		}
	}

	// 「我的 IM 身份」仍对普通成员开放（只读自己的绑定）。
	ok := bootstrap.NewEngine("im-gateway-test")
	store := &stubBindingStore{}
	(&Handler{Svc: &app.Service{Store: store, Log: log}, JWT: signer, Authz: stubAuthz{allowed: false}}).Register(ok)
	req := httptest.NewRequest(http.MethodGet, "/api/console/v1/channels/bindings", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	w := httptest.NewRecorder()
	ok.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("bindings 应对成员开放: %d %s", w.Code, w.Body.String())
	}
}

// stubBindingStore：ListChannels 返回空表，MemberByID 未绑定。
type stubBindingStore struct{ ports.Store }

func (s *stubBindingStore) ListChannels(context.Context, string) ([]domain.Channel, error) {
	return nil, nil
}
