package app

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/openai/openai-go"
	"github.com/openai/openai-go/option"
	"github.com/openai/openai-go/shared"
)

// ModelClient 基于官方 openai-go SDK 的 OpenAI 兼容流式客户端（支持 OpenAI/DeepSeek/通义/豆包等）。
// ChatMessage 是模型网关的最小消息体（role: system|user|assistant|tool），
// 支持原生 function calling：assistant 带 ToolCalls，tool 用 ToolCallID 回填结果。
type ChatMessage struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
}

// ToolCall 是模型返回的一次工具调用。
type ToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments,omitempty"`
}

// ToolSchema 是暴露给模型的工具声明（JSON Schema 原文）。
type ToolSchema struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Schema      []byte `json:"schema,omitempty"`
}

type ModelClient struct {
	BaseURL   string
	APIKey    string
	ModelName string
	HTTP      *http.Client
}

func NewModelClient(baseURL, apiKey, modelName string) *ModelClient {
	if modelName == "" {
		modelName = "default"
	}
	return &ModelClient{
		BaseURL:   baseURL,
		APIKey:    apiKey,
		ModelName: modelName,
		HTTP:      &http.Client{Timeout: 120 * time.Second},
	}
}

func (m *ModelClient) Enabled() bool { return m != nil && m.BaseURL != "" && m.APIKey != "" }

func (m *ModelClient) sdkClient() openai.Client {
	opts := []option.RequestOption{
		option.WithAPIKey(m.APIKey),
		option.WithBaseURL(strings.TrimRight(m.BaseURL, "/") + "/"),
	}
	if m.HTTP != nil {
		opts = append(opts, option.WithHTTPClient(m.HTTP))
	}
	return openai.NewClient(opts...)
}

// StreamResult 是一次流式补全的收口信息。
type StreamResult struct {
	Tokens int64
	// Truncated 表示上游 finish_reason = length / max_tokens：输出被长度上限截断，
	// runtime 必须据此作废被截断的工具参数（半截 JSON 执行出去等于乱写数据）。
	Truncated bool
}

// Stream 发起真 SSE 流式补全，每收到文本片段即回调 onDelta，并在流结束时返回 token 消耗。
func (m *ModelClient) Stream(ctx context.Context, messages []ChatMessage, onDelta func(string) error) (int64, error) {
	res, err := m.StreamWithTools(ctx, messages, nil, nil, nil, onDelta)
	return res.Tokens, err
}

// StreamWithTools 是唯一的流式实现：透传工具声明 + 按 index 聚合 SSE delta.tool_calls。
// 分片聚合是原生 function calling 的关键：name/arguments 会跨多个 chunk 到达，必须拼完整再交给上层。
func (m *ModelClient) StreamWithTools(ctx context.Context, messages []ChatMessage, params map[string]float64,
	tools []ToolSchema, onToolCall func(ToolCall) error, onDelta func(string) error) (StreamResult, error) {
	return m.StreamWithHooks(ctx, messages, params, tools, onToolCall, onDelta, nil)
}

