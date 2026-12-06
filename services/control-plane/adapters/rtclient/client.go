// Package rtclient 是 control-plane 到 runtime 的 gRPC 适配器。
package rtclient

import (
	"context"
	"fmt"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	commonv1 "staffbot/contracts/gen/go/staffbot/common/v1"
	runtimev1 "staffbot/contracts/gen/go/staffbot/runtime/v1"
	"staffbot/kit/discovery"
	"staffbot/services/control-plane/domain"
	"staffbot/services/control-plane/ports"
)

type Client struct {
	c        runtimev1.RunServiceClient
	conn     *grpc.ClientConn
	internal string
}

// Dial 建立到 runtime 的连接；internal 是服务间共享密钥（console_draft 试跑凭据）。
func Dial(addr, internal string) (*Client, error) {
	conn, err := discovery.DialGRPC(addr)
	if err != nil {
		return nil, fmt.Errorf("grpc dial %s: %w", addr, err)
	}
	return &Client{c: runtimev1.NewRunServiceClient(conn), conn: conn, internal: internal}, nil
}

// ctx 把内部凭证塞进 metadata：只有持密钥的进程才能提交 console_draft。
func (c *Client) ctx(ctx context.Context) context.Context {
	if c.internal == "" {
		return ctx
	}
	return metadata.AppendToOutgoingContext(ctx, "x-sb-internal", c.internal)
}

func (c *Client) SubmitTurn(ctx context.Context, in ports.RunInput) (ports.RunOutput, error) {
	resp, err := c.c.SubmitTurn(c.ctx(ctx), &runtimev1.SubmitTurnRequest{
		IdempotencyKey: in.IdempotencyKey,
		Principal:      &commonv1.Principal{TenantId: in.TenantID, MemberId: in.MemberID},
		EmployeeId:     in.EmployeeID, ConversationKey: in.ConversationKey, Text: in.Text,
		Source: in.Source, Trace: &commonv1.TraceContext{TraceId: in.TraceID},
		Variables:      in.Variables,
		PermissionMode: in.PermissionMode,
		ChatType:       in.ChatType,
		Attachments:    toProtoAttachments(in.Attachments),
		WorkspaceId:    in.WorkspaceID,
		// 门禁要跑 candidate/baseline 两个具体版本（不是「当前已发布」）。
		VersionSelector: in.VersionSelector,
		ModelRoute:      in.ModelRoute,
	})
	if err != nil {
		return ports.RunOutput{}, err
	}
	return ports.RunOutput{RunID: resp.GetRunId(), Disposition: resp.GetDisposition().String(), Message: resp.GetMessage()}, nil
}

func toProtoAttachments(in []ports.Attachment) []*runtimev1.Attachment {
	if len(in) == 0 {
		return nil
	}
	out := make([]*runtimev1.Attachment, 0, len(in))
	for _, a := range in {
		out = append(out, &runtimev1.Attachment{
			ObjectKey: a.ObjectKey, Filename: a.Filename,
			ContentType: a.ContentType, SizeBytes: a.SizeBytes,
		})
	}
	return out
}

func (c *Client) GetRun(ctx context.Context, tenantID, runID string) (*domain.Run, error) {
	resp, err := c.c.GetRun(ctx, &runtimev1.GetRunRequest{RunId: runID, TenantId: tenantID})
	if err != nil {
		return nil, err
	}
	run := &domain.Run{ID: resp.GetRunId(), EmployeeID: resp.GetEmployeeId(), Question: resp.GetQuestion(),
		WorkspaceID: resp.GetWorkspaceId(), PermissionMode: resp.GetPermissionMode(), Status: resp.GetStatus(), Version: resp.GetVersion(),
		Seq: resp.GetSeq(), Outputs: resp.GetOutputsJson(), ErrorCode: resp.GetErrorCode(), ErrorDetail: resp.GetErrorDetail()}
	for _, e := range resp.GetEvents() {
		run.Events = append(run.Events, domain.RunEvent{EventID: e.GetEventId(), Seq: e.GetSeq(), Type: e.GetType(),
			Data: e.GetData(), OccurredAtMS: e.GetOccurredAtMs()})
	}
	return run, nil
}

func (c *Client) ListPending(ctx context.Context, tenantID, employeeID, status string) ([]domain.PendingApproval, error) {
	resp, err := c.c.ListPendingApprovals(ctx, &runtimev1.ListPendingApprovalsRequest{TenantId: tenantID, EmployeeId: employeeID, Status: status})
	if err != nil {
		return nil, err
	}
	out := make([]domain.PendingApproval, 0, len(resp.GetApprovals()))
	for _, p := range resp.GetApprovals() {
		out = append(out, domain.PendingApproval{ID: p.GetId(), RunID: p.GetRunId(), EmployeeID: p.GetEmployeeId(),
			NodeID: p.GetNodeId(), TaskID: p.GetTaskId(), Title: p.GetTitle(), Body: p.GetBody(), Status: p.GetStatus(),
			InteractionKind: p.GetInteractionKind(), Payload: p.GetPayloadJson()})
	}
	return out, nil
}

func (c *Client) Resume(ctx context.Context, tenantID, runID, taskID, decision, decidedBy string, force bool) (string, string, error) {
	resp, err := c.c.ResumeRun(ctx, &runtimev1.ResumeRunRequest{TenantId: tenantID, RunId: runID,
		TaskId: taskID, Decision: decision, DecidedBy: decidedBy, Force: force})
	if err != nil {
		return "", "", err
	}
	return resp.GetResult().String(), resp.GetToast(), nil
}

