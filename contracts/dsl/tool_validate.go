package dsl

import (
	"encoding/json"
	"fmt"
	"strings"
)

// 工具入参预校验：在「审批门 / 熔断门 / 下游执行」之前挡掉明显不合法的参数。
//
// 为什么值得单开一层（对标 pi-agent 的 validateToolArguments）：
//   - 半截 JSON（输出被截断、模型手抖）拿去执行，等于把错误变成副作用；
//   - 参数错误本来就不该浪费一次审批卡（用户点了批准才发现参数是坏的）；
//   - 判成 business 后模型能自己改，比「工具层 500」的可恢复性高得多。
//
// 只校验 required 与「非空」，不做完整 JSON Schema 解释器：够挡掉绝大多数白烧下游的情况，
// 又不至于把 schema 方言差异变成运行时故障。
type toolSchemaDoc struct {
	Type       string                     `json:"type"`
	Required   []string                   `json:"required"`
	Properties map[string]json.RawMessage `json:"properties"`
}

// ValidateToolArguments 返回 (给模型看的错误文案, 是否通过)。空参数视为 `{}`。
func ValidateToolArguments(rawArgs string, schema json.RawMessage) (string, bool) {
	args := strings.TrimSpace(rawArgs)
	if args == "" {
		args = "{}"
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(args), &obj); err != nil {
		return "参数格式错误：不是合法的 JSON 对象，请按 schema 修正后重试。", false
	}
	if obj == nil {
		// 字面量 null 也会成功反序列化成 nil map。
		return "参数格式错误：必须是 JSON 对象（不能是 null），请按 schema 修正后重试。", false
	}
	if len(schema) == 0 {
		return "", true
	}
	var doc toolSchemaDoc
	if err := json.Unmarshal(schema, &doc); err != nil {
		// schema 本身坏了是契约问题，不该反过来惩罚模型：放行，交给执行器报错。
		return "", true
	}
	missing := make([]string, 0, 2)
	for _, name := range doc.Required {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		v, ok := obj[name]
		if !ok || isEmptyArgValue(v) {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return fmt.Sprintf("参数格式错误：缺少必填字段 %s，请按 schema 补齐后重试。",
			strings.Join(missing, " / ")), false
	}
	return "", true
}

// isEmptyArgValue：null / 空白字符串 / 空数组或空对象 都算「没给」。
func isEmptyArgValue(v any) bool {
	switch t := v.(type) {
	case nil:
		return true
	case string:
		return strings.TrimSpace(t) == ""
	case []any:
		return len(t) == 0
	case map[string]any:
		return len(t) == 0
	}
	return false
}