// StreamWithHooks 在 StreamWithTools 之上多一个「思维链回调」。
// reasoning_content 不是 OpenAI 标准字段，openai-go 只把它放进 ExtraFields，必须自己取。
func (m *ModelClient) StreamWithHooks(ctx context.Context, messages []ChatMessage, params map[string]float64,
	tools []ToolSchema, onToolCall func(ToolCall) error, onDelta func(string) error,
	onReasoning func(string) error) (StreamResult, error) {
	model := m.ModelName
	if model == "" {
		model = "default"
	}
	req := openai.ChatCompletionNewParams{
		Model:         shared.ChatModel(model),
		StreamOptions: openai.ChatCompletionStreamOptionsParam{IncludeUsage: openai.Bool(true)},
	}
	// 出站工具名必须转成 OpenAI function.name 的字符集（^[a-zA-Z0-9_-]{1,64}$）。
	// 本仓内置工具用 `fs.read` / `sys:ask_user` / `mcp:<server>.<tool>` 这种带分隔符的名字，
	// 多数网关（含 WorkBuddy）会直接 400 「invalid request parameters」把整次调用打回。
	// 转换只在出站/回程边界做，domain 与 harness 里的名字仍是规范名。
	wire2canon := make(map[string]string, len(tools))
	wireName := func(name string) string {
		if name == "" {
			return name
		}
		wire := wireToolName(name)
		if prev, dup := wire2canon[wire]; dup && prev != name {
			// 撞名（如同时存在 fs.read 与 fs_read）：不转换，宁可让网关明确报错，
			// 也不能把一次工具调用静默派给另一个工具。
			return name
		}
		wire2canon[wire] = name
		return wire
	}
	req.Messages = toOpenAIMessages(messages, wireName)
	if len(tools) > 0 {
		for _, t := range tools {
			def := shared.FunctionDefinitionParam{Name: wireName(t.Name)}
			if t.Description != "" {
				def.Description = openai.String(t.Description)
			}
			if len(t.Schema) > 0 {
				var schema map[string]any
				if err := json.Unmarshal(t.Schema, &schema); err == nil {
					def.Parameters = shared.FunctionParameters(schema)
				}
			}
			req.Tools = append(req.Tools, openai.ChatCompletionToolParam{Function: def})
		}
	}
	if v, ok := params["temperature"]; ok {
		req.Temperature = openai.Float(v)
	}
	if v, ok := params["top_p"]; ok {
		req.TopP = openai.Float(v)
	}
	if v, ok := params["max_tokens"]; ok && v >= 1 {
		req.MaxCompletionTokens = openai.Int(int64(v))
	}
	cli := m.sdkClient()
	stream := cli.Chat.Completions.NewStreaming(ctx, req)
	defer stream.Close()

	var acc strings.Builder
	var res StreamResult
	// toolAcc 按 index 聚合：同一个调用的 id/name/arguments 可能分散在任意多个 chunk 里。
	type toolAcc struct {
		call ToolCall
	}
	accs := map[int64]*toolAcc{}
	order := []int64{}

	for stream.Next() {
		chunk := stream.Current()
		if len(chunk.Choices) > 0 {
			if fr := string(chunk.Choices[0].FinishReason); fr == "length" || fr == "max_tokens" {
				res.Truncated = true
			}
			delta := chunk.Choices[0].Delta
			if onReasoning != nil {
				// 注意：openai-go 的 Field.Valid() 对差集字段恒为 false（它只反映 schema 里已知的字段），
				// 这里只能看 Raw()。写成 Valid() 会让思维链永远取不到。
				if f, ok := delta.JSON.ExtraFields["reasoning_content"]; ok {
					var think string
					if json.Unmarshal([]byte(f.Raw()), &think) == nil && think != "" {
						if err := onReasoning(think); err != nil {
							return res, err
						}
					}
				}
			}
			if delta.Content != "" {
				acc.WriteString(delta.Content)
				if onDelta != nil {
					if err := onDelta(delta.Content); err != nil {
						return res, err
					}
				}
			}
			for _, tc := range delta.ToolCalls {
				a := accs[tc.Index]
				if a == nil {
					a = &toolAcc{}
					accs[tc.Index] = a
					order = append(order, tc.Index)
				}
				if tc.ID != "" {
					a.call.ID = tc.ID
				}
				if tc.Function.Name != "" {
					a.call.Name += tc.Function.Name
				}
				if tc.Function.Arguments != "" {
					a.call.Arguments += tc.Function.Arguments
				}
			}
		}
		if chunk.Usage.TotalTokens > 0 {
			res.Tokens = chunk.Usage.TotalTokens
		}
	}
	if err := stream.Err(); err != nil {
		return res, err
	}
	if onToolCall != nil {
		for _, idx := range order {
			call := accs[idx].call
			if call.Name == "" {
				continue
			}
			if call.ID == "" {
				call.ID = "call_" + strconv.Itoa(int(idx))
			}
			if canon, ok := wire2canon[call.Name]; ok {
				call.Name = canon
			}
			if err := onToolCall(call); err != nil {
				return res, err
			}
		}
	}
	if res.Tokens == 0 && acc.Len() > 0 {
		res.Tokens = max(int64(len([]rune(acc.String()))/2), 1)
	}
	return res, nil
}

// Chat 是非流式便捷包装：收集全部增量后返回完整文本与 token 数。
func (m *ModelClient) Chat(ctx context.Context, messages []ChatMessage) (string, int64, error) {
	var b strings.Builder
	tokens, err := m.Stream(ctx, messages, func(delta string) error {
		b.WriteString(delta)
		return nil
	})
	return b.String(), tokens, err
}

// wireToolName 把规范工具名转成 OpenAI function.name 允许的字符集
// （^[a-zA-Z0-9_-]{1,64}$）：`fs.read` → `fs_read`，`mcp:gh.search` → `mcp_gh_search`。
func wireToolName(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	return b.String()
}

func toOpenAIMessages(messages []ChatMessage, wireName func(string) string) []openai.ChatCompletionMessageParamUnion {
	out := make([]openai.ChatCompletionMessageParamUnion, 0, len(messages))
	for _, msg := range messages {
		switch msg.Role {
		case "system":
			out = append(out, openai.SystemMessage(msg.Content))
		case "assistant":
			if len(msg.ToolCalls) == 0 {
				out = append(out, openai.AssistantMessage(msg.Content))
				continue
			}
			// 带 tool_calls 的 assistant 消息必须显式构造，否则会被压成纯文本。
			param := openai.ChatCompletionAssistantMessageParam{}
			if msg.Content != "" {
				param.Content = openai.ChatCompletionAssistantMessageParamContentUnion{OfString: openai.String(msg.Content)}
			}
			for _, tc := range msg.ToolCalls {
				param.ToolCalls = append(param.ToolCalls, openai.ChatCompletionMessageToolCallParam{
					ID: tc.ID,
					Function: openai.ChatCompletionMessageToolCallFunctionParam{
						Name: wireName(tc.Name), Arguments: tc.Arguments,
					},
				})
			}
			out = append(out, openai.ChatCompletionMessageParamUnion{OfAssistant: &param})
		case "tool":
			out = append(out, openai.ToolMessage(msg.Content, msg.ToolCallID))
		default:
			out = append(out, openai.UserMessage(msg.Content))
		}
	}
	return out
}
