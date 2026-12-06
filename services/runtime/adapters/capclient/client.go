// Package capclient 是 runtime 到 capability-hub 的 gRPC 适配器（ToolService.CallTool）。
//
// 权限判定不在这里：能走到本客户端就说明 runtime 的 PreToolUse 已经放行（或人工批准后恢复）。
package capclient

import (
	"context"
	"fmt"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/encoding/protojson"

	capabilityv1 "staffbot/contracts/gen/go/staffbot/capability/v1"
	commonv1 "staffbot/contracts/gen/go/staffbot/common/v1"
	"staffbot/kit/discovery"
	"staffbot/services/runtime/ports"
)

// Client 实现 runtime 的 ports.Capability。
type Client struct {
	tool      capabilityv1.ToolServiceClient
	skill     capabilityv1.SkillServiceClient
	workspace capabilityv1.WorkspaceServiceClient
	conn      *grpc.ClientConn
}

// Dial 连接 capability-hub（静态地址 + trace 拦截器）。
func Dial(fallback string) (*Client, error) {
	conn, err := discovery.DialGRPC(fallback)
	if err != nil {
		return nil, fmt.Errorf("grpc dial capability-hub %s: %w", fallback, err)
	}
	return &Client{
		tool:      capabilityv1.NewToolServiceClient(conn),
		skill:     capabilityv1.NewSkillServiceClient(conn),
		workspace: capabilityv1.NewWorkspaceServiceClient(conn),
		conn:      conn,
	}, nil
}

func (c *Client) Close() error { return c.conn.Close() }

// ListTools 按白名单拉工具声明（runtime 用来装配暴露给模型的工具清单）。
func (c *Client) ListTools(ctx context.Context, tenantID string, names, mcpServers []string) ([]ports.CapTool, error) {
	resp, err := c.tool.ListTools(ctx, &capabilityv1.ListToolsRequest{
		TenantId: tenantID, Names: names, McpServers: mcpServers,
	})
	if err != nil {
		return nil, err
	}
	return toCapTools(resp.GetTools()), nil
}

func toCapTools(list []*capabilityv1.ToolInfo) []ports.CapTool {
	out := make([]ports.CapTool, 0, len(list))
	for _, t := range list {
		out = append(out, ports.CapTool{
			Name: t.GetName(), Description: t.GetDescription(), Schema: t.GetJsonSchema(),
			ReadOnly: t.GetReadOnly(), Write: t.GetWrite(), Untrusted: t.GetUntrusted(),
			Category: t.GetCategory(),
		})
	}
	return out
}

// SearchTools 在授权清单内检索（allowed 为空 = 全部）。
func (c *Client) SearchTools(ctx context.Context, tenantID, query string, allowed []string, topK int) ([]ports.CapTool, error) {
	resp, err := c.tool.SearchTools(ctx, &capabilityv1.SearchToolsRequest{
		TenantId: tenantID, Query: query, TopK: int32(topK), AllowedNames: allowed,
	})
	if err != nil {
		return nil, err
	}
	return toCapTools(resp.GetTools()), nil
}

// ListSkills 只取轻量字段（不加载正文）。
func (c *Client) ListSkills(ctx context.Context, tenantID string, names []string) ([]ports.CapSkill, error) {
	if c.skill == nil {
		return nil, nil
	}
	resp, err := c.skill.ListSkills(ctx, &capabilityv1.ListSkillsRequest{TenantId: tenantID, Names: names})
	if err != nil {
		return nil, err
	}
	out := make([]ports.CapSkill, 0, len(resp.GetSkills()))
	for _, sk := range resp.GetSkills() {
		out = append(out, ports.CapSkill{Name: sk.GetName(), Description: sk.GetDescription(), Version: sk.GetVersion()})
	}
	return out, nil
}

// GetSkill 取正文；NOT_FOUND 会作为 error 返回（调用方 fail-closed）。
func (c *Client) GetSkill(ctx context.Context, tenantID, name string) (*ports.CapSkill, error) {
	if c.skill == nil {
		return nil, fmt.Errorf("capability-hub 未提供 SkillService")
	}
	resp, err := c.skill.GetSkill(ctx, &capabilityv1.GetSkillRequest{TenantId: tenantID, Name: name})
	if err != nil {
		return nil, err
	}
	return &ports.CapSkill{Name: resp.GetName(), Body: resp.GetBody(), Version: resp.GetVersion()}, nil
}

