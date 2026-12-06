// Package capclient 是 control-plane 到 capability-hub 的 gRPC 适配器（Skill CRUD）。
//
// 为什么 cp 不直连 cap.skill：一张表只有一个 owner（AGENTS §5.2），
// 技能正文由 capability-hub 独占，控制面只做权限门与代理。
package capclient

import (
	"context"
	"fmt"

	"google.golang.org/grpc"

	capabilityv1 "staffbot/contracts/gen/go/staffbot/capability/v1"
	"staffbot/kit/discovery"
)

type Client struct {
	skill     capabilityv1.SkillServiceClient
	mcp       capabilityv1.MCPServiceClient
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
		skill:     capabilityv1.NewSkillServiceClient(conn),
		mcp:       capabilityv1.NewMCPServiceClient(conn),
		workspace: capabilityv1.NewWorkspaceServiceClient(conn),
		conn:      conn,
	}, nil
}

func (c *Client) Close() error { return c.conn.Close() }

// ListMCPServersRPC / UpsertMCPServerRPC / DeleteMCPServerRPC / TestMCPServerRPC 是对 gRPC 的薄封装：
// 保留 RPC 原样返回，方便 Adapter 做扁平化（本文件不认识 app 类型）。
func (c *Client) ListMCPServersRPC(ctx context.Context, req *capabilityv1.ListMCPServersRequest) (*capabilityv1.ListMCPServersResponse, error) {
	return c.mcp.ListServers(ctx, req)
}

func (c *Client) UpsertMCPServerRPC(ctx context.Context, req *capabilityv1.UpsertMCPServerRequest) (*capabilityv1.MCPServerInfo, error) {
	return c.mcp.UpsertServer(ctx, req)
}

func (c *Client) DeleteMCPServerRPC(ctx context.Context, req *capabilityv1.DeleteMCPServerRequest) (*capabilityv1.DeleteMCPServerResponse, error) {
	return c.mcp.DeleteServer(ctx, req)
}

func (c *Client) TestMCPServerRPC(ctx context.Context, req *capabilityv1.TestMCPServerRequest) (*capabilityv1.TestMCPServerResponse, error) {
	return c.mcp.TestServer(ctx, req)
}

// Skill 是控制面视图（不含正文时 Body 为空）。
type Skill struct {
	Name        string
	Description string
	Version     string
	Body        string
}

func (c *Client) ListSkills(ctx context.Context, tenantID string, names []string) ([]Skill, error) {
	resp, err := c.skill.ListSkills(ctx, &capabilityv1.ListSkillsRequest{TenantId: tenantID, Names: names})
	if err != nil {
		return nil, err
	}
	out := make([]Skill, 0, len(resp.GetSkills()))
	for _, sk := range resp.GetSkills() {
		out = append(out, Skill{Name: sk.GetName(), Description: sk.GetDescription(), Version: sk.GetVersion()})
	}
	return out, nil
}

func (c *Client) GetSkill(ctx context.Context, tenantID, name string) (*Skill, error) {
	resp, err := c.skill.GetSkill(ctx, &capabilityv1.GetSkillRequest{TenantId: tenantID, Name: name})
	if err != nil {
		return nil, err
	}
	return &Skill{Name: resp.GetName(), Body: resp.GetBody(), Version: resp.GetVersion()}, nil
}

func (c *Client) UpsertSkill(ctx context.Context, tenantID string, sk Skill, actorID string) error {
	_, err := c.skill.UpsertSkill(ctx, &capabilityv1.UpsertSkillRequest{
		TenantId: tenantID, Name: sk.Name, Description: sk.Description,
		Body: sk.Body, Version: sk.Version, ActorId: actorID,
	})
	return err
}

func (c *Client) DeleteSkill(ctx context.Context, tenantID, name, actorID string) (bool, error) {
	resp, err := c.skill.DeleteSkill(ctx, &capabilityv1.DeleteSkillRequest{
		TenantId: tenantID, Name: name, ActorId: actorID,
	})
	if err != nil {
		return false, err
	}
	return resp.GetDeleted(), nil
}
