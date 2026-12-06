package otelkit

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestTraceParentRoundTripAndChildSpan(t *testing.T) {
	traceID, spanID := NewTraceID(), NewSpanID()
	if len(traceID) != 32 || len(spanID) != 16 {
		t.Fatalf("长度不对: %d/%d", len(traceID), len(spanID))
	}
	tp := FormatTraceParent(traceID, spanID)
	parsed, err := ParseTraceParent(tp)
	if err != nil {
		t.Fatalf("应能解析自身生成的 traceparent: %v", err)
	}
	if parsed.TraceID != traceID || parsed.SpanID != spanID {
		t.Fatalf("往返不一致: %+v", parsed)
	}

	// 子 span：trace_id 不变、span_id 变（这是「同一条链路」的定义）。
	ctx := WithSpan(context.Background(), SpanContext{TraceID: parsed.TraceID, SpanID: parsed.SpanID})
	childCtx, child := NewChildSpan(ctx)
	if child.TraceID != traceID {
		t.Fatalf("子 span 必须沿用 trace_id: %s != %s", child.TraceID, traceID)
	}
	if child.SpanID == spanID {
		t.Fatal("子 span 必须有新的 span_id")
	}
	if got := TraceID(childCtx); got != traceID {
		t.Fatalf("ctx 里取不到 trace_id: %q", got)
	}
}

// 非法 traceparent 绝不能被当成有效父上下文（否则会「继承」一个伪造的 trace）。
func TestParseTraceParentRejectsInvalid(t *testing.T) {
	bad := []string{
		"", "00", "00-abc-def-01",
		"00-" + strings.Repeat("0", 32) + "-" + NewSpanID() + "-01",  // 全零 trace-id（W3C 禁止）
		"00-" + NewTraceID() + "-" + strings.Repeat("0", 16) + "-01", // 全零 span-id
		"00-" + strings.Repeat("z", 32) + "-" + NewSpanID() + "-01",  // 非 hex
		"00-" + NewTraceID() + "-" + NewSpanID(),                     // 少一段
	}
	for _, s := range bad {
		if _, err := ParseTraceParent(s); err == nil {
			t.Fatalf("%q 必须被拒绝", s)
		}
	}
	// 大小写容忍：规范允许大写 hex。
	upper := strings.ToUpper(FormatTraceParent(NewTraceID(), NewSpanID()))
	if _, err := ParseTraceParent("  " + upper + "  "); err != nil {
		t.Fatalf("大写与空白应被容忍: %v", err)
	}
}

// 脱敏是安全红线：key 命中与值特征两条路径都必须生效，且要能穿透嵌套结构。
func TestRedactRemovesSecretsAndJWT(t *testing.T) {
	jwt := "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJtMSJ9.c2lnbmF0dXJl"
	in := map[string]any{
		"answer": "正常内容",
		"note":   "调用时用了 Authorization: Bearer abc123def456ghi789",
		"deep": map[string]any{
			"obo_jwt":  jwt,
			"api_key":  "whatever-value",
			"apiKey":   "another",
			"token":    "t-123456",
			"password": "p@ss",
			"nested":   []any{map[string]any{"cookie": "sid=abc"}},
			"harmless": "keep-me",
		},
		"leak_in_text": "token=" + jwt,
		"sk":           "sk-abcdefghijklmnopqrstu",
		"count":        3,
	}

	out := RedactMap(in)
	raw, _ := json.Marshal(out)
	text := string(raw)
	for _, leak := range []string{jwt, "abc123def456ghi789", "sk-abcdefghijklmnopqrstu", "p@ss", "t-123456", "sid=abc"} {
		if strings.Contains(text, leak) {
			t.Fatalf("脱敏漏了 %q: %s", leak, text)
		}
	}
	if !strings.Contains(text, "正常内容") || !strings.Contains(text, "keep-me") {
		t.Fatalf("不该把正常内容也抹掉: %s", text)
	}
	if !strings.Contains(text, Redacted) {
		t.Fatalf("应出现占位符: %s", text)
	}

	// RedactJSON 对非法 JSON 退化为文本替换（不能整段丢掉）。
	if got := string(RedactJSON([]byte("Authorization: Bearer zzzzzzzzzzzz"))); strings.Contains(got, "zzzzzzzzzzzz") {
		t.Fatalf("非 JSON 载荷也要脱敏: %s", got)
	}
	// ContainsSecret 是回归断言的探针。
	if !ContainsSecret("Bearer sk-aaaaaaaaaaaa") {
		t.Fatal("ContainsSecret 必须能识别凭据特征")
	}
	if ContainsSecret("普通的一句话") {
		t.Fatal("普通文本不该被误判")
	}
}

// 解析 metadata 的入站头：有效则沿用 trace_id，无效则新建（而不是继承伪造值）。
func TestResolveTracePrefersValidIncoming(t *testing.T) {
	tid := NewTraceID()
	sc := ResolveTrace(FormatTraceParent(tid, NewSpanID()))
	if sc.TraceID != tid {
		t.Fatalf("应沿用入站 trace_id: %s", sc.TraceID)
	}
	fresh := ResolveTrace("garbage")
	if fresh.TraceID == "" || fresh.TraceID == "garbage" {
		t.Fatalf("非法入站头必须新建 trace: %+v", fresh)
	}
	if fresh.SpanID == "" {
		t.Fatal("新建时必须带上 span_id")
	}
}
