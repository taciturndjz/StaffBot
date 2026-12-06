package app

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"staffbot/kit/idgen"
	"staffbot/kit/secret"
	"staffbot/services/control-plane/domain"
)

var routeNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{1,48}$`)

// ModelRouteView 是对外返回的模型路由视图（API Key 仅返回掩码，AGENTS §5.13）。
type ModelRouteView struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	RouteRef      string `json:"route_ref"`
	DisplayName   string `json:"display_name"`
	Description   string `json:"description"`
	Provider      string `json:"provider"`
	ModelName     string `json:"model_name"`
	BaseURL       string `json:"base_url"`
	APIKeyMasked  string `json:"api_key_masked"`
	HasAPIKey     bool   `json:"has_api_key"`
	FallbackModel string `json:"fallback_model"`
	IsDefault     bool   `json:"is_default"`
	DryRun        bool   `json:"dry_run"`
	Status        string `json:"status"`
	UpdatedAt     string `json:"updated_at"`
	// 归属与可用性：前端据此显示「我的 / 组织」胶囊，并在选择器里只让可用项可选。
	OwnerID    string `json:"owner_id,omitempty"`
	OwnerName  string `json:"owner_name,omitempty"`
	OwnerScope string `json:"owner_scope"` // org | mine | other
	Usable     bool   `json:"usable"`
	IsOrg      bool   `json:"is_org"`
}

type ModelRouteInput struct {
	Name          string `json:"name"`
	DisplayName   string `json:"display_name"`
	Description   string `json:"description"`
	Provider      string `json:"provider"`
	ModelName     string `json:"model_name"`
	BaseURL       string `json:"base_url"`
	APIKey        string `json:"api_key"`
	FallbackModel string `json:"fallback_model"`
	IsDefault     bool   `json:"is_default"`
	DryRun        bool   `json:"dry_run"`
	Status        string `json:"status"`
}

type ModelRouteTestResult struct {
	OK        bool   `json:"ok"`
	LatencyMS int64  `json:"latency_ms"`
	Model     string `json:"model"`
	Reply     string `json:"reply"`
	DryRun    bool   `json:"dry_run"`
	Message   string `json:"message"`
}

func (s *Service) secretBox() (*secret.Box, error) {
	if s.Secret != nil {
		return s.Secret, nil
	}
	return secret.New("staffbot-default-model-key-material")
}

func (s *Service) viewFor(r domain.ModelRoute, viewerID string) ModelRouteView {
	disp := strings.TrimSpace(r.DisplayName)
	if disp == "" {
		disp = r.Name
	}
	masked := ""
	if r.HasAPIKey {
		masked = secret.Mask()
	}
	status := r.Status
	if status == "" {
		status = "active"
	}
	scope := "org"
	switch {
	case r.OwnerID == "":
		scope = "org"
	case r.OwnerID == viewerID:
		scope = "mine"
	default:
		scope = "other"
	}
	return ModelRouteView{
		ID: r.ID, Name: r.Name, RouteRef: "route:" + r.Name, DisplayName: disp, Description: r.Description,
		Provider: r.Provider, ModelName: r.ModelName, BaseURL: r.BaseURL, APIKeyMasked: masked, HasAPIKey: r.HasAPIKey,
		FallbackModel: r.FallbackModel, IsDefault: r.IsDefault, DryRun: r.DryRun, Status: status, UpdatedAt: r.UpdatedAt,
		OwnerID: r.OwnerID, OwnerName: r.OwnerName, OwnerScope: scope, Usable: r.Usable, IsOrg: r.OwnerID == "",
	}
}

// ListModelRoutes 供所有登录成员选择 Agent 模型路由（零密钥泄露）。
//   - 个人路由只有 owner 看得到；
//   - 组织级路由都看得到（含 disabled），但 Usable 由授权表决定 —— 不可用项在 UI 里置灰而不是藏起来，
//     否则「管理员收回了我的权限」会表现成「选项凭空消失」。
func (s *Service) ListModelRoutes(ctx context.Context, p domain.Principal) ([]ModelRouteView, error) {
	list, err := s.Store.ListModelRoutes(ctx, p.TenantID)
	if err != nil {
		return nil, err
	}
	out := make([]ModelRouteView, 0, len(list))
	for _, r := range list {
		if r.OwnerID != "" && r.OwnerID != p.MemberID {
			continue
		}
		r.Usable = routeUsable(r, p.MemberID)
		out = append(out, s.viewFor(r, p.MemberID))
	}
	if len(out) == 0 {
		out = append(out, ModelRouteView{
			ID: "default-chat", Name: "default-chat", RouteRef: "route:default-chat",
			DisplayName: "默认对话模型", Description: "系统内置默认路由（本地模拟）",
			Provider: "stub", ModelName: "staffbot-local", IsDefault: true, DryRun: true, Status: "active",
		})
	}
	return out, nil
}

// AdminListModelRoutes 仅企业管理员可查看全部模型路由（含 disabled）。
func (s *Service) AdminListModelRoutes(ctx context.Context, p domain.Principal) ([]ModelRouteView, error) {
	if !p.IsEnterpriseAdmin() {
		return nil, ErrForbidden
	}
	list, err := s.Store.ListModelRoutes(ctx, p.TenantID)
	if err != nil {
		return nil, err
	}
	out := make([]ModelRouteView, 0, len(list))
	for _, r := range list {
		r.Usable = routeUsable(r, p.MemberID)
		out = append(out, s.viewFor(r, p.MemberID))
	}
	return out, nil
}

// SaveModelRoute 创建或更新模型路由（API Key 信封加密落 cp.model_provider）。
//   - 企业管理员：组织级路由（owner 为空），使用范围由 SetModelRouteGrants 维护；
//   - 普通成员：只能建/改自己的路由（owner=自己），名称强制加成员前缀避免撞名。
func (s *Service) SaveModelRoute(ctx context.Context, p domain.Principal, id string, in ModelRouteInput) (*ModelRouteView, error) {
	name := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(in.Name, "route:")))
	if name == "" && !p.IsEnterpriseAdmin() {
		name = "my-model"
	}
	// 租户内路由名唯一：个人路由不加前缀，两个人都叫 my-model 会互相覆盖。
	if !p.IsEnterpriseAdmin() {
		short := strings.ReplaceAll(p.MemberID, "-", "")
		if len(short) > 6 {
			short = short[:6]
		}
		name = "u" + short + "-" + name
	}
	if !routeNameRe.MatchString(name) {
		return nil, Err(422, "SB-MODEL-1003", "路由标识须为 2~49 位小写字母/数字/连字符，例如 default-chat 或 deepseek-r1")
	}
	provider := strings.TrimSpace(in.Provider)
	if provider == "" {
		provider = "openai"
	}
	modelName := strings.TrimSpace(in.ModelName)
	if modelName == "" {
		return nil, Err(422, "SB-MODEL-1003", "模型名称（model_name）必填")
	}
	// base_url 是成员可控的出站地址：落库前先过 SSRF 守卫（调用前还会再校验一次）。
	if baseURL := strings.TrimSpace(in.BaseURL); baseURL != "" {
		if err := guardOutboundURL(baseURL); err != nil {
			return nil, Err(422, "SB-MODEL-1011", "模型地址不可用："+err.Error())
		}
	}
	status := strings.TrimSpace(in.Status)
	if status == "" {
		status = "active"
	}
	if status != "active" && status != "disabled" {
		return nil, Err(422, "SB-MODEL-1003", "状态只能是 active 或 disabled")
	}
	var existing *domain.ModelRoute
	if id != "" {
		ex, err := s.Store.GetModelRoute(ctx, p.TenantID, id)
		if err != nil {
			return nil, ErrNotFound
		}
		if !p.IsEnterpriseAdmin() && ex.OwnerID != p.MemberID {
			return nil, ErrNotFound
		}
		existing = ex
		name = ex.Name
	} else {
		id = idgen.New()
		if !p.IsEnterpriseAdmin() && name == "default-chat" {
			return nil, Err(409, "SB-MODEL-1010", "default-chat 是系统内置路由，请换一个名称")
		}
	}
	ownerID := p.MemberID
	if p.IsEnterpriseAdmin() {
		ownerID = ""
		if existing != nil {
			ownerID = existing.OwnerID
		}
	}

	var keyEnc []byte
	hasKey := false
	providerID := idgen.New()
	if existing != nil {
		if existing.ProviderID != "" {
			providerID = existing.ProviderID
		}
		keyEnc = existing.APIKeyEnc
		hasKey = existing.HasAPIKey
	}
	if rawKey := strings.TrimSpace(in.APIKey); rawKey != "" {
		box, err := s.secretBox()
		if err != nil {
			return nil, err
		}
		sealed, err := box.SealString(rawKey)
		if err != nil {
			return nil, err
		}
		keyEnc = sealed
		hasKey = true
	}
	dryRun := in.DryRun
	if !p.IsEnterpriseAdmin() {
		// 个人路由 = 用自己的 key：不允许建 dry-run 假模型（否则等于给所有人开免费 stub）。
		dryRun = false
		if strings.TrimSpace(in.BaseURL) == "" || !hasKey {
			return nil, Err(422, "SB-MODEL-1003", "请填写 Base URL 与 API Key（个人模型必须能真实调用）")
		}
	}
	if !dryRun && (strings.TrimSpace(in.BaseURL) == "" || !hasKey) && provider != "stub" {
		return nil, Err(422, "SB-MODEL-1003", "非模拟模式必须配置 Base URL 与 API Key")
	}
	disp := strings.TrimSpace(in.DisplayName)
	if disp == "" {
		disp = name
	}
	rec := &domain.ModelRoute{
		ID: id, TenantID: p.TenantID, OwnerID: ownerID, Name: name, DisplayName: disp, Description: strings.TrimSpace(in.Description),
		ProviderID: providerID, Provider: provider, ModelName: modelName, BaseURL: strings.TrimSpace(in.BaseURL),
		APIKeyEnc: keyEnc, HasAPIKey: hasKey, FallbackModel: strings.TrimSpace(in.FallbackModel),
		IsDefault: in.IsDefault || name == "default-chat", DryRun: dryRun, Status: status,
	}
	if err := s.Store.UpsertModelRoute(ctx, rec); err != nil {
		if strings.Contains(err.Error(), "duplicate") || strings.Contains(err.Error(), "23505") {
			return nil, Err(409, "SB-MODEL-1004", "同名模型路由已存在")
		}
		return nil, err
	}
	act := "model_route.create"
	if existing != nil {
		act = "model_route.update"
	}
	s.audit(ctx, p, act, "model_route", rec.ID, "allow", map[string]any{
		"name": rec.Name, "provider": rec.Provider, "model_name": rec.ModelName, "dry_run": rec.DryRun, "status": rec.Status,
	})
	fresh, err := s.Store.GetModelRoute(ctx, p.TenantID, rec.ID)
	if err != nil {
		rec.Usable = true
		v := s.viewFor(*rec, p.MemberID)
		return &v, nil
	}
	fresh.Usable = routeUsable(*fresh, p.MemberID)
	v := s.viewFor(*fresh, p.MemberID)
	return &v, nil
}

// DeleteModelRoute 删除模型路由：owner 可删自己的，企业管理员可删任意（默认路由禁止删除）。
func (s *Service) DeleteModelRoute(ctx context.Context, p domain.Principal, id string) error {
	r, err := s.Store.GetModelRoute(ctx, p.TenantID, id)
	if err != nil {
		return ErrNotFound
	}
	if !p.IsEnterpriseAdmin() && r.OwnerID != p.MemberID {
		return ErrNotFound
	}
	if r.IsDefault || r.Name == "default-chat" {
		return Err(409, "SB-MODEL-1005", "默认路由不可删除")
	}
	if err := s.Store.DeleteModelRoute(ctx, p.TenantID, id); err != nil {
		return err
	}
	s.audit(ctx, p, "model_route.delete", "model_route", id, "allow", map[string]any{"name": r.Name})
	return nil
}

// AdminTestModelRoute 测试模型路由连通性（超时 15s，模拟模式返回本地模拟确认）。
func (s *Service) TestModelRoute(ctx context.Context, p domain.Principal, id string) (*ModelRouteTestResult, error) {
	r, err := s.Store.GetModelRoute(ctx, p.TenantID, id)
	if err != nil {
		return nil, ErrNotFound
	}
	if !p.IsEnterpriseAdmin() && r.OwnerID != p.MemberID {
		return nil, ErrNotFound
	}
	start := time.Now()
	if r.DryRun || r.Provider == "stub" || r.BaseURL == "" || len(r.APIKeyEnc) == 0 {
		return &ModelRouteTestResult{
			OK: true, LatencyMS: time.Since(start).Milliseconds(), Model: r.ModelName,
			Reply: "【本地模拟】路由配置有效", DryRun: true, Message: "当前路由处于模拟模式，离线试跑可用",
		}, nil
	}
	box, err := s.secretBox()
	if err != nil {
		return nil, err
	}
	key, err := box.OpenString(r.APIKeyEnc)
	if err != nil {
		return &ModelRouteTestResult{OK: false, LatencyMS: time.Since(start).Milliseconds(), Model: r.ModelName, Message: "凭据解密失败，请重新填写 API Key"}, nil
	}
	// 真实边界在这里：库里存的地址可能是旧数据/被改过，拨号前必须再判一次。
	if err := guardOutboundURL(r.BaseURL); err != nil {
		s.Log.Warn("model route test blocked by outbound guard", "route", r.ID, "host", r.BaseURL, "err", err)
		return &ModelRouteTestResult{OK: false, LatencyMS: time.Since(start).Milliseconds(), Model: r.ModelName, Message: "目标地址不允许访问（只允许公网 http/https）"}, nil
	}
	cli := NewModelClient(r.BaseURL, key, r.ModelName)
	tctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	reply, _, err := cli.Chat(tctx, []ChatMessage{{Role: "user", Content: "请只回复 OK"}})
	lat := time.Since(start).Milliseconds()
	if err != nil {
		// 不回显上游错误文本：它会把内网地址/端口/网关细节带到前端。
		s.Log.Warn("model route test failed", "route", r.ID, "err", err)
		return &ModelRouteTestResult{OK: false, LatencyMS: lat, Model: r.ModelName, Message: "连通失败（目标不可达或被拒绝，管理员可在服务日志查看详情）"}, nil
	}
	return &ModelRouteTestResult{OK: true, LatencyMS: lat, Model: r.ModelName, Reply: strings.TrimSpace(reply), Message: "连通成功"}, nil
}

// ModelCall 是一次模型调用的完整入参（工具与归属人都要透传，避免长参数表）。
type ModelCall struct {
	TenantID     string
	AgentOwnerID string
	Route        string
	Messages     []ChatMessage
	Params       map[string]float64
	Tools        []ToolSchema
	DryRun       bool
	Fallback     *ModelClient
	OnDelta      func(string) error
	OnToolCall   func(ToolCall) error
	// OnReasoning 是思维链分片（仅真调用路径有；dry_run 桩不产思维链）。
	OnReasoning func(string) error
}

// ModelStreamForRoute 按请求 route 动态解析模型与加密凭据，并透传 params/tools/tool_calls。
func (s *Service) ModelStreamForRoute(ctx context.Context, call ModelCall) (StreamResult, error) {
	tenantID := call.TenantID
	if tenantID == "" {
		tenantID = s.Tenant
	}
	name := strings.TrimPrefix(strings.TrimSpace(call.Route), "route:")
	if name == "" {
		name = "default-chat"
	}
	if s.Store != nil {
		if r, err := s.Store.GetModelRouteByName(ctx, tenantID, name); err == nil && r != nil {
			if err := s.assertRouteUsableForOwner(ctx, tenantID, r, call.AgentOwnerID); err != nil {
				return StreamResult{}, err
			}
			if r.Status == "disabled" {
				return StreamResult{}, fmt.Errorf("模型路由 %q 已停用", r.Name)
			}
			// 成员自建路由的 base_url 可能是内网地址：拨号前必须过 SSRF 守卫。
			if r.BaseURL != "" {
				if gerr := guardOutboundURL(r.BaseURL); gerr != nil {
					return StreamResult{}, fmt.Errorf("模型路由 %q 的地址不可用", r.Name)
				}
			}
			if !r.DryRun && r.Provider != "stub" && r.BaseURL != "" && len(r.APIKeyEnc) > 0 {
				if box, err := s.secretBox(); err == nil {
					if key, err := box.OpenString(r.APIKeyEnc); err == nil && key != "" {
						cli := NewModelClient(r.BaseURL, key, r.ModelName)
						return cli.StreamWithHooks(ctx, call.Messages, call.Params, call.Tools, call.OnToolCall, call.OnDelta, call.OnReasoning)
					}
				}
			}
			// 路由明确配置为 stub / dry_run 时直接走离线模拟，不意外打到外部静态 key。
			if r.DryRun || r.Provider == "stub" {
				return s.streamDryRun(call)
			}
		}
	}
	if call.DryRun || call.Fallback == nil || !call.Fallback.Enabled() {
		return s.streamDryRun(call)
	}
	return call.Fallback.StreamWithHooks(ctx, call.Messages, call.Params, call.Tools, call.OnToolCall, call.OnDelta, call.OnReasoning)
}

// routeUsable 是模型路由可用性的唯一实现（列表、保存校验、运行期共用）：
//   - disabled 路由任何人不可用；
//   - 个人 BYOK 路由只有 owner 可用；
//   - 组织级路由全租户可用。
func routeUsable(r domain.ModelRoute, memberID string) bool {
	if r.Status == "disabled" {
		return false
	}
	if r.OwnerID != "" {
		return r.OwnerID == memberID
	}
	return true
}

// checkModelRefUsable 是「保存 Agent 时能不能选这个模型」的唯一校验。
func (s *Service) checkModelRefUsable(ctx context.Context, p domain.Principal, ref string) error {
	name := strings.TrimPrefix(strings.TrimSpace(ref), "route:")
	if name == "" || name == "default-chat" {
		return nil
	}
	r, err := s.Store.GetModelRouteByName(ctx, p.TenantID, name)
	if err != nil {
		return Err(422, "SB-MODEL-1006", "模型路由不存在："+name)
	}
	if !routeUsable(*r, p.MemberID) {
		return Err(403, "SB-MODEL-1007", "你没有该模型路由的使用权，请选择自己的模型或联系管理员")
	}
	return nil
}

// assertRouteUsableForOwner 把「模型撤权」收口到运行期：按 Agent 归属人（不是调用人）判定。
// 归属人缺失时，个人路由一律拒绝（fail-closed）。
func (s *Service) assertRouteUsableForOwner(_ context.Context, _ string, r *domain.ModelRoute, ownerID string) error {
	if ownerID == "" && r.OwnerID != "" {
		return Err(403, "SB-MODEL-1007", "模型路由 \""+r.Name+"\" 仅限创建者本人使用，运行缺少 Agent 归属人")
	}
	if !routeUsable(*r, ownerID) {
		return Err(403, "SB-MODEL-1007", "模型路由 \""+r.Name+"\" 已对 Agent 归属人撤权")
	}
	return nil
}

// streamDryRun 是离线可预测的模拟：文本按 6 字分片；声明了工具且用户要求演示时给出一次工具调用。
// 全离线单测与 E2E 依赖它，不允许改成「随机行为」。
func (s *Service) streamDryRun(call ModelCall) (StreamResult, error) {
	// `@fail` 约定：最后一条 user 消息带它时直接返回错误 → run.failed。
	// 离线桩必须能造出"失败的 run"，否则观测面板的 Badcase 回收链路无法被 E2E 覆盖
	// （dry_run 下工具与模型几乎都成功）。与 `@tool:`/`@slow:`/`@mute` 同族。
	if dryRunHasMark(call.Messages, "@fail") {
		return StreamResult{}, fmt.Errorf("dry_run: 模拟模型调用失败（@fail）")
	}
	// `@slow:<ms>` 是离线夹具钩子：把 run 的可观测窗口拉长，E2E 才能确定性地
	// 在「运行中」插入纠偏（不是生产行为，dry_run 路由除外不可达）。
	dryRunPause(call.Messages)
	if name, ok := dryRunToolName(call.Tools, call.Messages); ok {
		if err := call.OnToolCall(ToolCall{ID: "call_dry_1", Name: name, Arguments: dryRunArguments(name)}); err != nil {
			return StreamResult{}, err
		}
		return StreamResult{Tokens: 12}, nil
	}
	text, tokens, _ := dryRunText(call.Messages)
	runes := []rune(text)
	const chunk = 6
	for i := 0; i < len(runes); i += chunk {
		end := i + chunk
		if end > len(runes) {
			end = len(runes)
		}
		if call.OnDelta != nil {
			if err := call.OnDelta(string(runes[i:end])); err != nil {
				return StreamResult{Tokens: tokens}, err
			}
		}
	}
	return StreamResult{Tokens: tokens}, nil
}

// dryRunArguments 给每个内置工具一份能通过参数校验的占位参数（离线回归不该被参数错误干扰）。
func dryRunArguments(tool string) string {
	// MCP 外部工具：参数由外部 schema 定义，离线桩统一给一个空对象（多数 echo 类工具接受）。
	if strings.HasPrefix(tool, "mcp:") {
		return `{}`
	}
	switch tool {
	case "knowledge.search":
		return `{"q":"dry_run"}`
	case "memory.remember":
		return `{"fact":"dry_run","category":"fact"}`
	case "memory.forget":
		return `{"id":"dry_run"}`
	// 沙箱工具：固定占位参数，让离线回归能真的跑通「写→读→改→搜→列→跑命令」。
	// 同一 Agent 的 workspace 在 run 之间是复用的，所以这串调用会形成真实链条。
	case "tool_search":
		return `{"query":"glob","top_k":2}`
	case "sys:form_input":
		// 离线桩使用**合法** schema（两字段、一个 select），E2E 才能真的走到挂起分支。
		return `{"title":"发布确认","description":"离线桩表单",` +
			`"fields":[{"name":"env","label":"环境","type":"select","required":true,"options":["测试","生产"]},` +
			`{"name":"note","label":"备注","type":"textarea"}]}`
	case "skill.read":
		return `{"name":"incident-triage"}`
	case "fs.write":
		// 注意：必须用 JSON 的 \n 转义（raw string 里写字面反斜杠 + n），
		// 写成真实换行会让参数变成非法 JSON —— 预校验会正确地判成 invalid_args。
		return `{"path":"dry_run.txt","content":"hello dry_run\nsecond line\n"}`
	case "fs.read":
		return `{"path":"dry_run.txt","offset":1,"limit":50}`
	case "fs.edit":
		return `{"path":"dry_run.txt","old_string":"hello dry_run","new_string":"hello sandbox"}`
	case "fs.grep":
		return `{"pattern":"sandbox"}`
	case "fs.glob":
		return `{"pattern":"*"}`
	case "shell.exec":
		return `{"command":"echo ok && ls -1"}`
	// bridge（C2）的离线夹具参数：路径是设备本机的相对路径，真实执行仍由设备白名单终审。
	case "bridge.read":
		return `{"path":"README.md"}`
	case "bridge.glob":
		return `{"pattern":"*"}`
	case "bridge.grep":
		return `{"pattern":"bridge"}`
	case "bridge.write":
		return `{"path":"dry_run.txt","content":"hello bridge
"}`
	case "bridge.edit":
		return `{"path":"dry_run.txt","old_string":"hello bridge","new_string":"hello device"}`
	case "bridge.exec":
		return `{"command":"echo ok"}`
	}
	return `{}`
}

