package app

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"staffbot/contracts/dsl"
	"staffbot/services/control-plane/domain"
)

// 快速创建（AgentSpec）：
//   mode=interview   最多 3 轮追问；优先用模型生成，无 Key / dry_run 自动降级为确定性提问
//   mode=synthesize  产出 100% 合法的 AgentSpec；模型只负责「身份文案」，结构化字段确定性组装
//
// 设计红线：LLM 只写 prose（soul_md / 开场白 / 引导问题），model/memory/knowledge/tools/guardrails
// 永远由确定性代码拼装——否则「一句话创建」会把权限模式或预算拼成非法值。

type QuickAnswer struct {
	Question string `json:"question"`
	Answer   string `json:"answer"`
}

type QuickQuestion struct {
	ID          string   `json:"id"`
	Text        string   `json:"text"`
	Options     []string `json:"options,omitempty"`
	Recommended string   `json:"recommended,omitempty"`
	AllowCustom bool     `json:"allow_custom"`
}

type QuickBuildInput struct {
	Mode               string   `json:"mode"` // interview | synthesize
	Name               string   `json:"name,omitempty"`
	Keywords           string   `json:"keywords,omitempty"`
	TemplateID         string   `json:"template_id,omitempty"`
	Capabilities       []string `json:"capabilities,omitempty"`
	KnowledgeSourceIDs []string `json:"knowledge_source_ids,omitempty"`
	ModelRoute         string   `json:"model_route,omitempty"`
	PermissionMode     string   `json:"permission_mode,omitempty"`
	// History 是旧的「逐题累积」形态（保留兼容：老前端还在用）。
	History []QuickAnswer `json:"history,omitempty"`
	// Answers 是一次提交多题的新形态（优先于 History）。前端同屏答完后一次发完。
	Answers []QuickAnswer `json:"answers,omitempty"`
}

// effectiveHistory 合并新旧两种提交形态：Answers 优先，History 兜底。
func (in QuickBuildInput) effectiveHistory() []QuickAnswer {
	if len(in.Answers) > 0 {
		return in.Answers
	}
	return in.History
}

type QuickBuildOutput struct {
	Spec      *dsl.AgentSpec  `json:"spec,omitempty"`
	Questions []QuickQuestion `json:"questions,omitempty"`
	Summary   string          `json:"summary,omitempty"`
	// Degraded=true 表示这一步没有真模型参与（dry_run/无 Key/模型输出不可用），
	// 结果是确定性模板产物。前端必须显示出来，禁止假装是 AI 生成。
	Degraded bool `json:"degraded"`
}

// CapabilityCatalog 下发权威能力胶囊目录（前后端单一事实源）。
// SandboxReady 由装配根按部署事实设置（配置了 capability-hub 才为 true）。
func (s *Service) CapabilityCatalog() []domain.CapabilityChip {
	return domain.CapabilityCatalog(s.SandboxReady)
}

// QuickBuild 是快速创建的唯一入口。
func (s *Service) QuickBuild(ctx context.Context, p domain.Principal, in QuickBuildInput) (*QuickBuildOutput, error) {
	// 与「创建 Agent」同一道门：这个入口会消耗模型 token，不能给没有创建权的人用。
	if err := s.gate(ctx, p, domain.PermEmployeeCreate, "", "", "", ""); err != nil {
		return nil, err
	}
	switch in.Mode {
	case "interview":
		return s.quickInterview(ctx, p, in)
	case "synthesize":
		return s.quickSynthesize(ctx, p, in)
	default:
		return nil, Err(422, "SB-EMP-1015", "mode 只能是 interview | synthesize")
	}
}

func (s *Service) quickInterview(ctx context.Context, p domain.Principal, in QuickBuildInput) (*QuickBuildOutput, error) {
	if s.canUseModel(ctx, p, in.ModelRoute) {
		// 一次给 2~3 题：一题一轮的来回点击是这个入口最大的体验债。
		if qs, err := s.modelInterview(ctx, p, in); err == nil && len(qs) > 0 {
			return &QuickBuildOutput{Questions: clampQuestions(qs, 3), Summary: "已按你的描述生成追问"}, nil
		}
		s.Log.Warn("quick-build interview fell back to deterministic questions", "member", p.MemberID)
	}
	return &QuickBuildOutput{Questions: deterministicQuestions(in), Degraded: true,
		Summary: "当前没有可用的真实模型，已改为固定引导问题（照样能生成合法配置）"}, nil
}

