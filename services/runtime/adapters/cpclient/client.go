// Package cpclient 是 runtime 到 control-plane 的 gRPC 适配器
// （EmployeeService 快照 + ModelGateway 流式收齐）。
package cpclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/encoding/protojson"

	"staffbot/contracts/dsl"
	commonv1 "staffbot/contracts/gen/go/staffbot/common/v1"
	controlv1 "staffbot/contracts/gen/go/staffbot/control/v1"
	knowledgev1 "staffbot/contracts/gen/go/staffbot/knowledge/v1"
	"staffbot/kit/discovery"
	"staffbot/services/runtime/ports"
)

type Client struct {
	emp   controlv1.EmployeeServiceClient
	model controlv1.ModelGatewayClient
	know  knowledgev1.KnowledgeServiceClient
	conn  *grpc.ClientConn
	route string
}

func Dial(addr, defaultRoute string) (*Client, error) {
	conn, err := discovery.DialGRPC(addr)
	if err != nil {
		return nil, fmt.Errorf("grpc dial %s: %w", addr, err)
	}
	return &Client{
		emp:   controlv1.NewEmployeeServiceClient(conn),
		model: controlv1.NewModelGatewayClient(conn),
		know:  knowledgev1.NewKnowledgeServiceClient(conn),
		conn:  conn,
		route: defaultRoute,
	}, nil
}

func (c *Client) Close() error { return c.conn.Close() }

// GetVersion 实现 ports.Directory。
func (c *Client) GetVersion(ctx context.Context, employeeID, versionID string) (*ports.Snapshot, error) {
	snap, err := c.emp.GetVersion(ctx, &controlv1.GetVersionRequest{EmployeeId: employeeID, VersionId: versionID})
	if err != nil {
		return nil, err
	}
	return &ports.Snapshot{
		EmployeeID: snap.GetEmployeeId(), VersionID: snap.GetVersionId(), Version: snap.GetVersion(),
		DSLHash: snap.GetDslHash(), DSL: snap.GetDsl(), OwnerID: snap.GetOwnerId(),
	}, nil
}

// Chat 实现 ports.ModelGateway：把流式 chunk 收齐成一次结果（含原生 tool_calls）。
func (c *Client) Chat(ctx context.Context, req dsl.LLMRequest) (dsl.LLMResult, error) {
	route := req.ModelRef
	if route == "" {
		route = c.route
	}
	msgs := []*controlv1.ChatMessage{}
	if req.System != "" {
		msgs = append(msgs, &controlv1.ChatMessage{Role: "system", Content: req.System})
	}
	for _, h := range req.History {
		msg := &controlv1.ChatMessage{Role: h.Role, Content: h.Content, ToolCallId: h.ToolCallID}
		for _, tc := range h.ToolCalls {
			msg.ToolCalls = append(msg.ToolCalls, &controlv1.ToolCall{
				Id: tc.ID, Name: tc.Name, Arguments: []byte(tc.Arguments)})
		}
		if msg.Content == "" && len(msg.ToolCalls) == 0 && msg.ToolCallId == "" {
			continue
		}
		msgs = append(msgs, msg)
	}
	if req.Prompt != "" {
		msgs = append(msgs, &controlv1.ChatMessage{Role: "user", Content: req.Prompt})
	}
	tools := make([]*controlv1.ToolSchema, 0, len(req.ToolSchemas))
	for _, t := range req.ToolSchemas {
		tools = append(tools, &controlv1.ToolSchema{Name: t.Name, JsonSchema: t.Schema})
	}
	stream, err := c.model.Stream(ctx, &controlv1.StreamModelRequest{
		Route: route, Messages: msgs, Tools: tools, Params: req.Params,
		TenantId: req.TenantID, RunId: req.RunID, NodeId: req.NodeID, AgentOwnerId: req.AgentOwnerID,
	})
	if err != nil {
		return dsl.LLMResult{}, err
	}
	var text string
	var tokens int64
	var truncated bool
	var calls []dsl.ToolCall
	for {
		chunk, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return dsl.LLMResult{}, err
		}
		switch chunk.GetKind() {
		case controlv1.ModelChunk_KIND_TEXT:
			delta := chunk.GetText()
			text += delta
			if req.OnDelta != nil && delta != "" {
				req.OnDelta(delta)
			}
		case controlv1.ModelChunk_KIND_REASONING:
			// 思维链单独回调：混进 text 会被当成答案正文，直接投递到 IM。
			if req.OnReasoning != nil {
				if d := chunk.GetText(); d != "" {
					req.OnReasoning(d)
				}
			}
		case controlv1.ModelChunk_KIND_TOOL_CALL:
			if tc := chunk.GetToolCall(); tc != nil {
				calls = append(calls, dsl.ToolCall{ID: tc.GetId(), Name: tc.GetName(), Arguments: string(tc.GetArguments())})
			}
		case controlv1.ModelChunk_KIND_USAGE:
			if u := chunk.GetUsage(); u != nil {
				tokens = u.GetInputTokens() + u.GetOutputTokens()
			}
			truncated = chunk.GetTruncated()
		case controlv1.ModelChunk_KIND_ERROR:
			return dsl.LLMResult{}, fmt.Errorf("model: %s", chunk.GetError().GetMessage())
		}
	}
	return dsl.LLMResult{Text: text, Tokens: tokens, Truncated: truncated, ToolCalls: calls}, nil
}

