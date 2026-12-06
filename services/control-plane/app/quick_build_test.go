package app

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"staffbot/contracts/dsl"
	"staffbot/services/control-plane/domain"
)

// newQuickSvc 造一个能做快速创建的成员（member 角色 + 创建/使用/编辑权限 + 一个团队）。
func newQuickSvc(t *testing.T, team string) (*Service, domain.Principal) {
	t.Helper()
	st := newMemStore()
	st.rolePerms[domain.RoleMember] = []string{
		domain.PermEmployeeUse, domain.PermEmployeeCreate, domain.PermEmployeeEdit,
	}
	svc := New(st, nil, nil, "t1", nil)
	p := domain.Principal{TenantID: "t1", MemberID: "m-quick", Roles: []string{domain.RoleMember}}
	m := st.addMember("m-quick", "quick@s.dev", "Pass1234!", domain.RoleMember)
	m.TeamName = team
	return svc, p
}

// 目录是权威事实源：不可用的能力必须 available=false 且带解释（禁止假开关）。
func TestCapabilityCatalogTruthfulness(t *testing.T) {
	svc, _ := newQuickSvc(t, "研发一组")
	cats := svc.CapabilityCatalog()
	if len(cats) < 5 {
		t.Fatalf("目录应至少 5 项，实际 %d", len(cats))
	}
	byID := map[string]domain.CapabilityChip{}
	for _, c := range cats {
		byID[c.ID] = c
		if c.Title == "" || c.Summary == "" || c.PermissionNote == "" {
			t.Fatalf("胶囊字段不完整: %+v", c)
		}
		if !c.Available && c.UnavailableHint == "" {
			t.Fatalf("不可用项必须说明什么时候开放: %+v", c)
		}
	}
	if byID["sandbox_files"].Available {
		t.Fatal("沙箱能力尚未落地，不能标记为可用")
	}
	for _, id := range []string{"knowledge_rag", "user_memory", "human_approval", "dynamic_plan"} {
		if !byID[id].Available {
			t.Fatalf("%s 已落地，应可用", id)
		}
	}
}

// 零 Key / dry_run：synthesize 必须产出合法 AgentSpec，且明确标 degraded。
func TestQuickSynthesizeDeterministic(t *testing.T) {
	svc, p := newQuickSvc(t, "研发一组")
	out, err := svc.QuickBuild(context.Background(), p, QuickBuildInput{
		Mode: "synthesize", Name: "运维值班助手",
		Keywords:           "帮研发一组查运维手册并记住我的汇报偏好",
		Capabilities:       []string{"knowledge_rag", "user_memory", "human_approval", "dynamic_plan"},
		KnowledgeSourceIDs: []string{"ks-1"},
		PermissionMode:     "accept_edits",
	})
	if err != nil {
		t.Fatalf("synthesize: %v", err)
	}
	if !out.Degraded {
		t.Fatal("dry_run 下必须标 degraded（不许假装 AI 生成）")
	}
	if out.Spec == nil || out.Spec.Identity.DisplayName == "" {
		t.Fatalf("必须产出可用的 AgentSpec: %+v", out.Spec)
	}
	if issues := dsl.ValidateAgentSpec(out.Spec); len(issues) != 0 {
		t.Fatalf("确定性产物必须 100%% 合法: %v", issues)
	}
	// 能力 → 字段的映射是唯一实现，任何一项漏了都算回归。
	if !out.Spec.Knowledge.HybridEnabled || len(out.Spec.Knowledge.SourceIDs) != 1 {
		t.Fatalf("knowledge_rag 未映射: %+v", out.Spec.Knowledge)
	}
	if !out.Spec.Memory.LongTermEnabled || !out.Spec.Memory.AutoCompact {
		t.Fatalf("user_memory 未映射: %+v", out.Spec.Memory)
	}
	// human_approval 只加规则，不覆盖用户选的模式（自由修改红线）
	if out.Spec.Guardrails.DefaultPermissionMode != "accept_edits" || len(out.Spec.Guardrails.ApprovalRules) == 0 {
		t.Fatalf("human_approval 应只追加规则、保留用户模式: %+v", out.Spec.Guardrails)
	}
	tools := strings.Join(out.Spec.Tools.Builtin, ",")
	for _, want := range []string{"todo_write", "sys:ask_user", "knowledge.search", "memory.remember", "memory.forget"} {
		if !strings.Contains(tools, want) {
			t.Fatalf("缺少内置工具 %s: %s", want, tools)
		}
	}
	// 预算必须有界，否则一句话创建的 Agent 能无限烧 token。
	if out.Spec.Guardrails.Budget.MaxSteps == 0 || out.Spec.Guardrails.Budget.MaxTokens == 0 {
		t.Fatalf("预算未设置: %+v", out.Spec.Guardrails.Budget)
	}
	if !strings.Contains(out.Spec.Identity.SoulMD, "运维值班助手") {
		t.Fatalf("SOUL.md 未包含名称/目标: %q", out.Spec.Identity.SoulMD)
	}
}