func (s *Service) quickSynthesize(ctx context.Context, p domain.Principal, in QuickBuildInput) (*QuickBuildOutput, error) {
	spec := deterministicSpec(p, in)
	degraded := true
	// 不拿「cp 直连模型可用」当前提：dogfooding 走的是 runtime（模型在 runtime 侧），
	// 那条路径下 cp 的 ModelClient 为空是正常的。
	if !s.DryRun {
		prose, err := s.synthesizeProse(ctx, p, in, spec)
		if err == nil && prose != nil {
			applyProse(spec, prose)
			degraded = false
		} else if err != nil {
			s.Log.Warn("quick-build synthesize fell back to deterministic spec", "member", p.MemberID, "err", err)
		}
	}
	// 无论谁来写，最后都必须过同一套确定性校验；不过就退回模板（绝不返回非法 spec）。
	if issues := dsl.ValidateAgentSpec(spec); len(issues) > 0 {
		spec = deterministicSpec(p, in)
		degraded = true
		s.Log.Warn("quick-build spec failed validation, using template", "issues", len(issues))
	}
	return &QuickBuildOutput{Spec: spec, Degraded: degraded, Summary: specSummary(spec)}, nil
}

// ---------- 确定性部分（零 Key 也必须 100% 可跑） ----------

var allCapabilities = []string{"knowledge_rag", "user_memory", "human_approval", "dynamic_plan", "sandbox_files"}

func hasCap(in QuickBuildInput, id string) bool {
	for _, c := range in.Capabilities {
		if c == id {
			return true
		}
	}
	return false
}

// deterministicSpec 把「关键词 + 能力 + 知识源 + 追问答案」翻译成合法 AgentSpec。
func deterministicSpec(p domain.Principal, in QuickBuildInput) *dsl.AgentSpec {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		name = firstSentence(in.Keywords)
	}
	if name == "" {
		name = "新 Agent"
	}
	if r := []rune(name); len(r) > 24 {
		name = string(r[:24])
	}
	goal := strings.TrimSpace(in.Keywords)
	if goal == "" {
		goal = "帮助同事完成日常问答与资料查询"
	}
	route := strings.TrimSpace(in.ModelRoute)
	if route == "" {
		route = "route:default-chat"
	}
	mode := strings.TrimSpace(in.PermissionMode)
	if !dsl.ValidPermissionMode(mode) || mode == "" {
		mode = "default"
	}
	// 能力 → 字段（这是唯一映射表；前端不重复实现）
	builtin := []string{"todo_write", "sys:ask_user"}
	knowledge := dsl.AgentKnowledgeConfig{TopK: 5}
	tools := dsl.AgentToolsConfig{DeferredThreshold: 20}
	memory := dsl.AgentMemoryConfig{Enabled: true, WindowTurns: 6, AutoCompact: true, CompactThresholdTokens: dsl.DefaultCompactThresholdTokens}
	guardrails := dsl.AgentGuardrails{
		DefaultPermissionMode: mode,
		Budget:                dsl.AgentBudget{MaxSteps: 12, MaxTokens: 64000, MaxElapsedMS: 180000},
	}
	if hasCap(in, "knowledge_rag") {
		knowledge.SourceIDs = in.KnowledgeSourceIDs
		knowledge.HybridEnabled = true
		builtin = append(builtin, "knowledge.search")
	}
	if hasCap(in, "user_memory") {
		memory.LongTermEnabled = true
		builtin = append(builtin, "memory.remember", "memory.forget")
	}
	if hasCap(in, "human_approval") {
		// 只加规则，不改用户选的模式：PreToolUse 会先看 approval_rules 再看模式，
		// 所以 accept_edits/bypass 下这条规则照样生效（这就是「高危操作审批」的真实语义）。
		guardrails.ApprovalRules = []dsl.ApprovalRule{{ToolPattern: "*", Action: "require_approval"}}
	}
	tools.Builtin = builtin

	soul := strings.Join([]string{
		"# 角色",
		"你是「" + name + "」。" + goal,
		"",
		"# 工作准则",
		"- 结论先行，再给依据；没有依据时直接说「资料中没有」，不要编造。",
		"- 多步任务先制定分步计划，并在执行过程中逐步更新进度。",
		"- 信息不足时主动向用户追问澄清，不要凭空猜测。",
	}, "\n")
	if hasCap(in, "knowledge_rag") {
		soul += "\n- 先检索知识库再回答，并标注来源文档标题。"
	}
	if hasCap(in, "user_memory") {
		soul += "\n- 用户提到稳定偏好时自动记住（仅限私聊）。"
	}
	for _, h := range in.effectiveHistory() {
		if strings.TrimSpace(h.Answer) != "" {
			soul += "\n- 用户补充（" + h.Question + "）：" + h.Answer
		}
	}

	return &dsl.AgentSpec{
		Identity: dsl.AgentIdentity{
			Name:               slugify(name),
			DisplayName:        name,
			Avatar:             "preset:indigo",
			SoulMD:             soul,
			OpeningStatement:   "你好，我是「" + name + "」。有什么需要我帮忙的？",
			SuggestedQuestions: []string{"你能做什么？", "帮我查一下相关制度"},
		},
		Model:      dsl.AgentModelConfig{Route: route, Temperature: 0.2, TopP: 0.9, MaxOutputTokens: 2048},
		Memory:     memory,
		Knowledge:  knowledge,
		Tools:      tools,
		Guardrails: guardrails,
	}
}

