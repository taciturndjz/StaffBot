// Package grpc 把 app.Service 暴露为 runtime.v1.RunService。
package grpc

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"

	commonv1 "staffbot/contracts/gen/go/staffbot/common/v1"
	runtimev1 "staffbot/contracts/gen/go/staffbot/runtime/v1"
	"staffbot/kit/otelkit"
	"staffbot/services/runtime/app"
	"staffbot/services/runtime/domain"
)

type Server struct {
	runtimev1.UnimplementedRunServiceServer
	Svc *app.Service
	// InternalSecret 是服务间共享密钥：控制台草稿试跑（console_draft）必须带它。
	InternalSecret string
}

// internalCaller 判定本次 RPC 是否来自持共享密钥的内部调用方（constant-time 比较）。
// toAttachments 把 proto 附件转成 app 结构（空输入返回 nil，避免写进 run.Inputs 的空数组）。
func toAttachments(in []*runtimev1.Attachment) []app.Attachment {
	if len(in) == 0 {
		return nil
	}
	out := make([]app.Attachment, 0, len(in))
	for _, a := range in {
		out = append(out, app.Attachment{
			ObjectKey: a.GetObjectKey(), Filename: a.GetFilename(),
			ContentType: a.GetContentType(), SizeBytes: a.GetSizeBytes(),
		})
	}
	return out
}

func (s *Server) internalCaller(ctx context.Context) bool {
	if s.InternalSecret == "" {
		return false
	}
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return false
	}
	vals := md.Get("x-sb-internal")
	if len(vals) == 0 {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(vals[0]), []byte(s.InternalSecret)) == 1
}

func (s *Server) SubmitTurn(ctx context.Context, req *runtimev1.SubmitTurnRequest) (*runtimev1.SubmitTurnResponse, error) {
	var principal []byte
	if req.GetPrincipal() != nil {
		principal, _ = protojson.Marshal(req.GetPrincipal())
	}
	out, err := s.Svc.SubmitTurn(ctx, app.SubmitInput{
		TenantID: req.GetPrincipal().GetTenantId(), EmployeeID: req.GetEmployeeId(),
		IdempotencyKey: req.GetIdempotencyKey(), ConversationKey: req.GetConversationKey(),
		Text: req.GetText(), Source: req.GetSource(), TraceID: req.GetTrace().GetTraceId(),
		Principal: principal, Variables: req.GetVariables(), PermissionMode: req.GetPermissionMode(),
		ChatType: req.GetChatType(), Internal: s.internalCaller(ctx),
		// E1/E2/D2：附件、显式工作区、OBO 令牌都要透传到 run（漏一个就静默丢功能）。
		Attachments: toAttachments(req.GetAttachments()),
		WorkspaceID: req.GetWorkspaceId(),
		// 优先用 gRPC metadata 里的 traceparent（otelkit 拦截器已注入），
		// 再退回显式字段：任一为空都不能凭空造 trace（否则链路断在这里）。
		TraceParent: pickStr(incomingTraceParent(ctx), traceParentOf(req.GetTrace())),
		// 版本选择：门禁跑 candidate/baseline 时必须能指定（runtime 侧校验内部凭证）。
		VersionSelector: req.GetVersionSelector(),
		ModelRoute:      req.GetModelRoute(),
		GroupTeam:       req.GetGroupTeam(),
	})
	if err != nil {
		return nil, err
	}
	disp := runtimev1.SubmitTurnResponse_ACCEPTED
	switch out.Disposition {
	case "DUPLICATE":
		disp = runtimev1.SubmitTurnResponse_DUPLICATE
	case "REJECTED_POLICY":
		disp = runtimev1.SubmitTurnResponse_REJECTED_POLICY
	}
	return &runtimev1.SubmitTurnResponse{RunId: out.RunID, Disposition: disp, Message: out.Message}, nil
}