// 追问降级：最多 2 题，已回答过的不再问。
func TestQuickInterviewDeterministic(t *testing.T) {
	svc, p := newQuickSvc(t, "研发一组")
	out, err := svc.QuickBuild(context.Background(), p, QuickBuildInput{Mode: "interview", Keywords: "帮我盯一下告警"})
	if err != nil {
		t.Fatalf("interview: %v", err)
	}
	// G1：一题一轮改成一次多题（2~3 题），彻底消灭来回点击。
	if !out.Degraded || len(out.Questions) < 2 || len(out.Questions) > 3 {
		t.Fatalf("降级追问应为 2~3 题且标 degraded: %+v", out)
	}
	for _, q := range out.Questions {
		if q.Text == "" || q.Recommended == "" {
			t.Fatalf("问题必须有文本与推荐项: %+v", q)
		}
	}
	// 已回答的题不再问
	answered := out.Questions[0]
	out2, _ := svc.QuickBuild(context.Background(), p, QuickBuildInput{
		Mode: "interview", Keywords: "帮我盯一下告警",
		History: []QuickAnswer{{Question: answered.Text, Answer: "我的团队"}},
	})
	for _, q := range out2.Questions {
		if q.Text == answered.Text {
			t.Fatal("已回答的问题不应重复问")
		}
	}
}

// 有真模型时只让模型写 prose，结构化字段仍由确定性代码决定（防越权/防非法值）。
func TestQuickSynthesizeModelOnlyWritesProse(t *testing.T) {
	svc, p := newQuickSvc(t, "研发一组")
	svc.SetModel(NewModelClient("http://example.invalid", "sk-test", "m"), false)
	// 用一个假的 ModelStreamForRoute 结果注入：直接调 applyProse 验证边界。
	spec := deterministicSpec(p, QuickBuildInput{Mode: "synthesize", Name: "X", Keywords: "y"})
	applyProse(spec, &quickProse{
		SoulMD:             "# 角色\n你是模型写的角色。",
		OpeningStatement:   "模型写的开场白",
		SuggestedQuestions: []string{"q1", "q2", "q3", "q4", "q5", "q6"},
	})
	if !strings.Contains(spec.Identity.SoulMD, "模型写的角色") {
		t.Fatal("prose 未应用")
	}
	if len(spec.Identity.SuggestedQuestions) != 5 {
		t.Fatalf("引导问题必须裁剪到 5 条: %d", len(spec.Identity.SuggestedQuestions))
	}
	// 模型改不到护栏：继续是确定性组装的值。
	if spec.Guardrails.Budget.MaxSteps != 12 {
		t.Fatalf("结构化字段被越权改写: %+v", spec)
	}
}