// deterministicQuestions 按「还不知道什么」出题：一次给 2~3 个，已答过的不再问。
//
// 三个问题覆盖「给谁用 / 怎么答 / 能不能自己动手」——这三件事决定了 Spec 里
// 可见性、回答风格与权限模式，是信息量最大的三项。
func deterministicQuestions(in QuickBuildInput) []QuickQuestion {
	answered := map[string]bool{}
	for _, h := range in.effectiveHistory() {
		answered[h.Question] = true
	}
	pool := []QuickQuestion{
		{ID: "audience", Text: "这个 Agent 主要给谁用？", Options: []string{"只有我自己", "我的团队", "全企业"}, Recommended: "我的团队", AllowCustom: true},
		{ID: "style", Text: "希望它怎么回答？", Options: []string{"简洁结论先行", "分点 + 出处", "教学式讲透"}, Recommended: "简洁结论先行", AllowCustom: true},
		{ID: "knowledge", Text: "需要依据内部资料回答吗？", Options: []string{"需要，我去挂知识库", "不需要，靠通用知识"}, Recommended: "需要，我去挂知识库", AllowCustom: false},
		{ID: "risk", Text: "涉及写操作时怎么处理？", Options: []string{"每次都要我确认", "自动执行，事后可查"}, Recommended: "每次都要我确认", AllowCustom: false},
	}
	out := make([]QuickQuestion, 0, 3)
	for _, q := range pool {
		if answered[q.Text] {
			continue
		}
		out = append(out, q)
		if len(out) == 3 {
			break
		}
	}
	return out
}

func clampQuestions(qs []QuickQuestion, max int) []QuickQuestion {
	out := make([]QuickQuestion, 0, max)
	for _, q := range qs {
		if q.ID == "" {
			q.ID = fmt.Sprintf("q%d", len(out)+1)
		}
		if q.Text == "" {
			continue
		}
		out = append(out, q)
		if len(out) == max {
			break
		}
	}
	return out
}

// ---------- 模型部分（可选，失败即降级） ----------

// canUseModel：dry_run / 未注入 client / 路由对本人不可用 → 直接走确定性路径，
// 不浪费一次注定失败的调用（也让零 Key 环境的行为完全可预测）。
func (s *Service) canUseModel(ctx context.Context, p domain.Principal, route string) bool {
	if s.DryRun || s.Model == nil || !s.Model.Enabled() {
		return false
	}
	ref := strings.TrimSpace(route)
	if ref == "" {
		return true // 空 = 用租户默认路由；真正的可用性在调用时由 ModelStreamForRoute 判定
	}
	return s.checkModelRefUsable(ctx, p, ref) == nil
}

func (s *Service) modelInterview(ctx context.Context, p domain.Principal, in QuickBuildInput) ([]QuickQuestion, error) {
	sys := "你是 Agent 需求澄清助手。根据用户的一句话目标与已勾选能力，提出 1~2 个最能消除歧义的问题。" +
		"只输出 JSON：{\"questions\":[{\"id\":\"短英文标识\",\"text\":\"问题\",\"options\":[\"选项\"],\"recommended\":\"推荐选项\"}]}"
	prompt := quickBrief(in)
	out, err := s.quickLLM(ctx, p, in.ModelRoute, sys, prompt)
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Questions []QuickQuestion `json:"questions"`
	}
	if err := json.Unmarshal([]byte(extractJSON(out)), &parsed); err != nil {
		return nil, err
	}
	for i := range parsed.Questions {
		parsed.Questions[i].AllowCustom = true
	}
	return parsed.Questions, nil
}

// prose 是「只许模型写文案」的收敛结构。
type quickProse struct {
	SoulMD             string   `json:"soul_md"`
	OpeningStatement   string   `json:"opening_statement"`
	SuggestedQuestions []string `json:"suggested_questions"`
}

// synthesizeProse 是「谁来做文风润色」的唯一入口：cp 直连模型；没有可用模型时确定性降级。
func (s *Service) synthesizeProse(ctx context.Context, p domain.Principal, in QuickBuildInput,
	base *dsl.AgentSpec) (*quickProse, error) {
	if !s.canUseModel(ctx, p, in.ModelRoute) {
		return nil, fmt.Errorf("没有可用的模型路径")
	}
	return s.modelProse(ctx, p, in, base)
}