func (c *Client) Steer(ctx context.Context, tenantID, runID, text, actorID string, isAdmin bool) (string, int, string, error) {
	resp, err := c.c.SteerRun(c.ctx(ctx), &runtimev1.SteerRunRequest{
		TenantId: tenantID, RunId: runID, Text: text, ActorId: actorID, ActorIsAdmin: isAdmin})
	if err != nil {
		return "", 0, "", err
	}
	return resp.GetStatus(), int(resp.GetQueueDepth()), resp.GetMessage(), nil
}

var _ ports.Runtime = (*Client)(nil)

// ListUserMemories 转发到 runtime（cp 不持有 rt.user_memory）。
func (c *Client) ListUserMemories(ctx context.Context, tenantID, userID, agentID string) ([]ports.UserMemory, error) {
	resp, err := c.c.ListUserMemories(c.ctx(ctx), &runtimev1.ListUserMemoriesRequest{
		TenantId: tenantID, UserId: userID, AgentId: agentID,
	})
	if err != nil {
		return nil, err
	}
	out := make([]ports.UserMemory, 0, len(resp.GetMemories()))
	for _, m := range resp.GetMemories() {
		out = append(out, ports.UserMemory{ID: m.GetId(), AgentID: m.GetAgentId(), Category: m.GetCategory(),
			Content: m.GetContent(), SourceRunID: m.GetSourceRunId(), UpdatedAt: m.GetUpdatedAt()})
	}
	return out, nil
}

// DeleteUserMemory：id 非空删一条；否则按 agent_id 清空。
func (c *Client) DeleteUserMemory(ctx context.Context, tenantID, userID, id, agentID string) (bool, int64, error) {
	resp, err := c.c.DeleteUserMemory(c.ctx(ctx), &runtimev1.DeleteUserMemoryRequest{
		TenantId: tenantID, UserId: userID, Id: id, AgentId: agentID,
	})
	if err != nil {
		return false, 0, err
	}
	return resp.GetDeleted(), resp.GetCleared(), nil
}

// Trace 取结构化轨迹（runtime 侧聚合 + 脱敏）。
func (c *Client) Trace(ctx context.Context, tenantID, runID string) (*ports.TraceView, error) {
	resp, err := c.c.GetRunTrace(c.ctx(ctx), &runtimev1.GetRunTraceRequest{TenantId: tenantID, RunId: runID})
	if err != nil {
		if status.Code(err) == codes.NotFound {
			return nil, domain.ErrNotFound
		}
		return nil, err
	}
	steps := make([]ports.TraceStep, 0, len(resp.GetSteps()))
	for _, st := range resp.GetSteps() {
		steps = append(steps, ports.TraceStep{
			Seq: st.GetSeq(), Type: st.GetType(), Label: st.GetLabel(), StartedAtMS: st.GetStartedAtMs(),
			DurationMS: st.GetDurationMs(), Tokens: st.GetTokens(), Tool: st.GetTool(),
			ArgsHash: st.GetArgsHash(), Decision: st.GetDecision(), Degraded: st.GetDegraded(),
			Truncated: st.GetTruncated(), Detail: st.GetDetail(),
		})
	}
	return &ports.TraceView{
		RunID: resp.GetRunId(), TraceID: resp.GetTraceId(), LinkedSpanCtx: resp.GetLinkedSpanCtx(),
		Status: resp.GetStatus(), TotalDurationMS: resp.GetTotalDurationMs(), TotalTokens: resp.GetTotalTokens(),
		Truncated: resp.GetTruncated(), Steps: steps,
	}, nil
}

// ConversationRuns 走 rt.ListConversationRuns（member_id 必填，越权只会得到空列表）。
func (c *Client) ConversationRuns(ctx context.Context, tenantID, employeeID, conversationKey, memberID string, limit int) ([]ports.ConversationRun, error) {
	res, err := c.c.ListConversationRuns(c.ctx(ctx), &runtimev1.ListConversationRunsRequest{
		TenantId: tenantID, EmployeeId: employeeID, ConversationKey: conversationKey,
		MemberId: memberID, Limit: int32(limit)})
	if err != nil {
		return nil, err
	}
	out := make([]ports.ConversationRun, 0, len(res.GetRuns()))
	for _, r := range res.GetRuns() {
		out = append(out, ports.ConversationRun{RunID: r.GetRunId(), Status: r.GetStatus(), Question: r.GetQuestion(),
			Answer: r.GetAnswer(), ErrorCode: r.GetErrorCode(), CreatedAtMS: r.GetCreatedAtMs()})
	}
	return out, nil
}

// Conversations 走 rt.ListConversations。
func (c *Client) Conversations(ctx context.Context, tenantID, employeeID, memberID string, limit int) ([]ports.Conversation, error) {
	res, err := c.c.ListConversations(c.ctx(ctx), &runtimev1.ListConversationsRequest{
		TenantId: tenantID, EmployeeId: employeeID, MemberId: memberID, Limit: int32(limit)})
	if err != nil {
		return nil, err
	}
	out := make([]ports.Conversation, 0, len(res.GetConversations()))
	for _, v := range res.GetConversations() {
		out = append(out, ports.Conversation{Key: v.GetConversationKey(), Title: v.GetTitle(),
			Runs: int(v.GetRuns()), LastAtMS: v.GetLastAtMs()})
	}
	return out, nil
}