// POST /agents 带 spec：落库就是规范化 AgentSpec，mode=advanced。
func TestCreateEmployeeFromSpec(t *testing.T) {
	svc, p := newQuickSvc(t, "研发一组")
	raw, _ := json.Marshal(deterministicSpec(p, QuickBuildInput{
		Mode: "synthesize", Name: "制度问答助手", Keywords: "查差旅制度",
		Capabilities: []string{"knowledge_rag", "dynamic_plan"},
	}))
	emp, err := svc.CreateEmployee(context.Background(), p, BasicInput{Spec: raw})
	if err != nil {
		t.Fatalf("create from spec: %v", err)
	}
	if emp.Mode != "advanced" || emp.DisplayName != "制度问答助手" {
		t.Fatalf("employee 形态错误: %+v", emp)
	}
	spec, err := dsl.ParseAgentSpec(emp.DraftDSL)
	if err != nil {
		t.Fatal(err)
	}
	if emp.DraftDSLHash != spec.Hash() {
		t.Fatalf("hash 必须是规范 JSON 的 sha256: %q vs %q", emp.DraftDSLHash, spec.Hash())
	}

	// 再保存一次（唯一入口 PUT /dsl）：规范化落库，hash 变、display_name 跟着 spec 走。
	next := *spec
	next.Identity.DisplayName = "改名后的助手"
	rawNext, _ := json.Marshal(&next)
	saved, hash, issues, err := svc.SaveAgentSpec(context.Background(), p, emp.ID, rawNext)
	if err != nil || len(issues) > 0 {
		t.Fatalf("保存 spec: %v %v", err, issues)
	}
	if hash != saved.Hash() || saved.Identity.DisplayName != "改名后的助手" {
		t.Fatalf("保存结果不一致: hash=%s spec=%+v", hash, saved)
	}
	got, _ := svc.Store.GetEmployee(context.Background(), "t1", emp.ID)
	if got.DisplayName != "改名后的助手" {
		t.Fatalf("列表展示名必须跟随 spec.identity.display_name，实际 %q", got.DisplayName)
	}
}

// spec 创建同样要过权限闸门：bypass 自由可选，越权知识源一律 404。
func TestCreateEmployeeFromSpecGuards(t *testing.T) {
	svc, p := newQuickSvc(t, "研发一组")
	base := deterministicSpec(p, QuickBuildInput{Mode: "synthesize", Name: "越权助手", Keywords: "z"})

	// bypass 不再被治理权拦截：普通成员可以自由选择，创建必须成功且原样落库。
	bypass := *base
	bypass.Guardrails.DefaultPermissionMode = "bypass"
	raw, _ := json.Marshal(&bypass)
	emp, err := svc.CreateEmployee(context.Background(), p, BasicInput{Spec: raw})
	if err != nil {
		t.Fatalf("普通成员应能用 bypass 创建 Agent: %v", err)
	}
	if spec, perr := dsl.ParseAgentSpec(emp.DraftDSL); perr != nil || spec.Guardrails.DefaultPermissionMode != "bypass" {
		t.Fatalf("bypass 应原样落库: %+v err=%v", spec, perr)
	}

	// 他人（跨团队）的知识源：当不存在
	ctx := context.Background()
	st := svc.Store.(*memStore)
	st.knowledge["ks-other"] = &domain.KnowledgeSource{ID: "ks-other", TenantID: "t1", Title: "算法组资料",
		Markdown: "正文", Status: "ok", CreatedBy: "m-other"}
	st.members["m-other"] = &domain.Member{ID: "m-other", TenantID: "t1", TeamName: "算法与评测组", Status: "active"}

	leak := *base
	leak.Knowledge.SourceIDs = []string{"ks-other"}
	raw, _ = json.Marshal(&leak)
	if _, err := svc.CreateEmployee(ctx, p, BasicInput{Spec: raw}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("跨团队知识源必须 404（不泄露存在性），实际 %v", err)
	}
}

// quick-build 会消耗模型 token：没有「创建 Agent」权限的人不能调。
func TestQuickBuildRequiresCreatePermission(t *testing.T) {
	st := newMemStore()
	svc := New(st, nil, nil, "t1", nil)
	st.addMember("m-readonly", "ro@s.dev", "Pass1234!", domain.RoleMember)
	// 无角色 = 没有任何权限键（静态矩阵）。
	p := domain.Principal{TenantID: "t1", MemberID: "m-readonly", Roles: []string{}}
	if _, err := svc.QuickBuild(context.Background(), p, QuickBuildInput{Mode: "synthesize", Name: "x", Keywords: "y"}); err == nil {
		t.Fatal("关掉 employee.create 后不应能调 quick-build")
	}
}
