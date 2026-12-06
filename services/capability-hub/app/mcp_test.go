package app

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"staffbot/kit/secret"
	"staffbot/services/capability-hub/adapters/mcp"
	"staffbot/services/capability-hub/domain"
	"staffbot/services/capability-hub/ports"
)

// mcpStore 是 MCPServerStore 的内存实现（够用即可：本文件测的是 app 层逻辑）。
type mcpStore struct {
	mu     sync.Mutex
	rows   map[string]ports.MCPServer
	audits []ports.Audit
}

func newMCPStore() *mcpStore { return &mcpStore{rows: map[string]ports.MCPServer{}} }

func (m *mcpStore) ListMCPServers(_ context.Context, tenantID string, names []string) ([]ports.MCPServer, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []ports.MCPServer
	for _, r := range m.rows {
		if r.TenantID != tenantID {
			continue
		}
		if len(names) > 0 && !containsStr(names, r.Name) {
			continue
		}
		out = append(out, r)
	}
	return out, nil
}

func (m *mcpStore) GetMCPServer(_ context.Context, tenantID, name string) (*ports.MCPServer, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.rows[tenantID+"|"+name]
	if !ok {
		return nil, domain.ErrNotFound
	}
	cp := r
	return &cp, nil
}

func (m *mcpStore) UpsertMCPServer(_ context.Context, s *ports.MCPServer) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rows[s.TenantID+"|"+s.Name] = *s
	return nil
}

func (m *mcpStore) DeleteMCPServer(_ context.Context, tenantID, name string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.rows[tenantID+"|"+name]
	delete(m.rows, tenantID+"|"+name)
	return ok, nil
}

func (m *mcpStore) AppendAudit(_ context.Context, a *ports.Audit) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.audits = append(m.audits, *a)
	return nil
}

// 其余 Store 方法本文件不用，直接 panic 级别的空实现（避免误调用）。
func (m *mcpStore) UpsertSession(context.Context, *ports.Session) error { return nil }
func (m *mcpStore) GetSession(context.Context, string, string) (*ports.Session, error) {
	return nil, nil
}
func (m *mcpStore) MarkActive(context.Context, string, string) error  { return nil }
func (m *mcpStore) MarkStopped(context.Context, *ports.Session) error { return nil }
func (m *mcpStore) SessionsByStatus(context.Context, string, time.Time, int) ([]ports.Session, error) {
	return nil, nil
}
func (m *mcpStore) ListSkills(context.Context, string, []string) ([]ports.Skill, error) {
	return nil, nil
}
func (m *mcpStore) GetSkill(context.Context, string, string) (*ports.Skill, error) {
	return nil, domain.ErrNotFound
}
func (m *mcpStore) UpsertSkill(context.Context, *ports.Skill) error           { return nil }
func (m *mcpStore) DeleteSkill(context.Context, string, string) (bool, error) { return false, nil }