// dryRunToolName：dry_run 桩的可预测约定——最后一条用户消息含 @tool 且本轮还没调用过工具时返回一次工具调用；
// 工具结果回填后的下一轮就收敛成文本（**必然终止**）。
//
// 工具选择：`@tool:<name>` 显式指定（必须已在声明里），否则退回声明里的第一个。
// 显式指定是必要的——声明里第一个是 todo_write（harness 内部消化、不进审批门），
// 想离线覆盖「审批门」分支就必须能指定一个真正会走 PreToolUse 的工具。
func dryRunToolName(tools []ToolSchema, messages []ChatMessage) (string, bool) {
	if len(tools) == 0 {
		return "", false
	}
	for _, m := range messages {
		if m.Role == "assistant" && len(m.ToolCalls) > 0 {
			return "", false
		}
	}
	last := ""
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == "user" {
			last = messages[i].Content
			break
		}
	}
	idx := strings.Index(last, "@tool")
	if idx < 0 {
		return "", false
	}
	rest := strings.TrimSpace(strings.TrimPrefix(last[idx+len("@tool"):], ":"))
	if rest != "" {
		name := strings.Fields(rest)[0]
		for _, t := range tools {
			if t.Name == name {
				return name, true
			}
		}
	}
	return tools[0].Name, true
}

