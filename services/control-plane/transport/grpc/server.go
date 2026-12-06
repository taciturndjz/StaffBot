// Package grpc 暴露 control-plane 的三个 gRPC 服务：
// EmployeeService（运行期快照）、AuthzService（鉴权）、ModelGateway（模型）。
package grpc

import (
	"context"
	"encoding/json"
	"errors"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	commonv1 "staffbot/contracts/gen/go/staffbot/common/v1"
	controlv1 "staffbot/contracts/gen/go/staffbot/control/v1"
	"staffbot/services/control-plane/app"
	"staffbot/services/control-plane/domain"
)

type Server struct {
	controlv1.UnimplementedEmployeeServiceServer
	controlv1.UnimplementedAuthzServiceServer
	controlv1.UnimplementedModelGatewayServer
	Svc    *app.Service
	DryRun bool
	Model  *app.ModelClient
}

func (s *Server) snapshot(ctx context.Context, employeeID, versionID string) (*controlv1.EmployeeSnapshot, error) {
	emp, v, channels, err := s.Svc.ResolveSnapshot(ctx, s.Svc.Tenant, employeeID, versionID)
	if err != nil {
		return nil, err
	}
	var policy controlv1.AgentPolicy
	var dsl map[string]any
	_ = json.Unmarshal(v.DSL, &dsl)
	return &controlv1.EmployeeSnapshot{
		EmployeeId: emp.ID, VersionId: v.ID, Version: v.Version, DslHash: v.DSLHash, Dsl: v.DSL,
		Policy: &policy, ChannelBindings: channels, OwnerId: emp.OwnerID,
	}, nil
}

func (s *Server) GetVersion(ctx context.Context, req *controlv1.GetVersionRequest) (*controlv1.EmployeeSnapshot, error) {
	return s.snapshot(ctx, req.GetEmployeeId(), req.GetVersionId())
}

func (s *Server) ResolveByChannel(ctx context.Context, req *controlv1.ResolveByChannelRequest) (*controlv1.EmployeeSnapshot, error) {
	emp, err := s.Svc.EmployeeByChannel(ctx, s.Svc.Tenant, req.GetChannelId())
	if err != nil {
		return nil, err
	}
	return s.snapshot(ctx, emp.ID, "")
}

func (s *Server) Check(ctx context.Context, req *controlv1.CheckRequest) (*controlv1.CheckResponse, error) {
	p := principalFromProto(req.GetPrincipal())
	// 角色/开关/ACL 主体一律以 DB 为准：gRPC 调用方只提供身份，不传递权限（防伪造）。
	if p.MemberID != "" {
		m, err := s.Svc.Store.MemberByID(ctx, p.TenantID, p.MemberID)
		if err != nil {
			return &controlv1.CheckResponse{Allowed: false, Reason: "member_not_found"}, nil
		}
		p.Roles, p.DeptIDs, p.ACLSubjects, p.PermEpoch = m.Roles, m.DeptIDs, m.ACLSubjects, m.PermEpoch
		p.ManagerID = m.ManagerID
		// 停用与 epoch 漂移必须在网关侧 fail-closed（开关变更是秒级撤权）。
		if m.Status != "active" {
			return &controlv1.CheckResponse{Allowed: false, Reason: "member_disabled"}, nil
		}
		if req.GetPrincipal().GetPermEpoch() != 0 && req.GetPrincipal().GetPermEpoch() != m.PermEpoch {
			return &controlv1.CheckResponse{Allowed: false, Reason: "epoch_mismatch"}, nil
		}
	}
	var acl []domain.ACLEntry
	if req.GetResourceType() != "" && req.GetResourceId() != "" {
		acl, _ = s.Svc.Store.ACL(ctx, p.TenantID, req.GetResourceType(), req.GetResourceId())
	}
	res := s.Svc.Authz.Check(ctx, p, req.GetAction(), acl)
	return &controlv1.CheckResponse{Allowed: res.Allowed, Reason: res.Reason}, nil
}

func (s *Server) Stream(req *controlv1.StreamModelRequest, stream controlv1.ModelGateway_StreamServer) error {
	msgs := make([]app.ChatMessage, 0, len(req.GetMessages()))
	for _, m := range req.GetMessages() {
		msg := app.ChatMessage{Role: m.GetRole(), Content: m.GetContent(), ToolCallID: m.GetToolCallId()}
		for _, tc := range m.GetToolCalls() {
			msg.ToolCalls = append(msg.ToolCalls, app.ToolCall{ID: tc.GetId(), Name: tc.GetName(), Arguments: string(tc.GetArguments())})
		}
		msgs = append(msgs, msg)
	}
	tools := make([]app.ToolSchema, 0, len(req.GetTools()))
	for _, t := range req.GetTools() {
		tools = append(tools, app.ToolSchema{Name: t.GetName(), Schema: t.GetJsonSchema()})
	}
	res, err := s.Svc.ModelStreamForRoute(stream.Context(), app.ModelCall{
		TenantID: req.GetTenantId(), AgentOwnerID: req.GetAgentOwnerId(), Route: req.GetRoute(),
		Messages: msgs, Params: req.GetParams(), Tools: tools,
		DryRun: req.GetDryRun() || s.DryRun, Fallback: s.Model,
		OnDelta: func(delta string) error {
			return stream.Send(&controlv1.ModelChunk{Kind: controlv1.ModelChunk_KIND_TEXT, Text: delta})
		},
		OnReasoning: func(delta string) error {
			return stream.Send(&controlv1.ModelChunk{Kind: controlv1.ModelChunk_KIND_REASONING, Text: delta})
		},
		OnToolCall: func(call app.ToolCall) error {
			return stream.Send(&controlv1.ModelChunk{Kind: controlv1.ModelChunk_KIND_TOOL_CALL,
				ToolCall: &controlv1.ToolCall{Id: call.ID, Name: call.Name, Arguments: []byte(call.Arguments)}})
		},
	})
	if err != nil {
		_ = stream.Send(&controlv1.ModelChunk{Kind: controlv1.ModelChunk_KIND_ERROR,
			Error: &commonv1.Error{Code: "SB-MODEL-1001", Message: err.Error()}})
		return nil
	}
	return stream.Send(&controlv1.ModelChunk{Kind: controlv1.ModelChunk_KIND_USAGE, Truncated: res.Truncated,
		Usage: &commonv1.Usage{OutputTokens: res.Tokens, Cost: &commonv1.Money{MicroUsd: res.Tokens}}})
}

