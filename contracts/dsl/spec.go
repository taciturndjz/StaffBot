package dsl

import (
	"encoding/json"
	"fmt"
	"strings"
)

// AgentSpec 是 Agent 的唯一声明式规格：交给 runtime 的 Agent Harness 执行。
// 没有 schema_version、没有第二套文档类型——一份 JSON 就是一个 Agent。

type AgentIdentity struct {
	Name               string   `json:"name"`
	DisplayName        string   `json:"display_name"`
	Avatar             string   `json:"avatar,omitempty"`
	SoulMD             string   `json:"soul_md,omitempty"`
	OpeningStatement   string   `json:"opening_statement,omitempty"`
	SuggestedQuestions []string `json:"suggested_questions,omitempty"`
}

type AgentModelConfig struct {
	Route           string  `json:"route"`
	Temperature     float64 `json:"temperature,omitempty"`
	TopP            float64 `json:"top_p,omitempty"`
	MaxOutputTokens int     `json:"max_output_tokens,omitempty"`
}

type AgentMemoryConfig struct {
	Enabled                bool `json:"enabled"`
	WindowTurns            int  `json:"window_turns,omitempty"`
	AutoCompact            bool `json:"auto_compact"`
	CompactThresholdTokens int  `json:"compact_threshold_tokens,omitempty"`
	// LongTermEnabled 打开长期用户记忆（rt.user_memory，严格按人隔离）。
	LongTermEnabled bool `json:"long_term_enabled"`
}

type AgentKnowledgeConfig struct {
	SourceIDs      []string `json:"source_ids,omitempty"`
	TopK           int      `json:"top_k,omitempty"`
	HybridEnabled  bool     `json:"hybrid_enabled,omitempty"`
	FeishuAuthMode string   `json:"feishu_auth_mode,omitempty"`
}

type AgentToolsConfig struct {
	Builtin           []string `json:"builtin,omitempty"`
	MCPServers        []string `json:"mcp_servers,omitempty"`
	DeferredThreshold int      `json:"deferred_threshold,omitempty"`
}

type AgentSkillRef struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
}

// ApprovalRule 声明「哪类工具必须人工审批」；action ∈ allow|deny|require_approval。
type ApprovalRule struct {
	ToolPattern string `json:"tool_pattern"`
	Action      string `json:"action"`
}

type AgentBudget struct {
	MaxSteps     int   `json:"max_steps,omitempty"`
	MaxTokens    int64 `json:"max_tokens,omitempty"`
	MaxElapsedMS int64 `json:"max_elapsed_ms,omitempty"`
	// MaxToolFailures 是「同一工具」在本次会话内的故障熔断阈值（默认 3）。
	MaxToolFailures int `json:"max_tool_failures,omitempty"`
}

// HookSpec 是声明式 hook：event ∈ BeforeRun|BeforeModel|PreToolUse|PostToolUse|OnStop。
type HookSpec struct {
	Event      string `json:"event"`
	Handler    string `json:"handler"`
	MaxRetries int    `json:"max_retries,omitempty"`
}

type AgentGuardrails struct {
	DefaultPermissionMode string         `json:"default_permission_mode,omitempty"`
	ApprovalRules         []ApprovalRule `json:"approval_rules,omitempty"`
	Budget                AgentBudget    `json:"budget,omitempty"`
	Hooks                 []HookSpec     `json:"hooks,omitempty"`
}

type AgentSpec struct {
	Identity   AgentIdentity        `json:"identity"`
	Model      AgentModelConfig     `json:"model"`
	Memory     AgentMemoryConfig    `json:"memory"`
	Knowledge  AgentKnowledgeConfig `json:"knowledge,omitempty"`
	Tools      AgentToolsConfig     `json:"tools,omitempty"`
	Skills     []AgentSkillRef      `json:"skills,omitempty"`
	Guardrails AgentGuardrails      `json:"guardrails,omitempty"`
}

// ParseAgentSpec 解析并补齐默认值；不合法直接返回错误（契约先行，不做尽力而为的宽容解析）。
// 历史行里残留的 schema_version 等未知字段按 JSON 语义忽略，不影响解析。
func ParseAgentSpec(raw []byte) (*AgentSpec, error) {
	var s AgentSpec
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, fmt.Errorf("agent spec 解析失败: %w", err)
	}
	s.applyDefaults()
	return &s, nil
}