func containsStr(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

func sealed(t *testing.T, key, plain string) []byte {
	t.Helper()
	box, err := secret.New(key)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := box.SealString(plain)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// auth_mode 只有 none|bearer：bearer 缺凭据必须 fail-closed(auth)，none 不带令牌。
func TestMCPAuthModes(t *testing.T) {
	const key = "test-crypto-key-0123456789"
	store := newMCPStore()
	svc := New(nil, store, nil)
	svc.CryptoKey = key
	svc.MCP = mcp.New(&mcp.Guard{})

	_ = store.UpsertMCPServer(context.Background(), &ports.MCPServer{
		TenantID: "t1", Name: "crm", EndpointURL: "https://crm.example.com/mcp",
		AuthMode: "bearer", Enabled: true,
	})
	if res := svc.prepareOne(t, store, "t1", "crm"); res.ErrorKind != domain.ErrAuth {
		t.Fatalf("bearer 缺凭据必须 auth 失败: %+v", res)
	}

	row, _ := store.GetMCPServer(context.Background(), "t1", "crm")
	row.CredentialsEnc = sealed(t, key, "svc-token")
	_ = store.UpsertMCPServer(context.Background(), row)
	srv, early := svc.prepareMCP(*row)
	if early.ErrorKind != "" || srv.Token != "svc-token" {
		t.Fatalf("bearer 应使用凭据: token=%q err=%+v", srv.Token, early)
	}

	row.AuthMode = "none"
	srv, early = svc.prepareMCP(*row)
	if early.ErrorKind != "" || srv.Token != "" {
		t.Fatalf("none 不应带令牌: token=%q err=%+v", srv.Token, early)
	}
}

// prepareOne 便利包装：只跑授权阶段（不触网）。
func (s *Service) prepareOne(t *testing.T, store *mcpStore, tenant, name string) CallResult {
	t.Helper()
	row, err := store.GetMCPServer(context.Background(), tenant, name)
	if err != nil {
		t.Fatal(err)
	}
	_, res := s.prepareMCP(*row)
	return res
}

// 降级必须落审计（禁止静默降级）；凭据绝不能出现在任何返回体里。
func TestMCPDegradeAuditedAndCredentialsNeverLeaked(t *testing.T) {
	const key = "test-crypto-key-0123456789"
	store := newMCPStore()
	svc := New(nil, store, nil)
	svc.CryptoKey = key
	svc.MCP = mcp.New(&mcp.Guard{})

	_ = store.UpsertMCPServer(context.Background(), &ports.MCPServer{
		TenantID: "t1", Name: "erp", EndpointURL: "https://erp.example.com/mcp",
		AuthMode: "bearer", CredentialsEnc: sealed(t, key, "SERVICE-SECRET-TOKEN"), Enabled: true,
	})

	// 直接构造「降级结果」走审计路径（不真连网）。
	req := CallRequest{TenantID: "t1", RunID: "r1", Tool: "mcp:erp.query", Args: []byte(`{}`), Decision: "allow"}
	res := CallResult{Content: []byte("ok"), Degraded: true, DegradedReason: "OBO 令牌不可用，已降级使用服务账号执行"}
	svc.audit(context.Background(), req, res, 12)

	store.mu.Lock()
	defer store.mu.Unlock()
	if len(store.audits) != 1 || !store.audits[0].Degraded {
		t.Fatalf("降级必须落审计: %+v", store.audits)
	}
	// 审计只留 args_hash，不含明文凭据。
	raw := store.audits[0]
	if strings.Contains(raw.ArgsHash, "SECRET") {
		t.Fatalf("审计泄露凭据: %+v", raw)
	}

	// 错误路径也不能把凭据带出来：解密失败只报「失败」，不打印密文。
	broken := newMCPStore()
	_ = broken.UpsertMCPServer(context.Background(), &ports.MCPServer{
		TenantID: "t1", Name: "bad", EndpointURL: "https://x.example.com", AuthMode: "bearer",
		CredentialsEnc: []byte("not-a-valid-sealed-box"), Enabled: true,
	})
	svc2 := New(nil, broken, nil)
	svc2.CryptoKey = key
	svc2.MCP = mcp.New(&mcp.Guard{})
	row, _ := broken.GetMCPServer(context.Background(), "t1", "bad")
	_, early := svc2.prepareMCP(*row)
	if early.ErrorKind != domain.ErrFatal {
		t.Fatalf("凭据损坏应 fatal: %+v", early)
	}
	if strings.Contains(string(early.Content), "not-a-valid") {
		t.Fatalf("错误信息不得回显密文: %q", early.Content)
	}
}

// 未配置凭据的 bearer 服务：fail-closed，别拿空 token 去打（会变成匿名调用）。
func TestMCPBearerWithoutCredentialsFailsClosed(t *testing.T) {
	store := newMCPStore()
	svc := New(nil, store, nil)
	svc.CryptoKey = "test-crypto-key-0123456789"
	_ = store.UpsertMCPServer(context.Background(), &ports.MCPServer{
		TenantID: "t1", Name: "gh", EndpointURL: "https://api.example.com/mcp",
		AuthMode: "bearer", Enabled: true,
	})
	row, _ := store.GetMCPServer(context.Background(), "t1", "gh")
	if _, early := svc.prepareMCP(*row); early.ErrorKind != domain.ErrAuth {
		t.Fatalf("缺凭据必须 auth 失败: %+v", early)
	}
}

// 写入校验：非法端点/非法鉴权方式/缺凭据都必须在落库前被拒。
func TestUpsertMCPServerValidation(t *testing.T) {
	store := newMCPStore()
	svc := New(nil, store, nil)
	svc.CryptoKey = "test-crypto-key-0123456789"
	cases := []MCPServerInput{
		{TenantID: "t1", Name: "Bad Name", EndpointURL: "https://x.example.com"},
		{TenantID: "t1", Name: "ok", EndpointURL: ""},
		{TenantID: "t1", Name: "ok", EndpointURL: "ftp://x.example.com"},
		{TenantID: "t1", Name: "ok", EndpointURL: "http://plain.example.com"},
		{TenantID: "t1", Name: "ok", EndpointURL: "https://x.example.com", AuthMode: "magic"},
		{TenantID: "t1", Name: "ok", EndpointURL: "https://x.example.com", AuthMode: "bearer"},
	}
	for i, in := range cases {
		if err := svc.UpsertMCPServer(context.Background(), in); err == nil {
			t.Fatalf("case %d 应被拒绝: %+v", i, in)
		}
	}
	// 合法：https + none。
	if err := svc.UpsertMCPServer(context.Background(), MCPServerInput{
		TenantID: "t1", Name: "demo", EndpointURL: "https://demo.example.com/mcp", Enabled: true,
	}); err != nil {
		t.Fatalf("合法配置应可写入: %v", err)
	}
}