func principalOfMember(m *domain.Member) domain.Principal {
	return domain.Principal{TenantID: m.TenantID, MemberID: m.ID, Roles: m.Roles, DeptIDs: m.DeptIDs,
		ACLSubjects: m.ACLSubjects, PermEpoch: m.PermEpoch, Email: m.Email,
		ManagerID: m.ManagerID}
}

func principalFromProto(p *commonv1.Principal) domain.Principal {
	if p == nil {
		return domain.Principal{}
	}
	return domain.Principal{TenantID: p.GetTenantId(), MemberID: p.GetMemberId(), Roles: p.GetRoles()}
}

type notImplemented string

func (e notImplemented) Error() string   { return string(e) }
func errNotImplemented(msg string) error { return notImplemented(msg) }

// GetUserMode 返回某成员对某 Agent 的生效模式（runtime 提交时用；不传角色，防伪造）。
func (s *Server) GetUserMode(ctx context.Context, req *controlv1.GetUserModeRequest) (*controlv1.UserModeResponse, error) {
	mode, def, overridden := s.Svc.EffectiveMode(ctx, s.Svc.Tenant, req.GetEmployeeId(), req.GetMemberId())
	return &controlv1.UserModeResponse{EmployeeId: req.GetEmployeeId(), MemberId: req.GetMemberId(),
		Mode: mode, CreatorDefault: def, Overridden: overridden}, nil
}

// SetUserMode 供 IM 的 /mode 命令写自己的模式。
// SteerRun 是 IM `/steer` 的入口：im 只传 member_id，权限（本人 or approval.decide）由 cp 判。
// grpcCodeOf 把 HTTP 语义（404/409/429）翻成 gRPC code：IM 侧靠它区分「任务已结束」与「队列满」。
func grpcCodeOf(status int) codes.Code {
	switch status {
	case 404:
		return codes.NotFound
	case 409:
		return codes.FailedPrecondition
	case 429:
		return codes.ResourceExhausted
	case 403:
		return codes.PermissionDenied
	default:
		return codes.Internal
	}
}

func (s *Server) SteerRun(ctx context.Context, req *controlv1.SteerRunRequest) (*controlv1.SteerRunResponse, error) {
	m, err := s.Svc.Store.MemberByID(ctx, s.Svc.Tenant, req.GetMemberId())
	if err != nil {
		return nil, status.Error(codes.PermissionDenied, "成员不存在")
	}
	out, err := s.Svc.SteerRun(ctx,
		domain.Principal{TenantID: m.TenantID, MemberID: m.ID, Roles: m.Roles},
		req.GetRunId(), req.GetText())
	if err != nil {
		// 拒绝原因（404/409/429）必须原样上浮：IM 侧要据此给不同文案。
		var ae *app.AppError
		if errors.As(err, &ae) {
			return nil, status.Error(grpcCodeOf(ae.Status), ae.Message)
		}
		return nil, err
	}
	return &controlv1.SteerRunResponse{Accepted: out.Accepted, Status: out.Status,
		QueueDepth: int32(out.QueueDepth), Message: out.Message}, nil
}

func (s *Server) SetUserMode(ctx context.Context, req *controlv1.SetUserModeRequest) (*controlv1.UserModeResponse, error) {
	m, err := s.Svc.Store.MemberByID(ctx, s.Svc.Tenant, req.GetMemberId())
	if err != nil {
		return nil, status.Error(codes.PermissionDenied, "成员不存在")
	}
	v, err := s.Svc.SetMyAgentMode(ctx,
		domain.Principal{TenantID: m.TenantID, MemberID: m.ID, Roles: m.Roles},
		req.GetEmployeeId(), req.GetMode())
	if err != nil {
		return nil, err
	}
	return &controlv1.UserModeResponse{EmployeeId: v.EmployeeID, MemberId: req.GetMemberId(),
		Mode: v.Mode, CreatorDefault: v.CreatorDefault, Overridden: v.Overridden}, nil
}

// TeamNames 暴露租户权威分组字典（im-gateway 绑定群↔部门时校验拼写）。
func (s *Server) TeamNames(ctx context.Context, req *controlv1.TeamNamesRequest) (*controlv1.TeamNamesResponse, error) {
	tenant := req.GetTenantId()
	if tenant == "" {
		tenant = s.Svc.Tenant
	}
	teams, err := s.Svc.Store.ListTeams(ctx, tenant)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(teams))
	for _, t := range teams {
		names = append(names, t.Name)
	}
	return &controlv1.TeamNamesResponse{Names: names}, nil
}