func (s *AgentSpec) applyDefaults() {
	if s.Memory.WindowTurns <= 0 {
		s.Memory.WindowTurns = 6
	}
	if s.Memory.CompactThresholdTokens <= 0 {
		s.Memory.CompactThresholdTokens = DefaultCompactThresholdTokens
	}
	if s.Knowledge.TopK <= 0 {
		s.Knowledge.TopK = 5
	}
	if s.Guardrails.Budget.MaxSteps <= 0 {
		s.Guardrails.Budget.MaxSteps = 12
	}
	if s.Guardrails.DefaultPermissionMode == "" {
		s.Guardrails.DefaultPermissionMode = "default"
	}
	if s.Model.Route == "" {
		s.Model.Route = "route:default-chat"
	}
}

// ValidateAgentSpec 是确定性校验（同输入必同输出，便于单测与门禁）。
func ValidateAgentSpec(s *AgentSpec) []Issue {
	var issues []Issue
	add := func(field, code, msg string) {
		issues = append(issues, Issue{NodeID: field, Code: code, Message: msg})
	}
	if s == nil {
		add("spec", "SPEC_EMPTY", "spec 为空")
		return issues
	}
	if strings.TrimSpace(s.Identity.DisplayName) == "" {
		add("identity.display_name", "SPEC_IDENTITY", "display_name 必填")
	}
	if strings.TrimSpace(s.Identity.SoulMD) == "" {
		add("identity.soul_md", "SPEC_IDENTITY", "soul_md 必填（Agent 的角色与准则）")
	}
	if !ValidPermissionMode(s.Guardrails.DefaultPermissionMode) {
		add("guardrails.default_permission_mode", "SPEC_PERMISSION_MODE",
			"permission_mode 只能是 plan|default|accept_edits|bypass")
	}
	if s.Model.Temperature < 0 || s.Model.Temperature > 2 {
		add("model.temperature", "SPEC_MODEL", "temperature 必须在 [0,2]")
	}
	if s.Model.TopP < 0 || s.Model.TopP > 1 {
		add("model.top_p", "SPEC_MODEL", "top_p 必须在 [0,1]")
	}
	if s.Memory.WindowTurns < 0 {
		add("memory.window_turns", "SPEC_MEMORY", "window_turns 不能为负")
	}
	if s.Memory.CompactThresholdTokens < 0 {
		add("memory.compact_threshold_tokens", "SPEC_MEMORY", "compact_threshold_tokens 不能为负")
	}
	if s.Knowledge.TopK < 0 || s.Knowledge.TopK > 20 {
		add("knowledge.top_k", "SPEC_KNOWLEDGE", "top_k 必须在 [0,20]")
	}
	for i, r := range s.Guardrails.ApprovalRules {
		switch r.Action {
		case "allow", "deny", "require_approval":
		default:
			add(fmt.Sprintf("guardrails.approval_rules[%d]", i), "SPEC_APPROVAL",
				"action 只能是 allow|deny|require_approval")
		}
		if strings.TrimSpace(r.ToolPattern) == "" {
			add(fmt.Sprintf("guardrails.approval_rules[%d].tool_pattern", i), "SPEC_APPROVAL", "tool_pattern 必填")
		}
	}
	for i, h := range s.Guardrails.Hooks {
		if !validHookEvent(h.Event) {
			add(fmt.Sprintf("guardrails.hooks[%d].event", i), "SPEC_HOOK", "未知 hook event: "+h.Event)
		}
	}
	if s.Guardrails.Budget.MaxSteps < 0 {
		add("guardrails.budget.max_steps", "SPEC_BUDGET", "max_steps 不能为负")
	}
	// 声明了知识源就必须能检索；反之没声明就不要白调一次 Retrieve。
	if len(s.Knowledge.SourceIDs) > 0 && s.Knowledge.TopK <= 0 {
		add("knowledge.top_k", "SPEC_KNOWLEDGE", "声明了 source_ids 时 top_k 必须 > 0")
	}
	return issues
}

func validHookEvent(e string) bool {
	switch e {
	case HookBeforeRun, HookBeforeModel, HookPreToolUse, HookPostToolUse, HookOnStop:
		return true
	}
	return false
}

// Hash 是规范 JSON 的 SHA-256：发布后不可变（任何改动都是新版本 + 新 hash）。
func (s *AgentSpec) Hash() string {
	raw, err := json.Marshal(s)
	if err != nil {
		return ""
	}
	return HashBytes(raw)
}
