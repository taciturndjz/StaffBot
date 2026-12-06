package otelkit

import (
	"encoding/json"
	"regexp"
	"strings"
)

// Redacted 是脱敏后的占位符（固定字符串，便于测试与人工识别）。
const Redacted = "[REDACTED]"

// 敏感 key：命中即整值替换（不区分大小写，子串匹配）。
//
// 子串匹配是有意的：`obo_jwt`、`X-Api-Key`、`refresh_token`、`client_secret` 都要拦住。
// 代价是 `token_count` 这类无害字段也会被替换 —— 我们接受「少显示」，因为漏显示的后果
// 远小于漏凭据（AGENTS §5.13）。
var sensitiveKeyParts = []string{
	"secret", "token", "password", "passwd", "authorization", "api_key", "apikey",
	"obo", "credential", "cookie", "private_key", "session_key",
}

// 敏感值特征：任何字符串命中即替换（防「凭据被拼进正文」）。
var sensitiveValuePatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)bearer\s+[A-Za-z0-9._\-+/=]{8,}`), // Authorization: Bearer xxx
	regexp.MustCompile(`\bsk-[A-Za-z0-9_\-]{12,}\b`),          // OpenAI 风格 API key
	// JWT：header.payload 两段都以 eyJ 开头（base64url 的 {"）——比「长得像就杀」精确得多。
	regexp.MustCompile(`\beyJ[A-Za-z0-9_\-]{5,}\.eyJ[A-Za-z0-9_\-]{5,}\.[A-Za-z0-9_\-]*`),
	regexp.MustCompile(`(?i)\b(password|passwd|secret|api_key)\s*=\s*\S+`),
}

// IsSensitiveKey 判断一个字段名是否敏感（导出供事件/审计构造处复用）。
func IsSensitiveKey(k string) bool {
	low := strings.ToLower(k)
	for _, p := range sensitiveKeyParts {
		if strings.Contains(low, p) {
			return true
		}
	}
	return false
}

// RedactString 把字符串里出现的凭据特征替换成占位符。
func RedactString(s string) string {
	out := s
	for _, re := range sensitiveValuePatterns {
		out = re.ReplaceAllString(out, Redacted)
	}
	return out
}

// RedactAny 递归脱敏任意结构：map 的 key 命中敏感词 → 整值替换；字符串 → 特征替换。
//
// 只用于**出口**（响应/事件/checkpoint 序列化前）。入口脱敏会破坏功能：OBO 令牌必须
// 原样传给 MCP 客户端，密钥必须原样用于签名。
func RedactAny(v any) any {
	switch t := v.(type) {
	case nil:
		return nil
	case string:
		return RedactString(t)
	case []byte:
		// 字节优先当 JSON 试一次（事件 data 就是 JSON）；不是 JSON 就当文本脱敏。
		return RedactJSON(t)
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			if IsSensitiveKey(k) {
				out[k] = Redacted
				continue
			}
			out[k] = RedactAny(val)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			out[i] = RedactAny(val)
		}
		return out
	case []map[string]any:
		out := make([]any, 0, len(t))
		for _, m := range t {
			out = append(out, RedactAny(m))
		}
		return out
	case json.RawMessage:
		return RedactJSON(t)
	default:
		// 数字/布尔等标量原样返回（它们不可能是凭据）。
		return v
	}
}

// RedactJSON 脱敏一段 JSON 文本；不是合法 JSON 时退化为「按文本做特征替换」。
//
// 退化分支很重要：事件 data 里偶尔有非 JSON 的历史载荷，直接丢弃会丢审计信息。
func RedactJSON(raw []byte) []byte {
	if len(raw) == 0 {
		return raw
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return []byte(RedactString(string(raw)))
	}
	out, err := json.Marshal(RedactAny(v))
	if err != nil {
		return []byte(RedactString(string(raw)))
	}
	return out
}

// RedactMap 是 RedactAny 对 map 的便捷包装（调用方多半只关心 map）。
func RedactMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	v, ok := RedactAny(m).(map[string]any)
	if !ok {
		return m
	}
	return v
}

// ContainsSecret 判断一段文本是否仍含凭据特征（回归测试与 checkpoint 断言用）。
func ContainsSecret(s string) bool {
	return RedactString(s) != s
}
