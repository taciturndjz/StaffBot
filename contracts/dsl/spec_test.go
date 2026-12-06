package dsl

import (
	"encoding/json"
	"strings"
	"testing"
)

const specFixture = `{
  "schema_version": "legacy-placeholder",
  "identity": {
    "name": "east-ops",
    "display_name": "值班运维助手",
    "soul_md": "# 角色\n你是运维值班专家。结论必须给依据。"
  },
  "model": {"route": "route:default-chat", "temperature": 0.2, "top_p": 0.9, "max_output_tokens": 2048},
  "memory": {"enabled": true, "window_turns": 8, "auto_compact": true, "compact_threshold_tokens": 24000, "long_term_enabled": true},
  "knowledge": {"source_ids": ["ks_1"], "top_k": 5},
  "tools": {"builtin": ["todo_write"], "mcp_servers": [], "deferred_threshold": 20},
  "skills": [{"name": "alarm-triage", "version": "v1"}],
  "guardrails": {
    "default_permission_mode": "default",
    "approval_rules": [{"tool_pattern": "memory.*", "action": "require_approval"}],
    "budget": {"max_steps": 10, "max_tokens": 64000, "max_elapsed_ms": 180000},
    "hooks": [{"event": "OnStop", "handler": "builtin:verify", "max_retries": 1}]
  }
}`

func TestParseAgentSpecAndDefaults(t *testing.T) {
	s, err := ParseAgentSpec([]byte(specFixture))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if s.Identity.DisplayName != "值班运维助手" || s.Knowledge.TopK != 5 {
		t.Fatalf("字段解析错误: %+v", s)
	}
	if issues := ValidateAgentSpec(s); len(issues) != 0 {
		t.Fatalf("合法 spec 不应有 issue: %v", issues)
	}
	if s.Hash() == "" || !strings.HasPrefix(s.Hash(), "sha256:") {
		t.Fatalf("hash 形态异常: %q", s.Hash())
	}

	// 同内容重新序列化 → 同一 hash（发布版本稳定性：格式化差异不能产生新版本）。
	raw, _ := json.Marshal(s)
	round, err := ParseAgentSpec(raw)
	if err != nil {
		t.Fatalf("round parse: %v", err)
	}
	if round.Hash() != s.Hash() {
		t.Fatal("同内容重新序列化必须得到同一 hash")
	}

	// 缺省值必须被补齐，否则 runtime 会拿到 0 值做危险默认（max_steps=0 永不执行）。
	var minimal AgentSpec
	if err := json.Unmarshal([]byte(`{"schema_version":"legacy-placeholder","identity":{"display_name":"X","soul_md":"y"}}`), &minimal); err != nil {
		t.Fatal(err)
	}
	minimal.applyDefaults()
	if minimal.Memory.WindowTurns != 6 || minimal.Memory.CompactThresholdTokens != DefaultCompactThresholdTokens {
		t.Fatalf("memory 默认值未补齐: %+v", minimal.Memory)
	}
	if minimal.Guardrails.Budget.MaxSteps != 12 || minimal.Model.Route == "" {
		t.Fatalf("budget/route 默认值未补齐: %+v", minimal)
	}
}

func TestValidateAgentSpecRejects(t *testing.T) {
	cases := map[string]func(s *AgentSpec){
		"缺 soul_md":       func(s *AgentSpec) { s.Identity.SoulMD = " " },
		"缺 display_name":  func(s *AgentSpec) { s.Identity.DisplayName = "" },
		"非法权限模式":          func(s *AgentSpec) { s.Guardrails.DefaultPermissionMode = "root" },
		"temperature 越界":  func(s *AgentSpec) { s.Model.Temperature = 3 },
		"top_p 越界":        func(s *AgentSpec) { s.Model.TopP = 1.5 },
		"top_k 越界":        func(s *AgentSpec) { s.Knowledge.TopK = 99 },
		"审批规则非法 action":   func(s *AgentSpec) { s.Guardrails.ApprovalRules[0].Action = "maybe" },
		"hook event 非法":   func(s *AgentSpec) { s.Guardrails.Hooks[0].Event = "OnWhatever" },
		"负向 window_turns": func(s *AgentSpec) { s.Memory.WindowTurns = -1 },
	}
	for name, mutate := range cases {
		s, err := ParseAgentSpec([]byte(specFixture))
		if err != nil {
			t.Fatal(err)
		}
		mutate(s)
		if issues := ValidateAgentSpec(s); len(issues) == 0 {
			t.Fatalf("%s 应被拒绝", name)
		}
	}
}

// 历史行里残留的 schema_version 不影响解析（唯一规格，没有第二套文档类型）。
func TestParseIgnoresLegacySchemaVersion(t *testing.T) {
	s, err := ParseAgentSpec([]byte(`{"schema_version":"legacy-placeholder","identity":{"display_name":"X","soul_md":"y"}}`))
	if err != nil {
		t.Fatalf("历史 schema_version 不应导致解析失败: %v", err)
	}
	if s.Identity.DisplayName != "X" {
		t.Fatalf("解析错误: %+v", s)
	}
}