func (s *Server) ResumeRun(ctx context.Context, req *runtimev1.ResumeRunRequest) (*runtimev1.ResumeRunResponse, error) {
	out, err := s.Svc.Resume(ctx, app.ResumeInput{
		TenantID: req.GetTenantId(), RunID: req.GetRunId(), TaskID: req.GetTaskId(),
		Decision: req.GetDecision(), DecidedBy: req.GetDecidedBy(), IdempotencyKey: req.GetIdempotencyKey(),
		Force: req.GetForce(),
	})
	if err != nil {
		return nil, err
	}
	res, err := resumeResultOf(out.Result)
	if err != nil {
		return nil, err
	}
	return &runtimev1.ResumeRunResponse{Result: res, Toast: out.Toast}, nil
}

// resumeResultOf 把业务结果翻成 proto 枚举。
//
// **显式枚举 + 未知即报错**：以前这里是 `res := RESUMED` 起手，任何新结果字符串
// （如 INVALID_FORM）都会被静默当成「已恢复」，于是前端轮询一个永远不动的 run。
func resumeResultOf(result string) (runtimev1.ResumeRunResponse_Result, error) {
	var res runtimev1.ResumeRunResponse_Result
	switch result {
	case "RESUMED":
		res = runtimev1.ResumeRunResponse_RESUMED
	case "DUPLICATE":
		res = runtimev1.ResumeRunResponse_DUPLICATE
	case "CONFLICT":
		res = runtimev1.ResumeRunResponse_CONFLICT
	case "EXPIRED":
		res = runtimev1.ResumeRunResponse_EXPIRED
	case "DENIED", "NOT_ALLOWED":
		res = runtimev1.ResumeRunResponse_NOT_ALLOWED
	case "INVALID_FORM":
		res = runtimev1.ResumeRunResponse_INVALID_FORM
	default:
		return 0, status.Error(codes.Internal, "未知的恢复结果："+result)
	}
	return res, nil
}

func (s *Server) GetRun(ctx context.Context, req *runtimev1.GetRunRequest) (*runtimev1.GetRunResponse, error) {
	run, events, err := s.Svc.GetRun(ctx, req.GetRunId(), 0)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, status.Error(codes.NotFound, "run not found")
	}
	if err != nil {
		return nil, err
	}
	if req.GetTenantId() != "" && run.TenantID != req.GetTenantId() {
		return nil, status.Error(codes.NotFound, "run not found")
	}
	resp := &runtimev1.GetRunResponse{
		RunId: run.ID, Status: string(run.Status), StateJson: run.Outputs,
		ErrorCode: run.ErrorCode, ErrorDetail: run.ErrorDetail, Seq: run.LastSeq, Version: run.Version,
		OutputsJson: run.Outputs,
		TraceId:     run.TraceID, LinkedSpanCtx: run.LinkedSpanCtx, EmployeeId: run.EmployeeID,
		Question: questionOf(run), WorkspaceId: run.WorkspaceID, PermissionMode: run.PermissionMode,
	}
	for _, e := range events {
		var data map[string]any
		_ = json.Unmarshal(e.Data, &data)
		raw, _ := json.Marshal(data)
		resp.Events = append(resp.Events, &runtimev1.RunEvent{
			EventId: e.EventID, RunId: e.RunID, Seq: e.Seq, Type: e.Type, Data: raw,
			TraceId: e.TraceID, OccurredAtMs: e.OccurredAtMS,
		})
	}
	return resp, nil
}

func (s *Server) ListPendingApprovals(ctx context.Context, req *runtimev1.ListPendingApprovalsRequest) (*runtimev1.ListPendingApprovalsResponse, error) {
	items, err := s.Svc.PendingApprovals(ctx, req.GetTenantId(), req.GetEmployeeId(), req.GetStatus())
	if err != nil {
		return nil, err
	}
	resp := &runtimev1.ListPendingApprovalsResponse{}
	for _, p := range items {
		resp.Approvals = append(resp.Approvals, &runtimev1.PendingApproval{
			Id: p.ID, RunId: p.RunID, EmployeeId: p.EmployeeID, NodeId: p.NodeID, TaskId: p.TaskID,
			Title: p.Title, Body: p.Body, Status: p.Status, ChatId: p.ChatID, ThreadId: p.ThreadID,
			ChannelId: p.ChannelID, InteractionKind: p.InteractionKind, PayloadJson: p.PayloadJSON,
		})
	}
	return resp, nil
}