func (s *Service) modelProse(ctx context.Context, p domain.Principal, in QuickBuildInput, base *dsl.AgentSpec) (*quickProse, error) {
	sys := "你是 Agent 系统提示词编写器。用中文写 SOUL.md（角色与工作准则，Markdown，≤300 字）。" +
		"不要编造具体业务数据。只输出 JSON：{\"soul_md\":\"...\",\"opening_statement\":\"...\",\"suggested_questions\":[\"...\",\"...\"]}"
	prompt := quickBrief(in) + "\n能力已开启：" + strings.Join(in.Capabilities, ", ") +
		"\n知识库源数量：" + fmt.Sprint(len(in.KnowledgeSourceIDs)) +
		"\n确定性草稿（可改写得更贴合，但不要改事实）：\n" + base.Identity.SoulMD
	out, err := s.quickLLM(ctx, p, in.ModelRoute, sys, prompt)
	if err != nil {
		return nil, err
	}
	var prose quickProse
	if err := json.Unmarshal([]byte(extractJSON(out)), &prose); err != nil {
		return nil, err
	}
	if strings.TrimSpace(prose.SoulMD) == "" {
		return nil, fmt.Errorf("模型未返回 soul_md")
	}
	return &prose, nil
}

func applyProse(spec *dsl.AgentSpec, prose *quickProse) {
	spec.Identity.SoulMD = strings.TrimSpace(prose.SoulMD)
	if t := strings.TrimSpace(prose.OpeningStatement); t != "" {
		spec.Identity.OpeningStatement = t
	}
	qs := make([]string, 0, 5)
	for _, q := range prose.SuggestedQuestions {
		if q = strings.TrimSpace(q); q != "" {
			qs = append(qs, q)
		}
		if len(qs) == 5 {
			break
		}
	}
	if len(qs) > 0 {
		spec.Identity.SuggestedQuestions = qs
	}
}

// quickLLM 是一次短调用：12s 上限、低温、只收文本（工具与 tool_calls 一律不传）。
func (s *Service) quickLLM(ctx context.Context, p domain.Principal, route, system, prompt string) (string, error) {
	ref := strings.TrimSpace(route)
	if ref == "" {
		ref = "route:default-chat"
	}
	cctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	var b strings.Builder
	_, err := s.ModelStreamForRoute(cctx, ModelCall{
		TenantID: p.TenantID, AgentOwnerID: p.MemberID, Route: ref,
		Messages: []ChatMessage{{Role: "system", Content: system}, {Role: "user", Content: prompt}},
		Params:   map[string]float64{"temperature": 0.2, "max_tokens": 700},
		Fallback: s.Model,
		OnDelta:  func(d string) error { b.WriteString(d); return nil },
	})
	if err != nil {
		return "", err
	}
	return b.String(), nil
}

func quickBrief(in QuickBuildInput) string {
	var b strings.Builder
	b.WriteString("目标：" + strings.TrimSpace(in.Keywords) + "\n")
	if n := strings.TrimSpace(in.Name); n != "" {
		b.WriteString("名称：" + n + "\n")
	}
	b.WriteString("已勾选能力：" + strings.Join(in.Capabilities, "、") + "\n")
	for _, h := range in.effectiveHistory() {
		b.WriteString("已答：" + h.Question + " → " + h.Answer + "\n")
	}
	return b.String()
}

func specSummary(spec *dsl.AgentSpec) string {
	var b strings.Builder
	b.WriteString(spec.Identity.DisplayName)
	if len(spec.Tools.Builtin) > 0 {
		b.WriteString(" · 工具 " + fmt.Sprint(len(spec.Tools.Builtin)) + " 个")
	}
	if len(spec.Knowledge.SourceIDs) > 0 {
		b.WriteString(" · 知识源 " + fmt.Sprint(len(spec.Knowledge.SourceIDs)) + " 篇")
	}
	if spec.Memory.LongTermEnabled {
		b.WriteString(" · 长期记忆")
	}
	b.WriteString(" · 权限 " + spec.Guardrails.DefaultPermissionMode)
	return b.String()
}

// extractJSON 容忍 ```json 围栏与前后废话（模型输出不稳定，解析要稳）。
func extractJSON(s string) string {
	start := strings.Index(s, "{")
	end := strings.LastIndex(s, "}")
	if start < 0 || end <= start {
		return "{}"
	}
	return s[start : end+1]
}

// firstSentence 把「帮研发一组查运维手册」这类一句话收敛成可做名称的短句。
func firstSentence(s string) string {
	s = strings.TrimSpace(s)
	for _, sep := range []string{"，", "。", ",", ".", "\n", "；"} {
		if i := strings.Index(s, sep); i > 0 {
			s = s[:i]
		}
	}
	if r := []rune(s); len(r) > 12 {
		s = string(r[:12])
	}
	return strings.TrimSpace(s)
}
