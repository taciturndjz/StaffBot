package app

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"staffbot/kit/secret"
	"staffbot/services/capability-hub/domain"
	"staffbot/services/capability-hub/ports"
)

// MCPServers 是 MCP 目录的读接口（控制台选择器用，不含凭据）。
func (s *Service) MCPServers(ctx context.Context, tenantID string, names []string) ([]ports.MCPServer, error) {
	if tenantID == "" {
		return nil, domain.Business("缺少 tenant_id")
	}
	return s.Store.ListMCPServers(ctx, tenantID, names)
}

// UpsertMCPServer 校验后落库；credentials 非空时用信封加密（只写不读）。
func (s *Service) UpsertMCPServer(ctx context.Context, in MCPServerInput) error {
	name := strings.TrimSpace(in.Name)
	if !skillNameRe.MatchString(name) {
		return domain.Business("服务名只能是小写字母/数字/-/_，且以字母或数字开头（≤64 字符）")
	}
	if err := s.validateEndpoint(in.EndpointURL); err != nil {
		return err
	}
	if in.AuthMode == "" {
		in.AuthMode = "none"
	}
	switch in.AuthMode {
	case "none", "bearer":
	default:
		return domain.Business("auth_mode 只能是 none | bearer")
	}
	if in.AuthMode != "none" && strings.TrimSpace(in.Credentials) == "" {
		// 编辑时不填 = 保留旧凭据；但库里原来也没有就必须报错（否则会配出一个永远 401 的服务）。
		existing, err := s.Store.GetMCPServer(ctx, in.TenantID, name)
		if err != nil && !errors.Is(err, domain.ErrNotFound) {
			return err
		}
		if existing == nil || len(existing.CredentialsEnc) == 0 {
			return domain.Business("auth_mode=%s 必须提供凭据", in.AuthMode)
		}
	}
	var sealed []byte
	if strings.TrimSpace(in.Credentials) != "" {
		box, err := s.secretBox()
		if err != nil {
			return domain.Business("凭据加密不可用：%v", err)
		}
		sealed, err = box.SealString(in.Credentials)
		if err != nil {
			return domain.Fatal("凭据加密失败")
		}
	}
	timeout := in.TimeoutMS
	if timeout <= 0 {
		timeout = 15000
	}
	if timeout > 60000 {
		timeout = 60000
	}
	if err := s.Store.UpsertMCPServer(ctx, &ports.MCPServer{
		TenantID: in.TenantID, Name: name, EndpointURL: strings.TrimSpace(in.EndpointURL),
		AuthMode: in.AuthMode, CredentialsEnc: sealed,
		Enabled: in.Enabled, TimeoutMS: timeout, CreatedBy: in.ActorID,
	}); err != nil {
		return err
	}
	// 配置改了就必须让目录缓存失效（否则 60s 内仍按旧 endpoint/鉴权装配工具）。
	if s.MCP != nil {
		s.MCP.Invalidate(name)
	}
	return nil
}

// DeleteMCPServer 删除（返回是否存在，便于控制面给 404）。
func (s *Service) DeleteMCPServer(ctx context.Context, tenantID, name string) (bool, error) {
	if tenantID == "" {
		return false, domain.Business("缺少 tenant_id")
	}
	ok, err := s.Store.DeleteMCPServer(ctx, tenantID, name)
	if err == nil && s.MCP != nil {
		s.MCP.Invalidate(name)
	}
	return ok, err
}

// MCPServerInput 是写入入参（credentials 明文只在这一层出现，落库前立即加密）。
type MCPServerInput struct {
	TenantID    string
	Name        string
	EndpointURL string
	AuthMode    string
	Credentials string
	Enabled     bool
	TimeoutMS   int
	ActorID     string
}

// TestMCPServer 做一次真实拉取（10s 超时）：返回工具名预览，不落库。
func (s *Service) TestMCPServer(ctx context.Context, tenantID, name string) (ok bool, msg string, tools []string, kind string) {
	srv, err := s.Store.GetMCPServer(ctx, tenantID, name)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return false, "服务不存在", nil, domain.ErrBusiness
		}
		return false, "读取配置失败", nil, domain.ErrFatal
	}
	prepared, res := s.prepareMCP(*srv)
	if res.ErrorKind != "" {
		return false, string(res.Content), nil, res.ErrorKind
	}
	ctx2, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	list, err := s.MCP.ListTools(ctx2, prepared, true)
	if err != nil {
		kind, msg := kindOf(err)
		return false, "连通失败：" + firstLine(msg), nil, kind
	}
	names := make([]string, 0, len(list))
	for _, t := range list {
		names = append(names, t.RemoteName)
		if len(names) >= 20 {
			break
		}
	}
	return true, fmt.Sprintf("连通成功，发现 %d 个工具", len(names)), names, ""
}