func (s *Server) CancelRun(ctx context.Context, req *runtimev1.CancelRunRequest) (*runtimev1.CancelRunResponse, error) {
	ok, err := s.Svc.Cancel(ctx, req.GetRunId(), req.GetReason())
	return &runtimev1.CancelRunResponse{Cancelled: ok}, err
}

// SteerRun 把运行中纠偏入队。结果用 status 表达（不抛 gRPC 错误）：
// 客户端要区分「任务已结束（409）」与「队列满（429）」，都变成错误码就没法给正确文案。
func (s *Server) SteerRun(ctx context.Context, req *runtimev1.SteerRunRequest) (*runtimev1.SteerRunResponse, error) {
	out, err := s.Svc.Steer(ctx, app.SteerInput{
		TenantID: req.GetTenantId(), RunID: req.GetRunId(), Text: req.GetText(),
		ActorID: req.GetActorId(), IsAdmin: req.GetActorIsAdmin(),
	})
	if err != nil {
		return nil, err
	}
	return &runtimev1.SteerRunResponse{
		Accepted: out.Accepted, Status: out.Status, QueueDepth: int32(out.QueueDepth), Message: out.Message,
	}, nil
}

// incomingTraceParent 从 gRPC metadata 取 traceparent（otelkit 客户端拦截器写入）。
func incomingTraceParent(ctx context.Context) string {
	if md, ok := metadata.FromIncomingContext(ctx); ok {
		if v := md.Get(otelkit.MetadataKey); len(v) > 0 {
			return v[0]
		}
	}
	return ""
}

// traceParentOf 把 proto 的 TraceContext 还原成 W3C traceparent（拿不到 span_id 就返回空）。
func traceParentOf(tc *commonv1.TraceContext) string {
	if tc == nil || tc.GetTraceId() == "" || tc.GetSpanId() == "" {
		return ""
	}
	return otelkit.FormatTraceParent(tc.GetTraceId(), tc.GetSpanId())
}

func pickStr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func (s *Server) GetRunTrace(ctx context.Context, req *runtimev1.GetRunTraceRequest) (*runtimev1.GetRunTraceResponse, error) {
	tr, err := s.Svc.GetRunTrace(ctx, req.GetTenantId(), req.GetRunId())
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return nil, status.Error(codes.NotFound, "run not found")
		}
		return nil, err
	}
	steps := make([]*runtimev1.TraceStep, 0, len(tr.Steps))
	for _, st := range tr.Steps {
		steps = append(steps, &runtimev1.TraceStep{
			Seq: st.Seq, Type: st.Type, Label: st.Label, StartedAtMs: st.StartedAtMS,
			DurationMs: st.DurationMS, Tokens: st.Tokens, Tool: st.Tool, ArgsHash: st.ArgsHash,
			Decision: st.Decision, Degraded: st.Degraded, Truncated: st.Truncated, Detail: st.Detail,
		})
	}
	return &runtimev1.GetRunTraceResponse{
		RunId: tr.RunID, TraceId: tr.TraceID, LinkedSpanCtx: tr.LinkedSpanCtx, Status: tr.Status,
		TotalDurationMs: tr.TotalDurationMS, TotalTokens: tr.TotalTokens, Steps: steps, Truncated: tr.Truncated,
	}, nil
}

func (s *Server) StreamEvents(req *runtimev1.StreamEventsRequest, stream runtimev1.RunService_StreamEventsServer) error {
	run, events, err := s.Svc.GetRun(stream.Context(), req.GetRunId(), req.GetFromSeq())
	if err != nil {
		return err
	}
	if req.GetTenantId() != "" && run.TenantID != req.GetTenantId() {
		return status.Error(codes.NotFound, "run not found")
	}
	for _, e := range events {
		if err := stream.Send(&runtimev1.RunEvent{
			EventId: e.EventID, RunId: e.RunID, Seq: e.Seq, Type: e.Type, Data: e.Data,
			TraceId: e.TraceID, OccurredAtMs: e.OccurredAtMS,
		}); err != nil {
			return err
		}
	}
	return nil
}

