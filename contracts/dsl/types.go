package dsl

import (
	"crypto/sha256"
	"encoding/hex"
)

// 本文件只放「跨层共享的纯数据类型」：AgentSpec / Harness 与 runtime、control-plane、
// im-gateway 共用的最小词汇表。执行内核（DAG 图引擎）已整体退役，这里不再有任何图结构。

// Button 是人工审批 / 追问卡片上的一个按钮（ID 即回调决策值）。
type Button struct {
	ID    string `json:"id"`
	Text  string `json:"text"`
	Style string `json:"style,omitempty"`
}

// Issue 是一条确定性校验失败（NodeID 为出错字段的路径，沿用旧字段名以便前端不用改）。
type Issue struct {
	NodeID  string `json:"node_id"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (i Issue) String() string { return i.NodeID + ": " + i.Code + " " + i.Message }

// HashBytes 是任意状态 / 文档的 sha256 指纹（spec hash 与 checkpoint.state_hash 共用）。
func HashBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// ChatMessage 是多轮会话历史消息（system|user|assistant|tool）。
// tool 消息必须带 ToolCallID；assistant 消息可携带 ToolCalls（原生 function calling）。
type ChatMessage struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
}

// ToolCall 是模型返回的一次工具调用（Arguments 为 JSON 原文）。
type ToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments,omitempty"`
}

// ToolSchema 是原生工具声明（JSON Schema 原文）。
type ToolSchema struct {
	Name        string
	Description string
	Schema      []byte
}

// LLMRequest 是一次模型网关调用。
type LLMRequest struct {
	NodeID      string
	ModelRef    string
	System      string
	Prompt      string
	History     []ChatMessage
	ToolSchemas []ToolSchema
	Params      map[string]float64
	TenantID    string
	RunID       string
	// AgentOwnerID 是 Agent 创建者：模型网关按它做撤权判定（不按调用人）。
	AgentOwnerID string
	// OnDelta 非空时，ModelGateway 每收到 SSE 分片即刻回调，实现真流式推送。
	OnDelta func(delta string)
	// OnReasoning 非空时逐片回调模型的思维链（reasoning_content）。
	// 与 OnDelta 分开：它不能混进回答正文，否则会被当成答案渲染/投递。
	OnReasoning func(delta string)
}

// LLMResult 是一次模型调用的结果。
type LLMResult struct {
	Text   string
	Tokens int64
	// Truncated 表示模型因输出长度上限被截断（finish_reason = length / max_tokens）。
	Truncated bool
	// ToolCalls 是原生 function calling 返回的工具调用（空表示纯文本回答）。
	ToolCalls []ToolCall
}

// DefaultCompactThresholdTokens 是「历史估算 token 超过它就压缩」的默认值（Claude Code 量级）。
const DefaultCompactThresholdTokens = 24000

// PermissionModes 是可选的权限模式（与 Claude Code 的 plan/default/acceptEdits/bypass 对齐）。
var PermissionModes = []struct {
	Key   string
	Label string
	Desc  string
}{
	{"plan", "Plan · 只读规划", "不执行：先输出计划，人工确认后才继续；不暴露任何工具"},
	{"default", "Default · 每次确认", "每次执行前都发人工确认卡片（IM 卡片 / 控制台内联批准）"},
	{"accept_edits", "Accept Edits · 自动执行", "自动执行，仅在发布上线、渠道绑定、共享、删除等控制面动作时审批"},
	{"bypass", "Bypass · 全自动", "不插入任何人工确认；创建者与使用者都可自由切换（approval_rules 仍会拦截）"},
}

// ValidPermissionMode 校验模式字符串（空串视为 default，兼容旧数据）。
func ValidPermissionMode(m string) bool {
	switch m {
	case "", "plan", "default", "accept_edits", "bypass":
		return true
	}
	return false
}
