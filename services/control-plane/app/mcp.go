package app

import (
	"context"
	"strings"

	"staffbot/services/control-plane/domain"
)

// MCPDirectory 是控制面的 MCP 目录端口（实现在 adapters/capclient）。
type MCPDirectory interface {
	ListMCPServers(ctx context.Context, tenantID string, names []string) ([]MCPServerView, error)
	UpsertMCPServer(ctx context.Context, tenantID string, in MCPServerInput) error
	DeleteMCPServer(ctx context.Context, tenantID, name, actorID string) (bool, error)
	TestMCPServer(ctx context.Context, tenantID, name string) (ok bool, msg string, tools []string, kind string, err error)
}

// MCPServerView 是控制台视图：**永不包含凭据**（只有 has_credentials）。
type MCPServerView struct {
	Name           string `json:"name"`
	EndpointURL    string `json:"endpoint_url"`
	AuthMode       string `json:"auth_mode"`
	HasCredentials bool   `json:"has_credentials"`
	Enabled        bool   `json:"enabled"`
	ToolCount      int    `json:"tool_count"`
	UpdatedAt      string `json:"updated_at,omitempty"`
}

// MCPServerInput 是写入入参（credentials 明文只在请求体里出现，落库前立即加密）。
type MCPServerInput struct {
	Name        string `json:"name"`
	EndpointURL string `json:"endpoint_url"`
	AuthMode    string `json:"auth_mode"`
	Credentials string `json:"credentials,omitempty"`
	Enabled     bool   `json:"enabled"`
	TimeoutMS   int    `json:"timeout_ms,omitempty"`
	ActorID     string `json:"-"`
}

// ListMCPServers：读接口对所有登录成员开放（AgentSpecPanel 要能选）。
func (s *Service) ListMCPServers(ctx context.Context, p domain.Principal) ([]MCPServerView, error) {
	if s.MCP == nil {
		return []MCPServerView{}, nil
	}
	return s.MCP.ListMCPServers(ctx, p.TenantID, nil)
}

// UpsertMCPServer：写接口需超管或 workspace.employee_govern（外部系统接入是租户级资产）。
func (s *Service) UpsertMCPServer(ctx context.Context, p domain.Principal, in MCPServerInput) error {
	if err := s.requireGovern(ctx, p); err != nil {
		return err
	}
	if s.MCP == nil {
		return Err(503, "SB-CAP-1001", "MCP 服务未启用（未配置 capability-hub）")
	}
	in.ActorID = p.MemberID
	if err := s.MCP.UpsertMCPServer(ctx, p.TenantID, in); err != nil {
		return Err(422, "SB-CAP-1006", "MCP 配置保存失败："+err.Error())
	}
	// 审计只记名字与鉴权方式，绝不记凭据。
	s.audit(ctx, p, "mcp.server.upsert", "mcp_server", in.Name, "allow",
		map[string]any{"auth_mode": in.AuthMode})
	return nil
}

func (s *Service) DeleteMCPServer(ctx context.Context, p domain.Principal, name string) (bool, error) {
	if err := s.requireGovern(ctx, p); err != nil {
		return false, err
	}
	if s.MCP == nil {
		return false, Err(503, "SB-CAP-1001", "MCP 服务未启用（未配置 capability-hub）")
	}
	ok, err := s.MCP.DeleteMCPServer(ctx, p.TenantID, name, p.MemberID)
	if err != nil {
		return false, Err(503, "SB-CAP-1007", "MCP 删除失败："+err.Error())
	}
	s.audit(ctx, p, "mcp.server.delete", "mcp_server", name, "allow", nil)
	return ok, nil
}

// TestMCPServer：连通测试也是一次出站调用，属治理动作（避免成员拿它当端口扫描器）。
func (s *Service) TestMCPServer(ctx context.Context, p domain.Principal, name string) (bool, string, []string, error) {
	if err := s.requireGovern(ctx, p); err != nil {
		return false, "", nil, err
	}
	if s.MCP == nil {
		return false, "", nil, Err(503, "SB-CAP-1001", "MCP 服务未启用（未配置 capability-hub）")
	}
	ok, msg, tools, kind, err := s.MCP.TestMCPServer(ctx, p.TenantID, name)
	if err != nil {
		return false, "", nil, Err(503, "SB-CAP-1008", "MCP 测试失败："+err.Error())
	}
	if kind == "auth" {
		return false, msg, nil, Err(403, "SB-CAP-1009", msg)
	}
	return ok, msg, tools, nil
}

// requireGovern：超管或持有 workspace.employee_govern。
func (s *Service) requireGovern(ctx context.Context, p domain.Principal) error {
	if p.IsEnterpriseAdmin() {
		return nil
	}
	return s.gate(ctx, p, domain.PermEmployeeGovern, "", "", "", "")
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
