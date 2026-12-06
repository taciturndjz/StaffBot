package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"staffbot/kit/secret"
	"staffbot/services/control-plane/domain"
)

func TestModelRoutesEncryptionMaskingAndDynamicRouting(t *testing.T) {
	// 本用例打 127.0.0.1 的桩：显式打开本地回环开关（生产默认关闭）。
	t.Setenv("SB_OUTBOUND_ALLOW_LOOPBACK", "1")
	st := newMemStore()
	ea := st.addMember("ea1", "ea@s.dev", "Pass1234!", domain.RoleEnterpriseAdmin)
	mem := st.addMember("m1", "m1@s.dev", "Pass1234!", domain.RoleMember)
	svc := New(st, nil, nil, "t1", nil)
	box, err := secret.New("unit-test-secret-key-0123456789")
	if err != nil {
		t.Fatal(err)
	}
	svc.Secret = box

	eaP := principalOf(ea)
	memP := principalOf(mem)
	ctx := context.Background()

	// 普通成员不可以建「组织级」路由：必须填 key/BaseURL，且建出来是个人路由（只有自己可见）。
	if _, err := svc.SaveModelRoute(ctx, memP, "", ModelRouteInput{
		Name: "fast", Provider: "openai", ModelName: "gpt-4o-mini", DryRun: true,
	}); err == nil {
		t.Fatal("普通成员不能建 dry-run 假模型（等于白嫖 stub）")
	}

	// 启动本地 mock OpenAI SSE 服务验证动态路由与参数透传。
	var gotAuth string
	var gotBody map[string]any
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"OK\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[],\"usage\":{\"total_tokens\":9}}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer ts.Close()

	created, err := svc.SaveModelRoute(ctx, eaP, "", ModelRouteInput{
		Name: "deepseek-chat", DisplayName: "DeepSeek 对话", Provider: "deepseek",
		ModelName: "deepseek-chat", BaseURL: ts.URL, APIKey: "sk-super-secret-xyz", DryRun: false, Status: "active",
	})
	if err != nil {
		t.Fatalf("create model route: %v", err)
	}
	if !created.HasAPIKey || created.APIKeyMasked != "***" {
		t.Fatalf("API Key 必须只返掩码: %+v", created)
	}
	// 全员可读目录，且绝不含明文密钥。
	list, err := svc.ListModelRoutes(ctx, memP)
	if err != nil || len(list) != 1 || list[0].RouteRef != "route:deepseek-chat" {
		t.Fatalf("ListModelRoutes: %+v err=%v", list, err)
	}
	rawJSON, _ := json.Marshal(list)
	if strings.Contains(string(rawJSON), "sk-super-secret") {
		t.Fatal("模型路由列表泄露了明文 API Key")
	}

	// 动态路由 + temperature/top_p/max_tokens 真实透传到 OpenAI SDK。
	var out strings.Builder
	res, err := svc.ModelStreamForRoute(ctx, ModelCall{
		TenantID: "t1", Route: "route:deepseek-chat",
		Messages: []ChatMessage{{Role: "user", Content: "hi"}},
		Params:   map[string]float64{"temperature": 0.3, "top_p": 0.85, "max_tokens": 512},
		DryRun:   true,
		OnDelta:  func(delta string) error { out.WriteString(delta); return nil },
	})
	if err != nil {
		t.Fatalf("ModelStreamForRoute: %v", err)
	}
	if out.String() != "OK" || res.Tokens != 9 || res.Truncated {
		t.Fatalf("stream result mismatch: text=%q res=%+v", out.String(), res)
	}
	if gotAuth != "Bearer sk-super-secret-xyz" {
		t.Fatalf("Authorization mismatch: %q", gotAuth)
	}
	if gotBody["temperature"] != 0.3 || gotBody["top_p"] != 0.85 || gotBody["max_completion_tokens"] != float64(512) {
		t.Fatalf("推理参数未透传: %+v", gotBody)
	}

	// 连通性测试成功。
	testRes, err := svc.TestModelRoute(ctx, eaP, created.ID)
	if err != nil || !testRes.OK || testRes.Reply != "OK" {
		t.Fatalf("AdminTestModelRoute: %+v err=%v", testRes, err)
	}
}

// dry_run 占位参数必须能通过 runtime 的入参预校验：非法 JSON 会被判成 invalid_args，
// 于是「离线回归看起来跑了沙箱工具」实际一个都没执行（假通过）。
func TestDryRunArgumentsAreValidJSON(t *testing.T) {
	for _, tool := range []string{
		"knowledge.search", "memory.remember", "memory.forget",
		"fs.write", "fs.read", "fs.edit", "fs.grep", "fs.glob", "shell.exec",
		"tool_search", "skill.read",
	} {
		raw := dryRunArguments(tool)
		var m map[string]any
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			t.Fatalf("%s 的占位参数不是合法 JSON 对象: %v (%q)", tool, err, raw)
		}
		if len(m) == 0 {
			t.Fatalf("%s 的占位参数不应为空", tool)
		}
	}
}
