package dsl

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

// FormInputTool 是「一次收集多个结构化参数」的元工具（对标 sys:ask_user）。
// 由 Harness 消化（挂起 → 用户提交 → 回填 tool 观察），不进审批门、不计熔断。
const FormInputTool = "sys:form_input"

// 表单上限：再多一屏放不下，人也不会填。
const (
	FormMaxFields      = 12
	formMaxLabelRunes  = 200
	formMaxOptionRunes = 120
)

// FormField 是一个表单项。type ∈ text|textarea|select|boolean|number。
type FormField struct {
	Name        string   `json:"name"`
	Label       string   `json:"label"`
	Type        string   `json:"type"`
	Required    bool     `json:"required,omitempty"`
	Options     []string `json:"options,omitempty"`
	Placeholder string   `json:"placeholder,omitempty"`
	Default     any      `json:"default,omitempty"`
}

// FormSchema 是一张表单（挂起卡片的 payload 就是它）。
type FormSchema struct {
	Title       string      `json:"title"`
	Description string      `json:"description,omitempty"`
	Fields      []FormField `json:"fields"`
}

var formTypes = map[string]bool{"text": true, "textarea": true, "select": true, "boolean": true, "number": true}

// ValidateFormSchema 返回空串表示合法，否则是「给模型看的」修正原因。
//
// 非法 schema **绝不**推送给用户：用户面对缺 options 的下拉框无从下手，
// 而模型看到具体原因可以自己改一版（与参数预校验同口径）。
func ValidateFormSchema(s *FormSchema) string {
	if s == nil {
		return "sys:form_input 需要参数 {title, fields[]}"
	}
	if strings.TrimSpace(s.Title) == "" {
		return "title 不能为空"
	}
	if len(s.Fields) == 0 {
		return "fields 不能为空：至少 1 个字段"
	}
	if len(s.Fields) > FormMaxFields {
		return fmt.Sprintf("fields 最多 %d 个（收到 %d 个）", FormMaxFields, len(s.Fields))
	}
	seen := map[string]bool{}
	for i, f := range s.Fields {
		name := strings.TrimSpace(f.Name)
		if name == "" {
			return fmt.Sprintf("第 %d 个字段缺 name", i+1)
		}
		if seen[name] {
			return fmt.Sprintf("字段 name 重复：%s", name)
		}
		seen[name] = true
		if strings.TrimSpace(f.Label) == "" {
			return fmt.Sprintf("字段 %s 缺 label", name)
		}
		if utf8.RuneCountInString(f.Label) > formMaxLabelRunes {
			return fmt.Sprintf("字段 %s 的 label 超过 %d 字", name, formMaxLabelRunes)
		}
		if !formTypes[f.Type] {
			return fmt.Sprintf("字段 %s 的 type=%q 不合法，只能是 text|textarea|select|boolean|number", name, f.Type)
		}
		if f.Type == "select" {
			if len(f.Options) == 0 {
				return fmt.Sprintf("字段 %s 是 select，必须提供 options", name)
			}
			for _, o := range f.Options {
				if strings.TrimSpace(o) == "" {
					return fmt.Sprintf("字段 %s 的 options 里有空选项", name)
				}
				if utf8.RuneCountInString(o) > formMaxOptionRunes {
					return fmt.Sprintf("字段 %s 的选项过长：%s", name, o)
				}
			}
		} else if len(f.Options) > 0 {
			return fmt.Sprintf("字段 %s 的 type=%s 不该有 options", name, f.Type)
		}
	}
	return ""
}

// FormValues 是用户提交的答案（field name → 值）。
type FormValues map[string]any

// ParseFormValues 解析并校验一次表单提交。
//
// 返回 (渲染给模型看的清单, 错误)。错误必须**原样**暴露给用户（"请填写 X"），
// 且调用方**不得**因此消耗 pending —— 用户补填后还能提。
func ParseFormValues(s *FormSchema, raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fmt.Errorf("表单内容为空")
	}
	var vals FormValues
	if err := json.Unmarshal([]byte(raw), &vals); err != nil {
		return "", fmt.Errorf("表单内容不是合法 JSON")
	}
	if s == nil || len(s.Fields) == 0 {
		return renderValues(&FormSchema{}, vals), nil
	}
	var problems []string
	for _, f := range s.Fields {
		v, ok := vals[f.Name]
		empty := !ok || v == nil || strings.TrimSpace(fmt.Sprint(v)) == ""
		if empty {
			if f.Required {
				problems = append(problems, "「"+f.Label+"」为必填")
			}
			continue
		}
		switch f.Type {
		case "select":
			sv := strings.TrimSpace(fmt.Sprint(v))
			allowed := false
			for _, o := range f.Options {
				if o == sv {
					allowed = true
					break
				}
			}
			if !allowed {
				problems = append(problems, "「"+f.Label+"」不在可选项内")
			}
		case "number":
			var n float64
			if _, err := fmt.Sscan(strings.TrimSpace(fmt.Sprint(v)), &n); err != nil {
				problems = append(problems, "「"+f.Label+"」必须是数字")
			}
		}
	}
	if len(problems) > 0 {
		return "", fmt.Errorf("%s", strings.Join(problems, "；"))
	}
	return renderValues(s, vals), nil
}

// renderValues 把答案渲染成「label: 值」清单（按 schema 顺序，未知键按字典序附在末尾）。
//
// 不直接把原始 JSON 塞给模型：清单更省 token，也不受 key 顺序与转义影响。
func renderValues(s *FormSchema, vals FormValues) string {
	var b strings.Builder
	b.WriteString("用户已提交表单：")
	used := map[string]bool{}
	for _, f := range s.Fields {
		if v, ok := vals[f.Name]; ok && v != nil {
			b.WriteString("\n- " + f.Label + ": " + stringifyValue(v))
		}
		used[f.Name] = true
	}
	keys := make([]string, 0, len(vals))
	for k := range vals {
		if !used[k] && vals[k] != nil {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys) // 同一份提交每次渲染一致，便于 golden 比对
	for _, k := range keys {
		b.WriteString("\n- " + k + ": " + stringifyValue(vals[k]))
	}
	return b.String()
}

func stringifyValue(v any) string {
	switch t := v.(type) {
	case nil:
		return "（空）"
	case bool:
		if t {
			return "是"
		}
		return "否"
	case float64:
		// JSON 数字都是 float64；整数去掉小数点，人是这么读的。
		if t == float64(int64(t)) {
			return fmt.Sprintf("%d", int64(t))
		}
		return fmt.Sprintf("%g", t)
	case string:
		if strings.TrimSpace(t) == "" {
			return "（空）"
		}
		return t
	default:
		raw, _ := json.Marshal(t)
		return string(raw)
	}
}
