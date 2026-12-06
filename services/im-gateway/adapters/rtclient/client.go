// Package rtclient 是 im-gateway 到 runtime 的 RunService 适配器。
package rtclient

import (
	"context"
	"fmt"

	"google.golang.org/grpc"

	commonv1 "staffbot/contracts/gen/go/staffbot/common/v1"
	runtimev1 "staffbot/contracts/gen/go/staffbot/runtime/v1"
	"staffbot/kit/discovery"
	"staffbot/services/im-gateway/ports"
)

type Client struct {
	c    runtimev1.RunServiceClient
	conn *grpc.ClientConn
}

func Dial(addr string) (*Client, error) {
	conn, err := discovery.DialGRPC(addr)
	if err != nil {
		return nil, fmt.Errorf("grpc dial %s: %w", addr, err)
	}
	return &Client{c: runtimev1.NewRunServiceClient(conn), conn: conn}, nil
}

func (c *Client) SubmitTurn(ctx context.Context, in ports.TurnInput) (ports.RunOutput, error) {
	resp, err := c.c.SubmitTurn(ctx, &runtimev1.SubmitTurnRequest{
		IdempotencyKey: in.IdempotencyKey,
		Principal:      &commonv1.Principal{TenantId: in.TenantID, MemberId: in.MemberID, Kind: commonv1.Principal_KIND_MEMBER},
		EmployeeId:     in.EmployeeID, ConversationKey: in.ConversationKey, Text: in.Text, Source: "im",
		PermissionMode: in.PermissionMode, ChatType: in.ChatType, GroupTeam: in.GroupTeam,
	})
	if err != nil {
		return ports.RunOutput{}, err
	}
	return ports.RunOutput{RunID: resp.GetRunId(), Disposition: resp.GetDisposition().String()}, nil
}

func (c *Client) Resume(ctx context.Context, tenantID, runID, taskID, decision, decidedBy string) (string, string, error) {
	resp, err := c.c.ResumeRun(ctx, &runtimev1.ResumeRunRequest{TenantId: tenantID, RunId: runID,
		TaskId: taskID, Decision: decision, DecidedBy: decidedBy})
	if err != nil {
		return "", "", err
	}
	return resp.GetResult().String(), resp.GetToast(), nil
}

var _ ports.Runtime = (*Client)(nil)
