// Package app 是 im-gateway 的平台无关入站流水线与出站投递。
package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"staffbot/kit/secret"
	"staffbot/services/im-gateway/adapter"
	"staffbot/services/im-gateway/domain"
	"staffbot/services/im-gateway/ports"
	"staffbot/services/im-gateway/stream"
)

type Service struct {
	Store       ports.Store
	Box         *secret.Box
	CP          ports.Directory
	RT          ports.Runtime
	Reg         *adapter.Registry
	Coalescer   *stream.Coalescer
	Tenant      string
	WebhookBase string
	// RequireBinding 为 true 时，未绑定企业成员的 IM 用户只能收到引导绑定卡片（禁止静默转服务账号）。
	RequireBinding bool
	Log            *slog.Logger
	Now            func() time.Time

	// asks 记住「哪个会话正在等用户补答 ask_user」，让 IM 里直接回一段文字就等于作答。
	// ponytail: 进程内 map + 24h 软过期；重启会丢（丢了就退回「当成新一轮提问」的旧行为，
	// 不会串答案）。多副本时需要换 Redis，届时按 convKey 存 {run_id, task_id} 即可。
	asksMu sync.Mutex
	asks   map[string]pendingAsk
}

// pendingAsk 是一次挂起的追问（用户回文字即用它恢复 run）。
type pendingAsk struct {
	RunID  string
	TaskID string
	At     time.Time
}

const pendingAskTTL = 24 * time.Hour

func (s *Service) setPendingAsk(key, runID, taskID string) {
	s.asksMu.Lock()
	defer s.asksMu.Unlock()
	if s.asks == nil {
		s.asks = map[string]pendingAsk{}
	}
	s.asks[key] = pendingAsk{RunID: runID, TaskID: taskID, At: s.now()}
}

// takePendingAsk 取出并删除（只允许一次作答；超时视为失效）。
func (s *Service) takePendingAsk(key string) (pendingAsk, bool) {
	s.asksMu.Lock()
	defer s.asksMu.Unlock()
	p, ok := s.asks[key]
	if !ok {
		return pendingAsk{}, false
	}
	delete(s.asks, key)
	if s.now().Sub(p.At) > pendingAskTTL {
		return pendingAsk{}, false
	}
	return p, true
}