// SyncInputs 把附件写进沙箱 /workspace/inputs/（E1）。
func (c *Client) SyncInputs(ctx context.Context, tenantID, workspaceID string, files []ports.WorkspaceFile) ([]string, []string, error) {
	if c.workspace == nil {
		return nil, nil, fmt.Errorf("capability-hub 未提供 WorkspaceService")
	}
	in := make([]*capabilityv1.WorkspaceFile, 0, len(files))
	for _, f := range files {
		in = append(in, &capabilityv1.WorkspaceFile{
			ObjectKey: f.ObjectKey, Filename: f.Filename, ContentType: f.ContentType,
			SizeBytes: f.SizeBytes, Sha256: f.SHA256,
		})
	}
	resp, err := c.workspace.SyncInputs(ctx, &capabilityv1.SyncInputsRequest{
		TenantId: tenantID, WorkspaceId: workspaceID, Files: in,
	})
	if err != nil {
		return nil, nil, err
	}
	return resp.GetPaths(), resp.GetSkipped(), nil
}

// CollectOutputs 回收 /workspace/outputs/ 的产物（E1）。
func (c *Client) CollectOutputs(ctx context.Context, tenantID, workspaceID, runID string) ([]ports.WorkspaceFile, []string, error) {
	if c.workspace == nil {
		return nil, nil, fmt.Errorf("capability-hub 未提供 WorkspaceService")
	}
	resp, err := c.workspace.CollectOutputs(ctx, &capabilityv1.CollectOutputsRequest{
		TenantId: tenantID, WorkspaceId: workspaceID, RunId: runID,
	})
	if err != nil {
		return nil, nil, err
	}
	out := make([]ports.WorkspaceFile, 0, len(resp.GetFiles()))
	for _, f := range resp.GetFiles() {
		out = append(out, ports.WorkspaceFile{
			ObjectKey: f.GetObjectKey(), Filename: f.GetFilename(),
			ContentType: f.GetContentType(), SizeBytes: f.GetSizeBytes(), SHA256: f.GetSha256(),
		})
	}
	return out, resp.GetSkipped(), nil
}

// Call 执行一次工具调用。返回值 (content, isErr, errorKind, artifactRef, err)：
// errorKind 是 capability-hub 的四分类（""|business|transient|auth|fatal），runtime 据此决定
// 重试/熔断/回填原文；err 非空表示传输层失败（同样按 transient 处理）。
func (c *Client) Call(ctx context.Context, in ports.CapToolCall) (string, bool, string, string, bool, error) {
	args := in.Args
	if len(args) == 0 {
		args = []byte("{}")
	}
	principal := &commonv1.Principal{}
	if len(in.Principal) > 0 {
		// run.Principal 是 protojson 序列化，必须用同一个解码器还原（否则身份变成空）。
		_ = protojson.Unmarshal(in.Principal, principal)
	}
	stream, err := c.tool.CallTool(ctx, &capabilityv1.CallToolRequest{
		TenantId: in.TenantID, RunId: in.RunID, CallId: in.CallID, NodeId: in.NodeID,
		Principal: principal, Tool: in.Tool, Arguments: args, WorkspaceId: in.WorkspaceID,
		TimeoutMs: int32(in.Timeout.Milliseconds()), PermissionMode: in.PermissionMode,
	})
	if err != nil {
		return "", false, "", "", false, err
	}
	for {
		ev, err := stream.Recv()
		if err != nil {
			return "", false, "", "", false, err
		}
		switch ev.GetKind() {
		case capabilityv1.ToolEvent_KIND_RESULT:
			r := ev.GetResult()
			return string(r.GetContent()), r.GetIsError(), r.GetErrorKind(), r.GetArtifactRef(),
				r.GetDegraded(), nil
		case capabilityv1.ToolEvent_KIND_ERROR:
			return "", true, "fatal", "", false, fmt.Errorf("capability-hub: %s", ev.GetError().GetMessage())
		}
	}
}