// dryRunHasMark 判断最后一条 user 消息是否带某个夹具标记。
func dryRunHasMark(messages []ChatMessage, mark string) bool {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == "user" {
			return strings.Contains(messages[i].Content, mark)
		}
	}
	return false
}

// dryRunPause 按最后一条 user 消息里的 `@slow:<ms>` 睡一会儿（上限 5s，避免卡死测试）。
func dryRunPause(messages []ChatMessage) {
	last := ""
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == "user" {
			last = messages[i].Content
			break
		}
	}
	idx := strings.Index(last, "@slow:")
	if idx < 0 {
		return
	}
	ms, err := strconv.Atoi(strings.Fields(strings.TrimSpace(last[idx+len("@slow:"):]))[0])
	if err != nil || ms <= 0 {
		return
	}
	if ms > 5000 {
		ms = 5000
	}
	time.Sleep(time.Duration(ms) * time.Millisecond)
}

// dryRunText 是离线模拟的固定答复（单测与 E2E 依赖它，不允许随机化）。
//
// `@mute` 约定：system prompt 里带它时改答固定短句（不回显用户问题）。
// 这是给「退化版本」造确定性差异用的 —— 离线桩不读 soul_md，否则门禁的
// 「退化必须被拦」分支根本没法离线验证。
func dryRunText(messages []ChatMessage) (string, int64, error) {
	for _, m := range messages {
		if m.Role == "system" && strings.Contains(m.Content, "@mute") {
			return "无法处理", 3, nil
		}
	}
	last := ""
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == "user" {
			last = messages[i].Content
			break
		}
	}
	last = strings.TrimSpace(last)
	return "【本地试跑】已收到：" + last, int64(len([]rune(last)) / 2), nil
}
