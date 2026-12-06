// Package grpc 是 capability-hub 的 gRPC 入口（ToolService）。
package grpc

import (
	"context"
	"errors"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	capabilityv1 "staffbot/contracts/gen/go/staffbot/capability/v1"
	"staffbot/services/capability-hub/app"
	"staffbot/services/capability-hub/domain"
	"staffbot/services/capability-hub/ports"
)

// Server 实现 capabilityv1.ToolServiceServer。
type Server struct {
	capabilityv1.UnimplementedToolServiceServer
	capabilityv1.UnimplementedSkillServiceServer
	capabilityv1.UnimplementedMCPServiceServer
	capabilityv1.UnimplementedWorkspaceServiceServer
	Svc *app.Service
}

// ListTools 返回工具清单：沙箱工具按 names 白名单，MCP 工具按 mcp_servers 白名单。
// 两条白名单都为空时只返回沙箱目录（MCP 空集 = 不放任何外部工具，绝不等于「全部」）。
func (s *Server) ListTools(ctx context.Context, req *capabilityv1.ListToolsRequest) (*capabilityv1.ListToolsResponse, error) {
	out := toolInfos(s.Svc.ListTools(req.GetNames()))
	out = append(out, mcpToolInfos(s.Svc.MCPTools(ctx, req.GetTenantId(), req.GetMcpServers()))...)
	return &capabilityv1.ListToolsResponse{Tools: out}, nil
}

// mcpToolInfos 把 MCP 工具转成契约结构：全部 Untrusted；只有 readOnlyHint 才 ReadOnly。
func mcpToolInfos(tools []ports.MCPTool) []*capabilityv1.ToolInfo {
	out := make([]*capabilityv1.ToolInfo, 0, len(tools))
	for _, t := range tools {
		out = append(out, &capabilityv1.ToolInfo{
			Name: t.Name, Description: t.Description, JsonSchema: t.Schema,
			ReadOnly: t.ReadOnly, Write: !t.ReadOnly, Untrusted: true, Category: "mcp",
		})
	}
	return out
}

// SearchTools 只在 allowed_names（AgentSpec 授权范围）内检索：防止模型探测未授权工具。
func (s *Server) SearchTools(_ context.Context, req *capabilityv1.SearchToolsRequest) (*capabilityv1.SearchToolsResponse, error) {
	hits := s.Svc.SearchTools(req.GetQuery(), req.GetAllowedNames(), int(req.GetTopK()))
	return &capabilityv1.SearchToolsResponse{Tools: toolInfos(hits)}, nil
}

// toolInfos 把 domain 工具转成契约结构（两个 RPC 共用，避免两处字段漏填）。
func toolInfos(tools []domain.Tool) []*capabilityv1.ToolInfo {
	out := make([]*capabilityv1.ToolInfo, 0, len(tools))
	for _, t := range tools {
		out = append(out, &capabilityv1.ToolInfo{
			Name: t.Name, Description: t.Description, JsonSchema: []byte(t.Schema),
			ReadOnly: t.ReadOnly, Write: t.Write, Untrusted: t.Untrusted, Category: domain.CategorySandbox,
		})
	}
	return out
}

// ---------- MCPService ----------

func (s *Server) ListServers(ctx context.Context, req *capabilityv1.ListMCPServersRequest) (*capabilityv1.ListMCPServersResponse, error) {
	rows, err := s.Svc.MCPServers(ctx, req.GetTenantId(), req.GetNames())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	out := make([]*capabilityv1.MCPServerInfo, 0, len(rows))
	for _, r := range rows {
		out = append(out, mcpInfo(r))
	}
	return &capabilityv1.ListMCPServersResponse{Servers: out}, nil
}

// mcpInfo 是唯一的信息出口：**绝不返回凭据**，只返回 has_credentials。
func mcpInfo(r ports.MCPServer) *capabilityv1.MCPServerInfo {
	return &capabilityv1.MCPServerInfo{
		Id: r.ID, TenantId: r.TenantID, Name: r.Name, EndpointUrl: r.EndpointURL,
		AuthMode: r.AuthMode, HasCredentials: len(r.CredentialsEnc) > 0, Enabled: r.Enabled,
	}
}

func (s *Server) UpsertServer(ctx context.Context, req *capabilityv1.UpsertMCPServerRequest) (*capabilityv1.MCPServerInfo, error) {
	err := s.Svc.UpsertMCPServer(ctx, app.MCPServerInput{
		TenantID: req.GetTenantId(), Name: req.GetName(), EndpointURL: req.GetEndpointUrl(),
		AuthMode: req.GetAuthMode(), Credentials: req.GetCredentials(), Enabled: req.GetEnabled(),
		TimeoutMS: int(req.GetTimeoutMs()), ActorID: req.GetActorId(),
	})
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	full, err := s.Svc.MCPServers(ctx, req.GetTenantId(), []string{req.GetName()})
	if err != nil || len(full) == 0 {
		return &capabilityv1.MCPServerInfo{Name: req.GetName()}, nil
	}
	return mcpInfo(full[0]), nil
}

