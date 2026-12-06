// Package cpclient 是 im-gateway 到 control-plane 的 EmployeeService 适配器。
package cpclient

import (
	"context"
	"fmt"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	commonv1 "staffbot/contracts/gen/go/staffbot/common/v1"
	controlv1 "staffbot/contracts/gen/go/staffbot/control/v1"
	"staffbot/kit/discovery"
	"staffbot/services/im-gateway/ports"
)

type Client struct {
	emp   controlv1.EmployeeServiceClient
	authz controlv1.AuthzServiceClient
	conn  *grpc.ClientConn
}

func Dial(addr string) (*Client, error) {
	conn, err := discovery.DialGRPC(addr)
	if err != nil {
		return nil, fmt.Errorf("grpc dial %s: %w", addr, err)
	}
	return &Client{
		emp:   controlv1.NewEmployeeServiceClient(conn),
		authz: controlv1.NewAuthzServiceClient(conn),
		conn:  conn,
	}, nil
}

func (c *Client) ResolveByChannel(ctx context.Context, tenantID, channelID string) (*ports.Snapshot, error) {
	snap, err := c.emp.ResolveByChannel(ctx, &controlv1.ResolveByChannelRequest{TenantId: tenantID, ChannelId: channelID})
	if err != nil {
		return nil, err
	}
	return &ports.Snapshot{EmployeeID: snap.GetEmployeeId(), VersionID: snap.GetVersionId(), DSL: snap.GetDsl()}, nil
}

// Check 调 control-plane 的 AuthzService（RBAC + 资源 ACL，fail-closed）。
// principalProto 把网关侧的主体转成 gRPC Principal。
// PermEpoch 必须透传：control-plane 靠它做秒级撤权（epoch_mismatch），丢了就等于没撤权。
func principalProto(p ports.Principal) *commonv1.Principal {
	return &commonv1.Principal{
		Kind: commonv1.Principal_KIND_MEMBER, TenantId: p.TenantID, MemberId: p.MemberID,
		PermEpoch: p.PermEpoch,
	}
}

func (c *Client) Check(ctx context.Context, p ports.Principal, action, resourceType, resourceID string) (bool, string, error) {
	resp, err := c.authz.Check(ctx, &controlv1.CheckRequest{
		Principal:    principalProto(p),
		Action:       action,
		ResourceType: resourceType,
		ResourceId:   resourceID,
	})
	if err != nil {
		return false, "", err
	}
	return resp.GetAllowed(), resp.GetReason(), nil
}

var (
	_ ports.Directory  = (*Client)(nil)
	_ ports.Authorizer = (*Client)(nil)
)

// GetUserMode 读某人某 Agent 的生效权限模式（IM 里 `/mode` 展示用）。
func (c *Client) GetUserMode(ctx context.Context, employeeID, memberID string) (string, string, bool, error) {
	resp, err := c.emp.GetUserMode(ctx, &controlv1.GetUserModeRequest{EmployeeId: employeeID, MemberId: memberID})
	if err != nil {
		return "", "", false, err
	}
	return resp.GetMode(), resp.GetCreatorDefault(), resp.GetOverridden(), nil
}

// TeamNames 取租户权威分组字典。
func (c *Client) TeamNames(ctx context.Context, tenantID string) ([]string, error) {
	resp, err := c.emp.TeamNames(ctx, &controlv1.TeamNamesRequest{TenantId: tenantID})
	if err != nil {
		return nil, err
	}
	return resp.GetNames(), nil
}

// SteerRun 把运行中纠偏转给控制面（判权与审计都在 cp，im 不自行决定谁能插话）。
func (c *Client) SteerRun(ctx context.Context, memberID, runID, text string) (string, error) {
	resp, err := c.emp.SteerRun(ctx, &controlv1.SteerRunRequest{MemberId: memberID, RunId: runID, Text: text})
	if err != nil {
		// 409/429 必须能被调用方区分（文案不同），所以按 gRPC code 翻译回 status 字符串。
		switch status.Code(err) {
		case codes.FailedPrecondition:
			return "NOT_RUNNING", nil
		case codes.ResourceExhausted:
			return "QUEUE_FULL", nil
		case codes.NotFound:
			return "NOT_FOUND", nil
		}
		return "", err
	}
	return resp.GetStatus(), nil
}

// SetUserMode 写自己的模式（四档都允许；只有非法值会被 control-plane 422）。
func (c *Client) SetUserMode(ctx context.Context, employeeID, memberID, mode string) (string, error) {
	resp, err := c.emp.SetUserMode(ctx, &controlv1.SetUserModeRequest{
		EmployeeId: employeeID, MemberId: memberID, Mode: mode, ActorId: memberID,
	})
	if err != nil {
		return "", err
	}
	return resp.GetMode(), nil
}