// ListUserMemories 返回「我的记忆」（严格按 user_id 过滤，跨 Agent 汇总）。
func (s *Server) ListUserMemories(ctx context.Context, req *runtimev1.ListUserMemoriesRequest) (*runtimev1.ListUserMemoriesResponse, error) {
	if req.GetUserId() == "" {
		return nil, status.Error(codes.InvalidArgument, "user_id 必填")
	}
	list, err := s.Svc.UserMemories(ctx, req.GetTenantId(), req.GetUserId(), req.GetAgentId())
	if err != nil {
		return nil, err
	}
	out := &runtimev1.ListUserMemoriesResponse{}
	for _, m := range list {
		out.Memories = append(out.Memories, &runtimev1.UserMemory{
			Id: m.ID, AgentId: m.AgentID, Category: m.Category, Content: m.Content,
			SourceRunId: m.SourceRunID, UpdatedAt: m.UpdatedAt,
		})
	}
	return out, nil
}

// DeleteUserMemory 删除一条或清空某 Agent 下的全部记忆（只能删自己的）。
func (s *Server) DeleteUserMemory(ctx context.Context, req *runtimev1.DeleteUserMemoryRequest) (*runtimev1.DeleteUserMemoryResponse, error) {
	if req.GetUserId() == "" {
		return nil, status.Error(codes.InvalidArgument, "user_id 必填")
	}
	if req.GetId() != "" {
		ok, err := s.Svc.DeleteUserMemory(ctx, req.GetTenantId(), req.GetUserId(), req.GetId())
		if err != nil {
			return nil, err
		}
		return &runtimev1.DeleteUserMemoryResponse{Deleted: ok}, nil
	}
	if req.GetAgentId() == "" {
		return nil, status.Error(codes.InvalidArgument, "id 与 agent_id 至少要有一个")
	}
	n, err := s.Svc.ClearUserMemories(ctx, req.GetTenantId(), req.GetUserId(), req.GetAgentId())
	if err != nil {
		return nil, err
	}
	return &runtimev1.DeleteUserMemoryResponse{Cleared: n}, nil
}

// questionOf 从 run.inputs 取原始提问（cp 建 Badcase 用例要用；事件流里没有这段文本）。
func questionOf(run *domain.Run) string {
	if len(run.Inputs) == 0 {
		return ""
	}
	var in struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(run.Inputs, &in); err != nil {
		return ""
	}
	return strings.TrimSpace(in.Text)
}

// ListConversationRuns 回放某成员在某会话里的 run（member_id 必填，空 = InvalidArgument）。
func (s *Server) ListConversationRuns(ctx context.Context, req *runtimev1.ListConversationRunsRequest) (*runtimev1.ListConversationRunsResponse, error) {
	if req.GetMemberId() == "" {
		return nil, status.Error(codes.InvalidArgument, "member_id 必填")
	}
	runs, err := s.Svc.ConversationRuns(ctx, req.GetTenantId(), req.GetEmployeeId(),
		req.GetConversationKey(), req.GetMemberId(), int(req.GetLimit()))
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	out := make([]*runtimev1.ConversationRun, 0, len(runs))
	for _, r := range runs {
		out = append(out, &runtimev1.ConversationRun{RunId: r.RunID, Status: r.Status, Question: r.Question,
			Answer: r.Answer, ErrorCode: r.ErrorCode, CreatedAtMs: r.CreatedAtMS})
	}
	return &runtimev1.ListConversationRunsResponse{Runs: out}, nil
}

// ListConversations 列出该成员在该 Agent 下的控制台会话（换浏览器/清缓存后找回历史）。
func (s *Server) ListConversations(ctx context.Context, req *runtimev1.ListConversationsRequest) (*runtimev1.ListConversationsResponse, error) {
	if req.GetMemberId() == "" {
		return nil, status.Error(codes.InvalidArgument, "member_id 必填")
	}
	list, err := s.Svc.Conversations(ctx, req.GetTenantId(), req.GetEmployeeId(), req.GetMemberId(), int(req.GetLimit()))
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	out := make([]*runtimev1.ConversationBrief, 0, len(list))
	for _, c := range list {
		out = append(out, &runtimev1.ConversationBrief{ConversationKey: c.Key, Title: c.Title,
			Runs: int32(c.Runs), LastAtMs: c.LastAtMS})
	}
	return &runtimev1.ListConversationsResponse{Conversations: out}, nil
}