func (s *Server) DeleteServer(ctx context.Context, req *capabilityv1.DeleteMCPServerRequest) (*capabilityv1.DeleteMCPServerResponse, error) {
	ok, err := s.Svc.DeleteMCPServer(ctx, req.GetTenantId(), req.GetName())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	return &capabilityv1.DeleteMCPServerResponse{Deleted: ok}, nil
}

func (s *Server) TestServer(ctx context.Context, req *capabilityv1.TestMCPServerRequest) (*capabilityv1.TestMCPServerResponse, error) {
	ok, msg, tools, kind := s.Svc.TestMCPServer(ctx, req.GetTenantId(), req.GetName())
	return &capabilityv1.TestMCPServerResponse{Ok: ok, Message: msg, ToolNames: tools, ErrorKind: kind}, nil
}

// ---------- SkillService ----------

func (s *Server) ListSkills(ctx context.Context, req *capabilityv1.ListSkillsRequest) (*capabilityv1.ListSkillsResponse, error) {
	list, err := s.Svc.ListSkills(ctx, req.GetTenantId(), req.GetNames())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	out := make([]*capabilityv1.SkillInfo, 0, len(list))
	for _, sk := range list {
		out = append(out, &capabilityv1.SkillInfo{Name: sk.Name, Description: sk.Description, Version: sk.Version})
	}
	return &capabilityv1.ListSkillsResponse{Skills: out}, nil
}

func (s *Server) GetSkill(ctx context.Context, req *capabilityv1.GetSkillRequest) (*capabilityv1.GetSkillResponse, error) {
	sk, err := s.Svc.GetSkill(ctx, req.GetTenantId(), req.GetName())
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			// NOT_FOUND 而不是 500：跨租户与不存在必须不可区分（不泄露存在性）。
			return nil, status.Error(codes.NotFound, "技能不存在")
		}
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	return &capabilityv1.GetSkillResponse{Name: sk.Name, Body: sk.Body, Version: sk.Version}, nil
}

func (s *Server) UpsertSkill(ctx context.Context, req *capabilityv1.UpsertSkillRequest) (*capabilityv1.SkillInfo, error) {
	sk := &ports.Skill{
		TenantID: req.GetTenantId(), Name: req.GetName(), Description: req.GetDescription(),
		Body: req.GetBody(), Version: req.GetVersion(), CreatedBy: req.GetActorId(),
	}
	if err := s.Svc.UpsertSkill(ctx, sk); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	return &capabilityv1.SkillInfo{Name: sk.Name, Description: sk.Description, Version: sk.Version}, nil
}

func (s *Server) DeleteSkill(ctx context.Context, req *capabilityv1.DeleteSkillRequest) (*capabilityv1.DeleteSkillResponse, error) {
	ok, err := s.Svc.DeleteSkill(ctx, req.GetTenantId(), req.GetName())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	return &capabilityv1.DeleteSkillResponse{Deleted: ok}, nil
}

// CallTool 是唯一执行入口：结果以「一条 KIND_RESULT 事件」收口（沙箱工具没有流式进度）。
func (s *Server) CallTool(req *capabilityv1.CallToolRequest, stream capabilityv1.ToolService_CallToolServer) error {
	res := s.Svc.Call(stream.Context(), app.CallRequest{
		TenantID: req.GetTenantId(), RunID: req.GetRunId(), CallID: req.GetCallId(),
		WorkspaceID: req.GetWorkspaceId(), Tool: req.GetTool(), Args: req.GetArguments(),
		SubjectID: req.GetPrincipal().GetMemberId(), Decision: decision,
	})
	return stream.Send(&capabilityv1.ToolEvent{
		Kind: capabilityv1.ToolEvent_KIND_RESULT,
		Result: &capabilityv1.ToolResult{
			Content: res.Content, IsError: res.IsError, ErrorKind: res.ErrorKind, ArtifactRef: res.ArtifactRef,
			Degraded: res.Degraded, DegradedReason: res.DegradedReason,
		},
	})
}

// decision 只用于审计口径。**恒为 allow**：能走到这里就说明 runtime 已经放行，
// 但「放行」不等于「人工批准」—— capability-hub 无法区分「直接 allow」与「审批后恢复」，
// 把 permission_mode 非空一律记成 approved 等于伪造审批留痕（真实批准记录在 rt.pending_approval）。
const decision = "allow"