var _ ports.Directory = (*Client)(nil)
var _ ports.ModelGateway = (*Client)(nil)

// Retrieve 实现 ports.Knowledge：把 run 的 principal 原样带给 control-plane，
// 由它用 DB 判定 ACL 并在 SQL 里过滤（runtime 不持有权限模型）。
func (c *Client) Retrieve(ctx context.Context, principal []byte, sourceIDs []string, query string, topK int,
	chatType, groupTeam string) (ports.KnowledgeResult, error) {
	// run.Principal 是运行时用 protojson 序列化的 Principal（lowerCamelCase），必须用同一个解码器还原；
	// 解不开就失败——否则会以「空身份」检索，ACL 只剩 canGovern 分支，等于静默丢资料。
	var p commonv1.Principal
	if len(principal) > 0 {
		if err := protojson.Unmarshal(principal, &p); err != nil {
			return ports.KnowledgeResult{}, fmt.Errorf("principal 解析失败: %w", err)
		}
	}
	req := newRetrieveRequest(&p, sourceIDs, query, topK, chatType, groupTeam)
	resp, err := c.know.Retrieve(ctx, &req)
	if err != nil {
		return ports.KnowledgeResult{}, err
	}
	var sb strings.Builder
	for i, ch := range resp.GetChunks() {
		if i > 0 {
			sb.WriteString("\n\n")
		}
		title := ch.GetDocTitle()
		if s := ch.GetSection(); s != "" {
			title += " · " + s
		}
		sb.WriteString("### " + title + "\n" + ch.GetText())
	}
	stats := resp.GetStats()
	return ports.KnowledgeResult{Text: sb.String(), ACLFiltered: int(stats.GetAclFiltered()), Degraded: stats.GetDegraded()}, nil
}

// newRetrieveRequest 抽出请求构造（纯函数）：会话上下文一旦漏传，木桶就会按
// 提问人团队算而不是群的部门 —— 那是越权，且从答案上看不出来。所以单独测它。
func newRetrieveRequest(p *commonv1.Principal, sourceIDs []string, query string, topK int,
	chatType, groupTeam string) knowledgev1.RetrieveRequest {
	// 指针传参：proto 消息内含 mutex，按值复制会被 vet 拦下（也确实不安全）。
	return knowledgev1.RetrieveRequest{
		TenantId: p.GetTenantId(), Principal: p, DatasetIds: sourceIDs, Query: query, TopK: int32(topK),
		ChatType: chatType, GroupTeam: groupTeam,
	}
}