// MCPTools 是 runtime 拉 MCP 工具目录的入口（按 AgentSpec.tools.mcp_servers 过滤）。
// 未配置/未启用的 server 直接跳过（不报错：Agent 勾了一个被停用的服务不该让整轮失败）。
func (s *Service) MCPTools(ctx context.Context, tenantID string, servers []string) []ports.MCPTool {
	if len(servers) == 0 || s.Store == nil {
		return nil
	}
	rows, err := s.Store.ListMCPServers(ctx, tenantID, servers)
	if err != nil {
		s.Log.Warn("list mcp servers failed", "err", err)
		return nil
	}
	var out []ports.MCPTool
	for _, row := range rows {
		if !row.Enabled {
			continue
		}
		full, err := s.Store.GetMCPServer(ctx, tenantID, row.Name)
		if err != nil {
			s.Log.Warn("load mcp server failed", "server", row.Name, "err", err)
			continue
		}
		prepared, res := s.prepareMCP(*full)
		if res.ErrorKind != "" {
			s.Log.Warn("mcp server skipped (auth unavailable)", "server", row.Name, "kind", res.ErrorKind)
			continue
		}
		list, err := s.MCP.ListTools(ctx, prepared, false)
		if err != nil {
			s.Log.Warn("mcp tools/list failed", "server", row.Name, "err", err)
			continue
		}
		out = append(out, list...)
	}
	return out
}

// CallMCP 执行一次 `mcp:<server>.<tool>` 调用，并把「降级」显式带回结果。
func (s *Service) CallMCP(ctx context.Context, req CallRequest) CallResult {
	name := strings.TrimPrefix(req.Tool, "mcp:")
	serverName, remote, ok := strings.Cut(name, ".")
	if !ok || serverName == "" || remote == "" {
		return fail(domain.ErrBusiness, "MCP 工具名必须是 mcp:<server>.<tool>")
	}
	row, err := s.Store.GetMCPServer(ctx, req.TenantID, serverName)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return fail(domain.ErrBusiness, "MCP 服务不存在或未授权："+serverName)
		}
		return fail(domain.ErrFatal, "读取 MCP 配置失败")
	}
	if !row.Enabled {
		return fail(domain.ErrBusiness, "MCP 服务已停用："+serverName)
	}
	prepared, res := s.prepareMCP(*row)
	if res.ErrorKind != "" {
		// auth 类失败是 fail-closed：不降级、不重试，脱敏拒绝。
		return res
	}
	out, err := s.MCP.CallTool(ctx, prepared, remote, req.Args)
	if err != nil {
		kind, msg := kindOf(err)
		return fail(kind, firstLine(msg))
	}
	return CallResult{Content: []byte(out.Content), IsError: out.IsError, ErrorKind: out.Kind}
}

// prepareMCP 解出调用参数与 authorized token；返回 (server, degradeReason, earlyResult)。
// prepareMCP 解析出本次调用的鉴权材料（auth_mode 只有 none | bearer）。
func (s *Service) prepareMCP(row ports.MCPServer) (ports.MCPServerRef, CallResult) {
	srv := ports.MCPServerRef{
		Name: row.Name, Endpoint: row.EndpointURL, AuthMode: row.AuthMode, TimeoutMS: row.TimeoutMS,
	}
	serviceToken := ""
	if len(row.CredentialsEnc) > 0 {
		box, err := s.secretBox()
		if err != nil {
			return srv, fail(domain.ErrFatal, "凭据解密不可用")
		}
		plain, err := box.OpenString(row.CredentialsEnc)
		if err != nil {
			// 解密失败只记「失败」，绝不打印密文或明文。
			s.Log.Error("mcp credentials decrypt failed", "server", row.Name)
			return srv, fail(domain.ErrFatal, "凭据解密失败（请联系管理员重新填写）")
		}
		serviceToken = plain
	}
	if row.AuthMode == "bearer" {
		if serviceToken == "" {
			return srv, fail(domain.ErrAuth, "该 MCP 服务缺少凭据")
		}
		srv.Token = serviceToken
	}
	return srv, CallResult{}
}

func (s *Service) secretBox() (*secret.Box, error) {
	if s.CryptoKey == "" {
		return nil, errors.New("未配置 SB_CRYPTO_KEY")
	}
	return secret.New(s.CryptoKey)
}

// kindOf 把适配器错误解成 (四分类, 文案)；非 MCPError 一律按 fatal。
func kindOf(err error) (string, string) {
	var me *ports.MCPError
	if errors.As(err, &me) {
		return me.Kind, me.Msg
	}
	if errors.Is(err, ports.ErrOutboundBlocked) {
		return domain.ErrAuth, "目标地址不被允许（SSRF 策略拒绝）"
	}
	return domain.ErrFatal, err.Error()
}

// validateEndpoint：只允许 https；http 仅当 host 在显式白名单（内网联调/测试桩）时放行。
func (s *Service) validateEndpoint(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return domain.Business("endpoint_url 必填")
	}
	mcpURL, err := url.Parse(raw)
	if err != nil {
		return domain.Business("endpoint_url 不是合法 URL")
	}
	switch mcpURL.Scheme {
	case "https":
		return nil
	case "http":
		// 明文 http 只在「出站策略显式放行该 host」时才允许（内网联调/测试桩）。
		// 只用 hostname 比对：URL 的 Host 带端口（127.0.0.1:18098），白名单里写的是主机。
		if s.Outbound != nil && s.Outbound.AllowPlainHTTP(mcpURL.Hostname()) {
			return nil
		}
		return domain.Business("只允许 https（明文 http 需在 SB_MCP_ALLOWLIST 中显式放行该主机）")
	}
	return domain.Business("endpoint_url 只支持 http/https")
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