// dropPendingRun 在 run 终态/已作答后清掉残留，避免用户下一句话被误吞成答案。
func (s *Service) dropPendingRun(runID string) {
	s.asksMu.Lock()
	defer s.asksMu.Unlock()
	for k, v := range s.asks {
		if v.RunID == runID {
			delete(s.asks, k)
		}
	}
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func New(store ports.Store, box *secret.Box, cp ports.Directory, rt ports.Runtime, reg *adapter.Registry, tenant, webhookBase string, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	return &Service{Store: store, Box: box, CP: cp, RT: rt, Reg: reg, Tenant: tenant,
		WebhookBase: webhookBase, Log: log, Now: time.Now}
}

func convKey(channelID, chatID, threadID string) string {
	sum := sha256.Sum256([]byte(channelID + "|" + chatID + "|" + threadID))
	return hex.EncodeToString(sum[:16])
}

func (s *Service) channelConfig(ch *domain.Channel) (adapter.ChannelConfig, error) {
	cfg := adapter.ChannelConfig{ChannelID: ch.ID, TenantID: ch.TenantID, Provider: ch.Provider}
	if len(ch.CredentialsJSON) == 0 {
		return cfg, nil
	}
	plain, err := s.Box.Open(ch.CredentialsJSON)
	if err != nil {
		return cfg, fmt.Errorf("credentials decrypt: %w", err)
	}
	cfg.Credentials = adapter.DecodeCredentials(plain)
	return cfg, nil
}

// HandleWebhook 是统一入站控制器：验签 → 去重 → 归一化 → 分支（消息/审批回调/未知）。
func (s *Service) HandleWebhook(ctx context.Context, provider, webhookID string, r *http.Request, body []byte) (int, any, error) {
	ch, err := s.Store.GetChannelByWebhookID(ctx, webhookID)
	if err != nil {
		return 404, map[string]string{"error": "channel not found"}, nil
	}
	if ch.Provider != provider {
		return 404, map[string]string{"error": "provider mismatch"}, nil
	}
	if ch.Status != "active" {
		return 403, map[string]string{"error": "channel disabled"}, nil
	}
	ad, ok := s.Reg.Get(provider)
	if !ok {
		return 400, map[string]string{"error": "unsupported provider"}, nil
	}
	cfg, err := s.channelConfig(ch)
	if err != nil {
		return 400, map[string]string{"error": err.Error()}, nil
	}
	ev, err := ad.VerifyAndParse(r, body, cfg)
	if err != nil {
		s.Log.Warn("webhook verify failed", "provider", provider, "err", err)
		return 400, map[string]string{"error": err.Error()}, nil
	}
	if ev.Kind == "challenge" {
		return 200, map[string]string{"challenge": ev.Challenge}, nil
	}
	first, err := s.Store.MarkDedup(ctx, ch.ID, ev.ProviderEventID)
	if err != nil {
		return 500, map[string]string{"error": err.Error()}, nil
	}
	if !first {
		return 200, map[string]any{"ok": true, "duplicate": true}, nil
	}
	switch ev.Kind {
	case "action":
		return s.handleAction(ctx, ch, ev)
	case "message":
		return s.handleMessage(ctx, ad, cfg, ch, ev)
	default:
		return 200, map[string]any{"ok": true, "ignored": true}, nil
	}
}

func (s *Service) handleAction(ctx context.Context, ch *domain.Channel, ev *adapter.InboundEvent) (int, any, error) {
	if ev.Action == nil || ev.Action.RunID == "" {
		return 200, map[string]any{"ok": true, "ignored": true}, nil
	}
	// IM 审批人先映射到 staffbot 成员；未绑定则留空（审计里仍保留 provider user）。
	decidedBy := ""
	if b, _ := s.Store.MemberByProvider(ctx, ch.ID, ev.UserID); b != nil {
		decidedBy = b.MemberID
	}
	result, toast, err := s.RT.Resume(ctx, ch.TenantID, ev.Action.RunID, ev.Action.TaskID, ev.Action.Decision, decidedBy)
	if err != nil {
		return 500, map[string]string{"error": err.Error()}, nil
	}
	s.Log.Info("approval action", "channel", ch.ID, "run", ev.Action.RunID, "decision", ev.Action.Decision, "result", result)
	return 200, map[string]any{"ok": true, "result": result, "toast": toast}, nil
}

func (s *Service) handleMessage(ctx context.Context, ad adapter.Adapter, cfg adapter.ChannelConfig, ch *domain.Channel, ev *adapter.InboundEvent) (int, any, error) {
	if strings.TrimSpace(ev.Text) == "" {
		return 200, map[string]any{"ok": true, "ignored": true}, nil
	}
	snap, err := s.CP.ResolveByChannel(ctx, ch.TenantID, ch.ID)
	if err != nil {
		s.reply(ctx, ad, cfg, ch, ev, adapter.OutboundMsg{Text: "该渠道尚未绑定可用员工，请联系管理员。"}, "")
		return 200, map[string]any{"ok": true, "reply": "unbound"}, nil
	}
	memberID := ""
	if b, _ := s.Store.MemberByProvider(ctx, ch.ID, ev.UserID); b != nil {
		memberID = b.MemberID
	}
	// 群聊只在 @ 机器人或 / 命令时触发 turn；其余只入库会话，不打扰员工且不产生 run。
	if ev.ChatType == "group" || strings.HasPrefix(ev.ChatID, "group:") {
		text := strings.TrimSpace(ev.Text)
		if !ev.Mentioned && !strings.HasPrefix(text, "@") && !strings.HasPrefix(text, "/") {
			_, _ = s.Store.UpsertChatSession(ctx, ch.TenantID, ch.ID, ev.ChatID, ev.ThreadID, snap.EmployeeID)
			return 200, map[string]any{"ok": true, "ignored": true, "reason": "group_not_mentioned"}, nil
		}
	}
	// 未绑定成员：发引导绑定卡片，严禁用空身份或服务账号代替真实成员启动 run。
	if (s.RequireBinding || cfg.Credentials["require_binding"] == "true") && memberID == "" {
		s.reply(ctx, ad, cfg, ch, ev, adapter.OutboundMsg{
			Text: "请先完成企业账号绑定后再使用数字员工",
			Card: &adapter.Card{
				Title: "需要绑定企业账号",
				Body:  "当前 IM 账号尚未绑定 StaffBot 企业成员身份（禁止静默使用服务账号）。请点击下方按钮完成 SSO/OBO 绑定。",
				Buttons: []adapter.Button{{ID: "bind_account", Text: "立即绑定账号",
					Value: map[string]string{"provider_user_id": ev.UserID}}},
			},
		}, "")
		return 200, map[string]any{"ok": true, "reply": "bind_required"}, nil
	}
	if memberID == "" {
		// 未开启严格绑定时的兼容路径：必须在日志里显式标注，不能当成正常身份。
		s.Log.Warn("unbound member runs with empty principal", "channel", ch.ID, "provider", ch.Provider, "provider_user", ev.UserID)
	}
	_, _ = s.Store.UpsertChatSession(ctx, ch.TenantID, ch.ID, ev.ChatID, ev.ThreadID, snap.EmployeeID)

	// `/mode` 命令：查看或切换「我自己」的权限模式（与网站使用态共用同一份设置）。
	if handled, status, payload := s.handleModeCommand(ctx, ad, cfg, ch, ev, snap.EmployeeID, memberID); handled {
		return status, payload, nil
	}
	// `/steer <内容>`：给「当前任务」补一句约束（不好好答就别停下来重开一轮）。
	if handled, status, payload := s.handleSteerCommand(ctx, ad, cfg, ch, ev, memberID); handled {
		return status, payload, nil
	}

	// 会话里有挂起的 ask_user → 这段文字就是回答，不再开新一轮。
	// 追问是「AI 问、用户答」：只让按钮能答的话，用户在 IM 里敲的字全变成了新任务。
	if p, ok := s.takePendingAsk(convKey(ch.ID, ev.ChatID, ev.ThreadID)); ok {
		decidedBy := memberID
		result, toast, err := s.RT.Resume(ctx, ch.TenantID, p.RunID, p.TaskID, strings.TrimSpace(ev.Text), decidedBy)
		if err != nil {
			// 恢复失败：把待答态放回去，用户改个说法还能重试（不当成新一轮提问）。
			s.setPendingAsk(convKey(ch.ID, ev.ChatID, ev.ThreadID), p.RunID, p.TaskID)
			s.reply(ctx, ad, cfg, ch, ev, adapter.OutboundMsg{Text: "回答没能提交（运行服务暂时不可用），请稍后再发一次。"}, "")
			return 200, map[string]any{"ok": true, "error": err.Error()}, nil
		}
		s.Log.Info("im answer to ask_user", "channel", ch.ID, "run", p.RunID, "result", result)
		text := "已收到你的回答，继续执行中…"
		if result != "RESUMED" {
			text = firstNonEmpty(toast, "这条追问已失效（可能已在控制台作答或已超时）")
		}
		s.reply(ctx, ad, cfg, ch, ev, adapter.OutboundMsg{Text: text}, "")
		return 200, map[string]any{"ok": true, "result": result}, nil
	}

	// 生效模式 = 该成员自己的覆盖 > 创建者默认（与网站使用态同一规则，IM 里切了立刻生效）。
	mode := ""
	if memberID != "" {
		if m, _, _, err := s.CP.GetUserMode(ctx, snap.EmployeeID, memberID); err == nil {
			mode = m
		}
	}
	// 群绑定了部门 → 木桶作用域按群走（否则按提问人团队回退）。
	// 这一步是「A 部门成员在 B 部门的群提问」不越权的关键：作用域取群，不取提问人。
	groupTeam := ""
	if chatTypeOf(ev) == "group" {
		if t, err := s.Store.GroupTeam(ctx, ch.TenantID, ch.ID, ev.ChatID); err == nil {
			groupTeam = t
		} else {
			s.Log.Warn("group team lookup failed, falling back to caller team", "chat", ev.ChatID, "err", err)
		}
	}
	out, err := s.RT.SubmitTurn(ctx, ports.TurnInput{
		TenantID: ch.TenantID, MemberID: memberID, EmployeeID: snap.EmployeeID,
		IdempotencyKey:  ch.ID + ":" + ev.ProviderEventID,
		ConversationKey: convKey(ch.ID, ev.ChatID, ev.ThreadID), Text: ev.Text,
		PermissionMode: mode, ChatType: chatTypeOf(ev), GroupTeam: groupTeam,
	})
	if err != nil {
		s.reply(ctx, ad, cfg, ch, ev, adapter.OutboundMsg{Text: "运行服务暂时不可用，请稍后再试。"}, "")
		return 200, map[string]any{"ok": true, "error": err.Error()}, nil
	}
	// 落 run_route：结果由事件消费者按 run_id 找回渠道上下文（任意副本可投递）。
	if out.RunID != "" {
		if err := s.Store.SaveRunRoute(ctx, &domain.RunRoute{
			RunID: out.RunID, TenantID: ch.TenantID, ChannelID: ch.ID, Provider: ch.Provider,
			ChatID: ev.ChatID, ThreadID: ev.ThreadID, ProviderEventID: ev.ProviderEventID,
			MemberID: memberID,
		}); err != nil {
			s.Log.Error("save run route", "run", out.RunID, "err", err)
		}
	}
	return 200, map[string]any{"ok": true, "run_id": out.RunID, "disposition": out.Disposition}, nil
}

// chatTypeOf 归一化会话类型：群聊必须显式标记，其它一律按私聊处理。
func chatTypeOf(ev *adapter.InboundEvent) string {
	if ev.ChatType == "group" {
		return "group"
	}
	return "p2p"
}

// ---------- 异步投递（Redis Streams 消费，替代 250ms 轮询） ----------

type runEnvelope struct {
	Type     string          `json:"type"`
	TenantID string          `json:"tenant_id"`
	RunID    string          `json:"run_id"`
	Seq      int64           `json:"seq"`
	TraceID  string          `json:"trace_id"`
	Data     json.RawMessage `json:"data"`
}

// HandleRunEvent 消费 sb-run-events：幂等去重 → 查 run_route → 渲染投递。
// 返回 error 时不 ACK，由 XAUTOCLAIM 重投（超过 Retry 进 <topic>:dlq）。
func (s *Service) HandleRunEvent(ctx context.Context, payload []byte) error {
	var env runEnvelope
	if err := json.Unmarshal(payload, &env); err != nil {
		return fmt.Errorf("event envelope: %w", err)
	}
	if env.RunID == "" {
		return nil
	}
	switch env.Type {
	case "run.node.delta", "run.approval.required", "run.resumed", "run.succeeded", "run.failed", "run.cancelled",
		"run.knowledge.restricted", "run.agent.on_stop_retry":
	default:
		return nil
	}
	// 追问的作答态先维护：ask_user 挂起时记住会话，终态时清掉。
	// 必须放在 IsDelivered 之前，否则重复投递的事件会把映射漏建。
	if route, rerr := s.Store.GetRunRoute(ctx, env.RunID); rerr == nil && route != nil {
		key := convKey(route.ChannelID, route.ChatID, route.ThreadID)
		switch env.Type {
		case "run.approval.required":
			var d struct {
				TaskID string `json:"task_id"`
				Kind   string `json:"interaction_kind"`
			}
			if json.Unmarshal(env.Data, &d) == nil && d.Kind == "ask_user" && d.TaskID != "" {
				s.setPendingAsk(key, env.RunID, d.TaskID)
			}
		case "run.succeeded", "run.failed", "run.cancelled":
			s.dropPendingRun(env.RunID)
		}
	}

	done, err := s.Store.IsDelivered(ctx, env.RunID, env.Seq)
	if err != nil {
		return err
	}
	if done {
		return nil // at-least-once：已投递过
	}
	route, err := s.Store.GetRunRoute(ctx, env.RunID)
	if err != nil {
		return err
	}
	if route == nil {
		return nil // 控制台试跑等非 IM 来源
	}
	// 受限标记必须最先落库：它之后的正文（含流式 delta）一律不进群。
	// 事件按 run_id 有序投递，所以本条一定先于后续 delta 被处理。
	if env.Type == "run.knowledge.restricted" {
		if err := s.Store.MarkRunRestricted(ctx, env.RunID); err != nil {
			return err
		}
		s.Log.Info("run marked restricted", "run", env.RunID, "channel", route.ChannelID)
		return s.markDelivered(ctx, env.RunID, env.Seq)
	}
	ch, err := s.Store.GetChannel(ctx, route.ChannelID)
	if err != nil {
		return err
	}
	cfg, err := s.channelConfig(ch)
	if err != nil {
		return err
	}
	ad, ok := s.Reg.Get(route.Provider)
	if !ok {
		return nil
	}
	target := stream.Target{
		RunID: env.RunID, ChannelID: ch.ID, Provider: ch.Provider,
		ChatID: route.ChatID, ThreadID: route.ThreadID, ReplyTo: route.ProviderEventID,
		Adapter: ad, Config: cfg,
		OnSent: func(ref adapter.MessageRef, kind string) {
			_ = s.Store.SaveMessageRef(ctx, domain.MessageRef{
				ChannelID: ch.ID, ChatID: route.ChatID, ThreadID: route.ThreadID,
				ProviderMessageID: ref.ProviderMessageID, RunID: env.RunID, Kind: kind,
			})
		},
	}
	if env.Type == "run.agent.on_stop_retry" {
		// OnStop 打回：被否决的第一遍文本必须从卡片缓冲里清掉，否则会与重试答案拼成两段。
		if s.Coalescer != nil {
			s.Coalescer.ResetText(env.RunID)
		}
		return s.markDelivered(ctx, env.RunID, env.Seq)
	}
	if env.Type == "run.node.delta" {
		var d struct {
			Delta string `json:"delta"`
			// Restricted 是生产者打的「本条正文不许进群」标记：正文的可见性由事件**自身**决定，
			// 不依赖「run.knowledge.restricted 先到」这一投递顺序假设。
			Restricted bool `json:"restricted"`
		}
		if err := json.Unmarshal(env.Data, &d); err != nil {
			return err
		}
		if route.Restricted || d.Restricted {
			// 命中受限资料后，群聊不再接收任何正文（答案走 run.succeeded 的私聊分支）。
			return s.markDelivered(ctx, env.RunID, env.Seq)
		}
		if s.Coalescer == nil {
			return nil
		}
		s.Coalescer.PushDelta(ctx, target, env.Seq, d.Delta)
		return s.markDelivered(ctx, env.RunID, env.Seq)
	}
	msg, err := eventMessage(env.Type, env.RunID, env.TraceID, env.Data)
	if err != nil {
		return err
	}
	// 群聊命中受限资料：群内只留脱敏提示，完整回答定向私聊给提问人（禁止把个人/受限资料发进群）。
	if env.Type == "run.succeeded" && restrictedOf(env.Data) {
		msg = s.deliverRestricted(ctx, ch, cfg, ad, route, msg)
	}
	// 普通人工恢复等无需额外消息的事件返回空消息，不得占用一次渠道调用。
	if msg.Text == "" && msg.Card == nil {
		return nil
	}
	if s.Coalescer != nil && s.Coalescer.Finalize(ctx, target, env.Seq, msg) {
		return s.markDelivered(ctx, env.RunID, env.Seq)
	}
	if err := s.send(ctx, ad, cfg, ch, route.ChatID, route.ThreadID, route.ProviderEventID, env.RunID, msg); err != nil {
		return err // 返回 error → 不 ACK，等 XAUTOCLAIM 重投；去重标记没写，重投必然重试
	}
	return s.markDelivered(ctx, env.RunID, env.Seq)
}

// markDelivered 只在投递成功后调用；写失败返回 error 让 MQ 重投（宁可重复投，不可丢终态）。
func (s *Service) markDelivered(ctx context.Context, runID string, seq int64) error {
	if _, err := s.Store.MarkDelivered(ctx, runID, seq); err != nil {
		s.Log.Error("mark delivered", "run", runID, "seq", seq, "err", err)
		return err
	}
	return nil
}

// humanSize 把字节数转成人读的大小（卡片上只需要近似值）。
func humanSize(n int64) string {
	switch {
	case n >= 1<<20:
		return strconv.FormatFloat(float64(n)/(1<<20), 'f', 1, 64) + "MB"
	case n >= 1<<10:
		return strconv.Itoa(int(n>>10)) + "KB"
	}
	return strconv.FormatInt(n, 10) + "B"
}

// restrictedOf 读取 run.succeeded 里的受限标记（harness 判定 group 检索被木桶原则拦下）。
func restrictedOf(data json.RawMessage) bool {
	var probe struct {
		Restricted bool `json:"restricted"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return false
	}
	return probe.Restricted
}

// deliverRestricted 把完整回答搬进私聊，群里只发一句脱敏提示。
// 私聊失败是「用户看不到答案」，必须在群里明说（禁止假装已发送）。
func (s *Service) deliverRestricted(ctx context.Context, ch *domain.Channel, cfg adapter.ChannelConfig,
	ad adapter.Adapter, route *domain.RunRoute, full adapter.OutboundMsg) adapter.OutboundMsg {
	notice := adapter.OutboundMsg{
		ChatID: route.ChatID, ThreadID: route.ThreadID, ReplyTo: route.ProviderEventID,
		Text: "涉及受限资料，已私聊发给您。",
		Card: &adapter.Card{Title: "涉及受限资料", Body: "该问题命中了仅你可见的受限资料，完整回答已通过私聊发送。",
			Color: "orange"},
	}
	if route.MemberID == "" {
		notice.Card.Body = "该问题命中了受限资料，但未能识别提问人，无法私聊。请在控制台查看运行详情。"
		s.Log.Warn("restricted run without member binding", "run", route.RunID, "channel", ch.ID)
		return notice
	}
	b, err := s.Store.MemberByID(ctx, ch.TenantID, ch.ID, route.MemberID)
	if err != nil || b == nil || b.ProviderUserID == "" {
		notice.Card.Body = "该问题命中了受限资料，但你没有绑定 IM 身份，无法私聊。请先绑定后再问。"
		s.Log.Warn("restricted run: member not bound", "run", route.RunID, "member", route.MemberID)
		return notice
	}
	dm := full
	dm.ChatID = b.ProviderUserID
	dm.ThreadID = ""
	dm.ReplyTo = ""
	dm.ReceiveIDType = "open_id"
	if err := s.send(ctx, ad, cfg, ch, dm.ChatID, "", "", route.RunID, dm); err != nil {
		s.Log.Error("restricted dm failed", "run", route.RunID, "member", route.MemberID, "err", err)
		notice.Card.Body = "该问题命中了受限资料，但私聊发送失败（" + err.Error() + "）。请稍后重试或在控制台查看。"
		return notice
	}
	s.Log.Info("restricted answer delivered by dm", "run", route.RunID, "member", route.MemberID)
	return notice
}

// formInputMessage 渲染「多字段表单」摘要卡。
//
// IM 的消息卡片没有通用表单控件（飞书/钉钉都不支持），硬做一个空按钮卡等于骗用户。
// 这里如实列出字段（label/必填/可选值）并引导去控制台填写 —— 不丢字段、不静默退化。
func formInputMessage(runID, taskID string, f *struct {
	Title       string `json:"title"`
	Description string `json:"description"`
	Fields      []struct {
		Label    string   `json:"label"`
		Type     string   `json:"type"`
		Required bool     `json:"required"`
		Options  []string `json:"options"`
	} `json:"fields"`
}) adapter.OutboundMsg {
	lines := make([]string, 0, len(f.Fields)+2)
	if f.Description != "" {
		lines = append(lines, f.Description)
	}
	for i, fd := range f.Fields {
		line := fmt.Sprintf("%d. %s", i+1, fd.Label)
		if fd.Required {
			line += "（必填）"
		}
		if len(fd.Options) > 0 {
			line += "：可选 " + strings.Join(fd.Options, " / ")
		}
		lines = append(lines, line)
	}
	lines = append(lines, "", "IM 卡片不支持表单输入，请到控制台「待办」里提交这张表单。")
	title := f.Title
	if title == "" {
		title = "需要你填写一张表单"
	}
	return adapter.OutboundMsg{Text: title, Card: &adapter.Card{
		Title: title, Body: strings.Join(lines, "\n"),
		Buttons: []adapter.Button{{ID: "open_console", Text: "去控制台填写",
			Value: map[string]string{"run_id": runID, "task_id": taskID}}},
	}}
}

// eventMessage 只做平台无关的渲染；卡片按钮值即审批回调载荷。
func eventMessage(typ, runID, traceID string, data json.RawMessage) (adapter.OutboundMsg, error) {
	switch typ {
	case "run.approval.required":
		var d struct {
			TaskID  string `json:"task_id"`
			Title   string `json:"title"`
			Body    string `json:"body"`
			Kind    string `json:"interaction_kind"`
			Payload struct {
				Title       string `json:"title"`
				Description string `json:"description"`
				Fields      []struct {
					Label    string   `json:"label"`
					Type     string   `json:"type"`
					Required bool     `json:"required"`
					Options  []string `json:"options"`
				} `json:"fields"`
			} `json:"payload"`
			Buttons []struct {
				ID   string `json:"id"`
				Text string `json:"text"`
			} `json:"buttons"`
		}
		if err := json.Unmarshal(data, &d); err != nil {
			return adapter.OutboundMsg{}, err
		}
		if d.Kind == "form_input" {
			return formInputMessage(runID, d.TaskID, &d.Payload), nil
		}
		card := &adapter.Card{Title: d.Title, Body: d.Body}
		for _, b := range d.Buttons {
			decision := b.ID
			if decision == "" {
				decision = "approve"
			}
			card.Buttons = append(card.Buttons, adapter.Button{ID: b.ID, Text: b.Text,
				Value: map[string]string{"run_id": runID, "task_id": d.TaskID, "decision": decision}})
		}
		if len(card.Buttons) == 0 {
			card.Buttons = []adapter.Button{{ID: "approve", Text: "批准",
				Value: map[string]string{"run_id": runID, "decision": "approve"}}}
		}
		return adapter.OutboundMsg{Text: card.Title, Card: card}, nil

	case "run.succeeded":
		var d struct {
			Outputs   map[string]any `json:"outputs"`
			Truncated bool           `json:"truncated"`
			Degraded  bool           `json:"degraded"`
			Artifacts []struct {
				ObjectKey string `json:"object_key"`
				Filename  string `json:"filename"`
				SizeBytes int64  `json:"size_bytes"`
			} `json:"artifacts"`
		}
		_ = json.Unmarshal(data, &d)
		text := outputText(d.Outputs)
		// 产物清单：终端用户需要拿到文件（链接走控制台下载接口，带租户校验）。
		if len(d.Artifacts) > 0 {
			text += "\n\n📎 产物（点开下载）："
			for _, a := range d.Artifacts {
				text += "\n- " + a.Filename + "（" + humanSize(a.SizeBytes) + "）"
			}
		}
		// 截断与降级必须显式披露（禁止静默成功 / 静默降级）。
		if d.Truncated {
			text += "\n\n⚠️ 本次回复因长度上限被截断，可回复“继续”获取剩余内容。"
		}
		if d.Degraded {
			text += "\n\nℹ️ 部分工具能力暂不可用，回答已基于可用信息生成。"
		}
		return adapter.OutboundMsg{Text: text}, nil

	case "run.resumed":
		var d struct {
			Decision string `json:"decision"`
		}
		_ = json.Unmarshal(data, &d)
		if d.Decision != "timeout" {
			return adapter.OutboundMsg{}, nil
		}
		return adapter.OutboundMsg{
			Text: "【已超时】审批已超时关闭",
			Card: &adapter.Card{
				Title:   "【已超时】审批已超时",
				Body:    "该审批节点已超过截止时间，系统已按超时策略自动处理（按钮已失效）。",
				Color:   "orange",
				Buttons: nil,
			},
		}, nil

	case "run.failed":
		var d struct {
			ErrorCode string `json:"error_code"`
			NodeID    string `json:"node_id"`
			Message   string `json:"message"`
		}
		_ = json.Unmarshal(data, &d)
		if d.ErrorCode == "" {
			d.ErrorCode = "SB-RUN-1000"
		}
		if traceID == "" {
			traceID = "trace-" + runID
		}
		traceURL := "/console/runs/" + runID + "?trace_id=" + traceID
		body := fmt.Sprintf("错误码：%s\n详情：%s\nTrace：%s（%s）", d.ErrorCode, d.Message, traceID, traceURL)
		if d.NodeID != "" {
			body = fmt.Sprintf("错误码：%s\n节点：%s\n详情：%s\nTrace：%s（%s）", d.ErrorCode, d.NodeID, d.Message, traceID, traceURL)
		}
		title := "【执行失败】" + d.ErrorCode
		return adapter.OutboundMsg{
			Text: title + " " + body,
			Card: &adapter.Card{Title: title, Body: body, Color: "red"},
		}, nil

	case "run.cancelled":
		return adapter.OutboundMsg{Text: "运行已取消。"}, nil
	}
	return adapter.OutboundMsg{}, nil
}

// send 是出站唯一入口：能力降级必须写进消息（禁止静默）。
func (s *Service) send(ctx context.Context, ad adapter.Adapter, cfg adapter.ChannelConfig, ch *domain.Channel,
	chatID, threadID, replyTo, runID string, msg adapter.OutboundMsg) error {
	msg.ChatID = firstNonEmpty(msg.ChatID, chatID)
	msg.ThreadID = firstNonEmpty(msg.ThreadID, threadID)
	caps := ad.Capabilities()
	if msg.ThreadID != "" && !caps.Thread {
		msg.ReplyTo = firstNonEmpty(msg.ReplyTo, replyTo)
		msg.Degraded = "（该渠道不支持话题，已改为引用回复）"
		s.Log.Info("thread degraded", "channel", ch.ID, "provider", ch.Provider, "run", runID)
	}
	ref, err := ad.RenderAndSend(ctx, cfg, msg)
	if err != nil {
		s.Log.Error("send failed", "channel", ch.ID, "err", err)
		return err
	}
	kind := "text"
	if msg.Card != nil {
		kind = "card"
	}
	_ = s.Store.SaveMessageRef(ctx, domain.MessageRef{ChannelID: ch.ID, ChatID: msg.ChatID,
		ThreadID: msg.ThreadID, ProviderMessageID: ref.ProviderMessageID, RunID: runID, Kind: kind})
	return nil
}

// reply 保留入站路径的语义：继承会话坐标与事件 id。
func (s *Service) reply(ctx context.Context, ad adapter.Adapter, cfg adapter.ChannelConfig, ch *domain.Channel,
	ev *adapter.InboundEvent, msg adapter.OutboundMsg, runID string) {
	// 入站路径没有 MQ 重投语义，失败只能记日志（用户可见的降级文案在 msg 里）。
	_ = s.send(ctx, ad, cfg, ch, ev.ChatID, ev.ThreadID, ev.ProviderEventID, runID, msg)
}

func outputText(outputs map[string]any) string {
	if s, ok := outputs["answer"].(string); ok && s != "" {
		return s
	}
	if len(outputs) > 0 {
		if b, err := json.Marshal(outputs); err == nil {
			return string(b)
		}
	}
	return "已完成。"
}

// ---------- 渠道管理（gRPC 与 cp 代理共用） ----------

func (s *Service) UpsertChannel(ctx context.Context, in ports.ChannelUpsert) (*domain.Channel, error) {
	ch := &domain.Channel{TenantID: in.TenantID, Provider: in.Provider,
		ProviderTenantID: in.ProviderTenantID, Status: in.Status, ID: in.ChannelID}
	var existing *domain.Channel
	if in.ChannelID != "" {
		got, err := s.Store.GetChannel(ctx, in.ChannelID)
		if err != nil {
			return nil, domain.ErrNotFound
		}
		existing = got
		ch.WebhookID = got.WebhookID
		if ch.Provider == "" {
			ch.Provider = got.Provider
		}
		if ch.ProviderTenantID == "" {
			ch.ProviderTenantID = got.ProviderTenantID
		}
		if ch.Status == "" {
			ch.Status = got.Status
		}
	}
	if _, ok := s.Reg.Get(ch.Provider); !ok {
		return nil, fmt.Errorf("unsupported provider: %s", ch.Provider)
	}
	switch {
	case in.CredentialsJSON != "":
		sealed, err := s.Box.SealString(in.CredentialsJSON)
		if err != nil {
			return nil, err
		}
		ch.CredentialsJSON = sealed
	case existing != nil:
		// 部分更新（只改 status）沿用原密文，避免 INSERT 行违反 NOT NULL。
		ch.CredentialsJSON = existing.CredentialsJSON
	default:
		ch.CredentialsJSON, _ = s.Box.SealString(`{}`)
	}
	if err := s.Store.UpsertChannel(ctx, ch); err != nil {
		return nil, err
	}
	return s.Store.GetChannel(ctx, ch.ID)
}

func (s *Service) ListChannels(ctx context.Context, tenantID string) ([]domain.Channel, error) {
	return s.Store.ListChannels(ctx, tenantID)
}

func (s *Service) SetChannelStatus(ctx context.Context, tenantID, id, status string) (*domain.Channel, error) {
	if status != "active" && status != "disabled" {
		return nil, fmt.Errorf("status 只能是 active|disabled")
	}
	return s.Store.SetChannelStatus(ctx, tenantID, id, status)
}

// DeleteChannel 删除渠道（管理员能力；派生数据随渠道一起清理）。
func (s *Service) DeleteChannel(ctx context.Context, tenantID, id string) error {
	if err := s.Store.DeleteChannel(ctx, tenantID, id); err != nil {
		return err
	}
	s.Log.Info("channel deleted", "channel", id, "tenant", tenantID)
	return nil
}

func (s *Service) WebhookURL(ch *domain.Channel) string {
	return strings.TrimRight(s.WebhookBase, "/") + "/im/v1/webhook/" + ch.Provider + "/" + ch.WebhookID
}

// firstNonEmpty 便于出站消息继承入站会话坐标。
func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// modeHelp 是 /mode 的用法提示（IM 里没有 Tab 补全，必须一次说清）。
const steerHelp = "用法：/steer <补充说明> —— 任务还在跑时，把这句话注入到下一轮（不会打断正在执行的工具）。" + "\n" + "\n" +
	"例如：/steer 输出改成表格，只保留前 10 条"

// handleSteerCommand 处理 IM 里的运行中纠偏。
//
// 找「当前任务」的方式：im.run_route 里该会话最近一次 run（多副本也一致）。
// 它是否还在 running 由 runtime 判定 —— im 不跨 schema 读 rt.run。
func (s *Service) handleSteerCommand(ctx context.Context, ad adapter.Adapter, cfg adapter.ChannelConfig,
	ch *domain.Channel, ev *adapter.InboundEvent, memberID string) (bool, int, any) {
	text := strings.TrimSpace(ev.Text)
	if !strings.HasPrefix(strings.ToLower(text), "/steer") {
		return false, 0, nil
	}
	if memberID == "" {
		s.reply(ctx, ad, cfg, ch, ev, adapter.OutboundMsg{Text: "插话纠偏前请先完成企业账号绑定。"}, "")
		return true, 200, map[string]any{"ok": true, "reply": "bind_required"}
	}
	arg := strings.TrimSpace(text[len("/steer"):])
	if arg == "" {
		s.reply(ctx, ad, cfg, ch, ev, adapter.OutboundMsg{Text: steerHelp}, "")
		return true, 200, map[string]any{"ok": true, "reply": "steer_help"}
	}
	runID, err := s.Store.LatestRunIDByChat(ctx, ch.TenantID, ev.ChatID, memberID)
	if err != nil {
		s.Log.Warn("steer: lookup latest run failed", "chat", ev.ChatID, "err", err)
		s.reply(ctx, ad, cfg, ch, ev, adapter.OutboundMsg{Text: "查找当前任务失败，请稍后再试。"}, "")
		return true, 200, map[string]any{"ok": true, "error": "steer_lookup_failed"}
	}
	if runID == "" {
		s.reply(ctx, ad, cfg, ch, ev, adapter.OutboundMsg{
			Text: "这个会话还没有任务可插话。直接发消息开始一个任务，运行中再用 /steer 补充。"}, "")
		return true, 200, map[string]any{"ok": true, "reply": "steer_no_run"}
	}
	status, err := s.CP.SteerRun(ctx, memberID, runID, arg)
	if err != nil {
		s.Log.Warn("steer: forward failed", "run", runID, "err", err)
		s.reply(ctx, ad, cfg, ch, ev, adapter.OutboundMsg{Text: "插话失败，请稍后再试。"}, "")
		return true, 200, map[string]any{"ok": true, "error": "steer_failed"}
	}
	switch status {
	case "QUEUED":
		s.reply(ctx, ad, cfg, ch, ev, adapter.OutboundMsg{
			Text: "已将补充指令注入当前任务（模型会在下一轮采纳）。"}, "")
		return true, 200, map[string]any{"ok": true, "steered": true, "run": runID}
	case "NOT_RUNNING":
		s.reply(ctx, ad, cfg, ch, ev, adapter.OutboundMsg{
			Text: "当前任务已经结束了，没法再插话。直接发新消息即可开始下一轮。"}, "")
		return true, 200, map[string]any{"ok": true, "reply": "steer_not_running"}
	case "QUEUE_FULL":
		s.reply(ctx, ad, cfg, ch, ev, adapter.OutboundMsg{
			Text: "补充指令排太多了（上限 20 条），等模型处理完当前几条再试。"}, "")
		return true, 200, map[string]any{"ok": true, "reply": "steer_queue_full"}
	default:
		// NOT_FOUND：不属于你或不存在 —— 一律按「没有任务」回应，不泄露存在性。
		s.reply(ctx, ad, cfg, ch, ev, adapter.OutboundMsg{
			Text: "这个会话没有你可以插话的运行中任务。"}, "")
		return true, 200, map[string]any{"ok": true, "reply": "steer_not_found"}
	}
}

const modeHelp = "用法：/mode 查看当前模式；/mode plan|default|accept_edits|bypass 切换；/mode reset 恢复创建者默认。\n\n" +
	"· plan 只读规划（不执行写操作）　· default 每次执行前确认　· accept_edits 自动执行（仅发布/绑定等控制面审批）　· bypass 全自动（四档都可自由切换）"

func (s *Service) handleModeCommand(ctx context.Context, ad adapter.Adapter, cfg adapter.ChannelConfig,
	ch *domain.Channel, ev *adapter.InboundEvent, employeeID, memberID string) (bool, int, any) {
	text := strings.TrimSpace(ev.Text)
	if !strings.HasPrefix(strings.ToLower(text), "/mode") {
		return false, 0, nil
	}
	if memberID == "" {
		s.reply(ctx, ad, cfg, ch, ev, adapter.OutboundMsg{Text: "切换权限模式前请先完成企业账号绑定。"}, "")
		return true, 200, map[string]any{"ok": true, "reply": "bind_required"}
	}
	arg := strings.TrimSpace(text[len("/mode"):])
	if arg == "" {
		mode, def, overridden, err := s.CP.GetUserMode(ctx, employeeID, memberID)
		if err != nil {
			s.reply(ctx, ad, cfg, ch, ev, adapter.OutboundMsg{Text: "读取权限模式失败，请稍后再试。"}, "")
			return true, 200, map[string]any{"ok": true, "error": "mode_read_failed"}
		}
		src := "创建者默认"
		if overridden {
			src = "我的设置"
		}
		s.reply(ctx, ad, cfg, ch, ev, adapter.OutboundMsg{
			Text: fmt.Sprintf("当前权限模式：%s（来源：%s；创建者默认：%s）\n\n%s", mode, src, def, modeHelp),
		}, "")
		return true, 200, map[string]any{"ok": true, "mode": mode, "overridden": overridden}
	}
	mode, err := s.CP.SetUserMode(ctx, employeeID, memberID, strings.ToLower(arg))
	if err != nil {
		s.reply(ctx, ad, cfg, ch, ev, adapter.OutboundMsg{
			Text: "无法切换：" + err.Error() + "\n\n" + modeHelp,
		}, "")
		return true, 200, map[string]any{"ok": true, "error": "mode_set_failed"}
	}
	s.reply(ctx, ad, cfg, ch, ev, adapter.OutboundMsg{
		Text: fmt.Sprintf("已切换为 %s（只影响你自己）", mode),
	}, "")
	return true, 200, map[string]any{"ok": true, "mode": mode}
}
