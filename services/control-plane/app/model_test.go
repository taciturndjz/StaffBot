package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// 验证 ModelClient 基于 openai-go 真实消费 SSE 流并逐片回调 + 捕获 usage。
func TestModelClientStream(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		chunks := []string{
			`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"gpt-4o","choices":[{"index":0,"delta":{"role":"assistant","content":"你好"}}]}`,
			`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"gpt-4o","choices":[{"index":0,"delta":{"content":"，StaffBot"}}]}`,
			`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"gpt-4o","choices":[],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`,
		}
		for _, ch := range chunks {
			fmt.Fprintf(w, "data: %s\n\n", ch)
			if flusher != nil {
				flusher.Flush()
			}
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	cli := NewModelClient(srv.URL, "test-key", "gpt-4o")
	var got []string
	tokens, err := cli.Stream(context.Background(), []ChatMessage{{Role: "user", Content: "hi"}}, func(delta string) error {
		got = append(got, delta)
		return nil
	})
	if err != nil {
		t.Fatalf("Stream error: %v", err)
	}
	if len(got) != 2 || strings.Join(got, "") != "你好，StaffBot" {
		t.Fatalf("unexpected chunks: %#v", got)
	}
	if tokens != 15 {
		t.Fatalf("want tokens=15, got %d", tokens)
	}
}

// 内置工具名带 `.`/`:`，出站必须转成 OpenAI 允许的字符集，回程再还原成规范名。
// 回归：WorkBuddy 网关对 `fs.read` / `sys:ask_user` 直接 400（code 11133），
// 而 dry_run 掩蔽了这个问题 —— 任何真实 OpenAI 兼容 provider 都会踩。
func TestModelClientToolNameOnTheWire(t *testing.T) {
	if got := wireToolName("fs.read"); got != "fs_read" {
		t.Fatalf("fs.read -> %q", got)
	}
	if got := wireToolName("mcp:gh.search"); got != "mcp_gh_search" {
		t.Fatalf("mcp:gh.search -> %q", got)
	}
	if got := wireToolName("todo_write"); got != "todo_write" {
		t.Fatalf("合法名不该变: %q", got)
	}

	var sent []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Tools []struct {
				Function struct{ Name string } `json:"function"`
			} `json:"tools"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		for _, tl := range body.Tools {
			sent = append(sent, tl.Function.Name)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		// name 分片到达：fs_read 拆成 "fs_" + "read"
		for _, ch := range []string{
			`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"fs_","arguments":"{\"path\":"}}]}}]}`,
			`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"name":"read","arguments":"\"a.txt\"}"}}]}}]}`,
		} {
			fmt.Fprintf(w, "data: %s\n\n", ch)
			if flusher != nil {
				flusher.Flush()
			}
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	cli := NewModelClient(srv.URL, "k", "m")
	var calls []ToolCall
	_, err := cli.StreamWithTools(context.Background(),
		[]ChatMessage{{Role: "user", Content: "hi"}}, nil,
		[]ToolSchema{{Name: "fs.read"}, {Name: "sys:ask_user"}},
		func(tc ToolCall) error { calls = append(calls, tc); return nil }, nil)
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	if strings.Join(sent, ",") != "fs_read,sys_ask_user" {
		t.Fatalf("出站工具名未转换: %#v", sent)
	}
	if len(calls) != 1 || calls[0].Name != "fs.read" || calls[0].Arguments != `{"path":"a.txt"}` {
		t.Fatalf("回程未还原规范名: %#v", calls)
	}
}

// 思维链：DeepSeek/Qwen/GLM 把 CoT 放在非标准字段 reasoning_content，只能从 ExtraFields 取。
// 它必须走独立回调（onReasoning），绝不能混进回答正文 —— 否则会被当答案投递到 IM。
func TestModelClientReasoningContent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		for _, ch := range []string{
			`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"reasoning_content":"先看"}}]}`,
			`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"reasoning_content":"日志"}}]}`,
			`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"content":"答案是 2"}}]}`,
		} {
			fmt.Fprintf(w, "data: %s\n\n", ch)
			if flusher != nil {
				flusher.Flush()
			}
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	cli := NewModelClient(srv.URL, "k", "m")
	var think, answer strings.Builder
	res, err := cli.StreamWithHooks(context.Background(),
		[]ChatMessage{{Role: "user", Content: "hi"}}, nil, nil, nil,
		func(d string) error { answer.WriteString(d); return nil },
		func(d string) error { think.WriteString(d); return nil })
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	if think.String() != "先看日志" {
		t.Fatalf("思维链未被捕获: %q", think.String())
	}
	if answer.String() != "答案是 2" || res.Tokens == 0 && answer.Len() == 0 {
		t.Fatalf("回答被污染: %q", answer.String())
	}
}
