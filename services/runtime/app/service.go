// Package app 是 runtime 的业务层：受理、执行、挂起与恢复。
package app

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"staffbot/contracts/dsl"
	"staffbot/kit/idgen"
	"staffbot/kit/otelkit"
	kitredis "staffbot/kit/redis"
	"staffbot/services/runtime/domain"
	"staffbot/services/runtime/ports"
)

type Service struct {
	Store ports.Store
	Dir   ports.Directory
	LLM   ports.ModelGateway
	// Know 是知识检索端口；为 nil 时带检索标记的 Agent 直接 SB-RUN-1007（不允许静默无资料作答）。
	Know ports.Knowledge
	// Cap 是沙箱工具端口（capability-hub）；为 nil 时 fs.*/shell.exec 不暴露（沙箱未部署就明确不可用）。
	Cap   ports.Capability
	Relay *Relay
	// ConvLock 保证同一 conversation_key 的 turn 严格串行（Redis 租约 / 进程内键锁）。
	ConvLock kitredis.Locker
	// SteerQueue 保存运行中纠偏（有界 FIFO：Redis 多副本 / 内存单机）。
	SteerQueue kitredis.Queue
	// CancelBus 把「取消某个 run」广播给持有 goroutine 的副本（Pub/Sub，至多一次）。
	CancelBus kitredis.CancelBus
	// cancels 是「正在跑的 run → 取消函数」的登记表：Cancel 靠它把中断真正传到循环里。
	// ponytail: 进程内 Map（单副本）；多副本需把取消意图落 Redis + 各副本订阅。
	cancels sync.Map
	Log     *slog.Logger
	// Now 可注入（测试/时钟统一）。
	Now func() time.Time
}

func New(store ports.Store, dir ports.Directory, llm ports.ModelGateway, know ports.Knowledge, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	return &Service{Store: store, Dir: dir, LLM: llm, Know: know, Log: log, Now: time.Now,
		ConvLock:   kitredis.NewMemoryLocker(),
		SteerQueue: kitredis.NewMemoryQueue(kitredis.QueueConfig{}),
		CancelBus:  kitredis.NewMemoryCancelBus()}
}

type SubmitInput struct {
	TenantID        string
	EmployeeID      string
	IdempotencyKey  string
	ConversationKey string
	Text            string
	Source          string
	TraceID         string
	Principal       []byte
	Variables       map[string]string
	// PermissionMode 是本次生效模式（空=按 DSL 里创建者默认）。
	PermissionMode string
	// ChatType 是会话类型（p2p|group）：群聊检索走「木桶原则」。
	ChatType string
	// Internal 表示调用方持有服务间共享密钥（只有 control-plane 能这么做）。
	Internal bool
	// Attachments 是本次运行的附件引用（E1）。
	Attachments []Attachment
	// WorkspaceID 显式指定工作区（E2 本地挂载复用同一沙箱）。
	WorkspaceID string
	// GroupTeam 是 IM 群绑定的归属部门（群聊木桶作用域；空=回退提问人团队）。
	GroupTeam string
	// ModelRoute 是本次运行的模型覆盖（使用者临时换模型）；空 = 用 DSL 里的 route。
	ModelRoute string
	// VersionSelector 指定跑哪个版本（version_id；"draft" 或空按 Source 推导）。
	// 门禁用它分别跑 candidate 与 baseline（需要内部凭证）。
	VersionSelector string
	// TraceParent 是入站 W3C traceparent（空则新建 trace）。trace_id 落 rt.run，事件与
	// MQ 信封都带它 —— 这是「Go→Redis→Python trace 连续」的起点。
	TraceParent string
}

type runInputs struct {
	Text            string            `json:"text"`
	ConversationKey string            `json:"conversation_key"`
	Variables       map[string]string `json:"variables,omitempty"`
	// Attachments 是本次运行的附件（E1）：正文在对象存储，只有引用。
	Attachments []Attachment `json:"attachments,omitempty"`
	// WorkspaceID 显式指定工作区（E2 Web 本地挂载复用同一沙箱）。
	WorkspaceID string `json:"workspace_id,omitempty"`
	// GroupTeam 是 IM 群绑定的归属部门（群聊木桶作用域）。空 = 未绑定。
	GroupTeam string `json:"group_team,omitempty"`
	// ModelRoute 是使用者本次临时换的模型（控制台试跑）；空 = 用 DSL 里的 route。
	ModelRoute string `json:"model_route,omitempty"`
}

// Attachment 是一个已落对象存储的附件引用。
type Attachment struct {
	ObjectKey   string `json:"object_key"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type,omitempty"`
	SizeBytes   int64  `json:"size_bytes,omitempty"`
	SHA256      string `json:"sha256,omitempty"`
}

type SubmitOutput struct {
	RunID       string
	Disposition string // ACCEPTED | DUPLICATE | REJECTED_POLICY
	Message     string
}

// SubmitTurn 只做受理：落库 + 异步执行，不等待结果（契约 §3.1）。
func (s *Service) SubmitTurn(ctx context.Context, in SubmitInput) (SubmitOutput, error) {
	if in.IdempotencyKey == "" {
		return SubmitOutput{}, fmt.Errorf("idempotency_key 必填")
	}
	if in.TenantID == "" || in.EmployeeID == "" {
		return SubmitOutput{Disposition: "REJECTED_POLICY", Message: "缺少 tenant 或 employee"}, nil
	}
	// 控制台草稿试跑用 "draft" 哨兵取未发布快照；生产 IM 渠道仍取已上线版本。
	// 只有持服务间共享密钥的调用方（control-plane）才能自称 console_draft，
	// 否则任何能连 9083 的进程都能跑未发布 DSL 绕过上线门禁。
	versionSelector := ""
	if in.Source == "console_draft" && !in.Internal {
		return SubmitOutput{Disposition: "REJECTED_POLICY", Message: "console_draft 需要内部调用凭证"}, nil
	}
	if in.Source == "console_draft" {
		versionSelector = "draft"
	}
	// 显式版本：强发布门禁要分别跑 candidate 与 baseline 两个版本。
	// 只有持服务间共享密钥的调用方（control-plane）能指定，否则等于绕过上线门禁跑任意版本。
	if in.VersionSelector != "" && in.VersionSelector != "draft" {
		if !in.Internal {
			return SubmitOutput{Disposition: "REJECTED_POLICY", Message: "指定版本运行需要内部调用凭证"}, nil
		}
		versionSelector = in.VersionSelector
	}
	snap, err := s.Dir.GetVersion(ctx, in.EmployeeID, versionSelector)
	if err != nil {
		return SubmitOutput{Disposition: "REJECTED_POLICY", Message: "员工没有已上线版本：" + err.Error()}, nil
	}
	inputs, _ := json.Marshal(runInputs{
		Text: in.Text, ConversationKey: in.ConversationKey, Variables: in.Variables, ModelRoute: in.ModelRoute,
		Attachments: in.Attachments, WorkspaceID: in.WorkspaceID,
		GroupTeam: in.GroupTeam,
	})
	budget := []byte(`{}`)
	if spec, err := dsl.ParseAgentSpec(snap.DSL); err == nil {
		if b, err := json.Marshal(spec.Guardrails.Budget); err == nil {
			budget = b
		}
	}
	if in.Principal == nil {
		in.Principal = []byte(`{}`)
	}
	env := "prod"
	if in.Source == "console_draft" {
		env = "draft"
	}
	run := &domain.Run{
		ID: idgen.New(), TenantID: in.TenantID, EmployeeID: in.EmployeeID,
		EmployeeVersionID: snap.VersionID, DSLHash: snap.DSLHash,
		Source: in.Source, Status: domain.Queued, IdempotencyKey: in.IdempotencyKey,
		Inputs: inputs, Principal: in.Principal, Budget: budget,
		PermissionMode: in.PermissionMode, Env: env, AgentOwner: snap.OwnerID,
		ChatType: pick(in.ChatType, "p2p"), GroupTeam: in.GroupTeam, WorkspaceID: in.WorkspaceID,
		TraceID: otelkit.ResolveTrace(in.TraceParent).TraceID,
	}
	existing, created, err := s.Store.CreateRun(ctx, run)
	if err != nil {
		return SubmitOutput{}, err
	}
	if !created {
		return SubmitOutput{RunID: existing.ID, Disposition: "DUPLICATE", Message: "同一请求已受理"}, nil
	}
	go s.execute(context.WithoutCancel(ctx), run.ID)
	return SubmitOutput{RunID: run.ID, Disposition: "ACCEPTED", Message: "已受理"}, nil
}

// execute 同步执行一次图运行；暂停/终态各自落库。
func (s *Service) execute(ctx context.Context, runID string) {
	run, err := s.Store.GetRun(ctx, runID)
	if err != nil {
		s.Log.Error("execute load run", "run", runID, "err", err)
		return
	}
	if domain.Terminal(run.Status) {
		return
	}
	// 同一会话的 turn 串行执行：拿不到租约就不开跑，避免两条消息交叉写事件与卡片。
	// ponytail: 租约只管 execute；审批恢复/崩溃接管（resume/takeOver）不抢锁，与新消息可能并行，
	// 若出现恢复期间的卡片交叉，再把租约下沉到 startRun/continueFrom。
	var inputs runInputs
	_ = json.Unmarshal(run.Inputs, &inputs)
	if key := inputs.ConversationKey; key != "" && s.ConvLock != nil {
		release, err := s.ConvLock.Acquire(ctx, "sb:lease:conv:"+key, 10*time.Second)
		if err != nil {
			s.Log.Warn("conversation lease not acquired", "run", runID, "err", err)
			return
		}
		defer release()
	}
	ver, ok, err := s.Store.UpdateStatus(ctx, runID, []domain.Status{domain.Queued}, domain.Running, run.Version)
	if err != nil {
		s.Log.Error("execute status", "run", runID, "err", err)
		return
	}
	if !ok {
		return
	}
	run.Version = ver
	runCtx, cancel := s.trackRun(ctx, runID)
	defer cancel()
	s.startRun(runCtx, run)
}

// trackRun 给一次执行/恢复挂上可取消的 ctx 并登记，返回的 cancel 同时负责清理。
// ponytail: 登记发生在状态 CAS 之后，理论上存在「已置 running 但还没登记就被 Cancel」的窗口
// —— 那个窗口里库状态已是 cancelled，execute 后续的 CAS（Queued→Running）会失败并退出，
// 所以不会留下"看着在跑其实已取消"的 run。
// 用 WithoutCancel 包一层：HTTP/gRPC 调用方断开不该让后台 run 半路停下，
// 只有显式 Cancel（或收尾时的 defer）才中断。
func (s *Service) trackRun(ctx context.Context, runID string) (context.Context, context.CancelFunc) {
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	s.cancels.Store(runID, cancel)
	return runCtx, func() {
		s.cancels.Delete(runID)
		cancel()
	}
}

func (s *Service) finishWithVersion(ctx context.Context, runID string, version int64, status string, outputs []byte, code, detail string) {
	ok, err := s.Store.Finish(ctx, runID, domain.Status(status), outputs, code, detail, version)
	if err != nil {
		s.Log.Error("finish run", "run", runID, "err", err)
	} else if !ok {
		s.Log.Warn("finish run skipped (version/status changed)", "run", runID)
	}
}

type ResumeInput struct {
	// Force=true 表示调用方已校验 approval.decide；false 时只允许发起人自己审批。
	Force          bool
	TenantID       string
	RunID          string
	TaskID         string
	Decision       string
	DecidedBy      string
	IdempotencyKey string
	DecidedByIM    bool
}

type ResumeOutput struct {
	Result string // RESUMED | DUPLICATE | CONFLICT | EXPIRED | NOT_ALLOWED
	Toast  string
	Run    *domain.Run
}

// ResumeRun 用条件更新防并发重复恢复（契约 §3.1）。
func (s *Service) Resume(ctx context.Context, in ResumeInput) (ResumeOutput, error) {
	run, err := s.Store.GetRun(ctx, in.RunID)
	if err != nil {
		return ResumeOutput{Result: "CONFLICT", Toast: "运行不存在"}, nil
	}
	// 非审批人（没有 approval.decide）只能批自己发起的 run（网站「使用与测试」里的内联确认）。
	if !in.Force && in.DecidedBy != "" {
		var pr struct {
			MemberID  string `json:"memberId"`
			MemberID2 string `json:"member_id"`
		}
		_ = json.Unmarshal(run.Principal, &pr)
		owner := pr.MemberID
		if owner == "" {
			owner = pr.MemberID2
		}
		if owner != "" && owner != in.DecidedBy {
			return ResumeOutput{Result: "DENIED", Toast: "只能审批自己发起的运行，或联系审批人处理"}, nil
		}
	}
	if in.TenantID != "" && run.TenantID != in.TenantID {
		return ResumeOutput{Result: "CONFLICT", Toast: "运行不存在"}, nil
	}
	p, err := s.Store.PendingByTask(ctx, in.RunID, in.TaskID)
	if err != nil {
		return ResumeOutput{}, err
	}
	// 超时已由 sweeper 收口：卡片按钮必须失效，明确告知 EXPIRED 而不是含糊的“已处理”。
	if p != nil && p.Status == "expired" {
		return ResumeOutput{Result: "EXPIRED", Toast: "审批已超时"}, nil
	}
	if run.Status != domain.Paused {
		return ResumeOutput{Result: "DUPLICATE", Toast: "该审批已处理"}, nil
	}
	if p == nil {
		return ResumeOutput{Result: "CONFLICT", Toast: "审批任务不存在"}, nil
	}
	if p.Status != "pending" {
		return ResumeOutput{Result: "DUPLICATE", Toast: "该审批已处理"}, nil
	}
	if dl, err := time.Parse(time.RFC3339, p.Deadline); err == nil && s.Now().After(dl) {
		// 人工点击先于 sweeper 到达：同样按超时策略推进，否则 run 会卡在 paused。
		if ok, err := s.Store.DecidePending(ctx, in.RunID, in.TaskID, "expired", "timeout", "", nil); err == nil && ok {
			if ver, ok, err := s.Store.UpdateStatus(ctx, in.RunID, []domain.Status{domain.Paused}, domain.Running, run.Version); err == nil && ok {
				run.Version = ver
				go s.resume(context.WithoutCancel(ctx), in.RunID, in.TaskID, "timeout")
			}
		}
		return ResumeOutput{Result: "EXPIRED", Toast: "审批已超时"}, nil
	}
	// 表单提交要先校验再落库：缺必填时**不消耗 pending**（用户补填后还能提）。
	// 先落库再校验的话，用户手滑一次整个 run 就废了（只能重跑，前面工具开销全丢）。
	if p.InteractionKind == "form_input" && in.Decision != "deny" {
		var schema dsl.FormSchema
		_ = json.Unmarshal(p.PayloadJSON, &schema)
		if _, err := dsl.ParseFormValues(&schema, in.Decision); err != nil {
			return ResumeOutput{Result: "INVALID_FORM", Toast: "表单校验未通过：" + err.Error() + "（请补填后重新提交）"}, nil
		}
	}
	status := "approved"
	if in.Decision == "deny" {
		status = "denied"
	}
	// 统一 HITL：追问/表单拿到的是「答复」而不是「批准」，状态必须可区分（控制台按它选文案）。
	if p.InteractionKind == "ask_user" || p.InteractionKind == "form_input" {
		status = "answered"
	}
	ok, err := s.Store.DecidePending(ctx, in.RunID, in.TaskID, status, in.Decision, in.DecidedBy, responseJSON(in.Decision))
	if err != nil {
		return ResumeOutput{}, err
	}
	if !ok {
		return ResumeOutput{Result: "DUPLICATE", Toast: "该审批已处理"}, nil
	}
	ver, ok, err := s.Store.UpdateStatus(ctx, in.RunID, []domain.Status{domain.Paused}, domain.Running, run.Version)
	if err != nil {
		return ResumeOutput{}, err
	}
	if !ok {
		return ResumeOutput{Result: "CONFLICT", Toast: "运行状态已变化，请刷新"}, nil
	}
	run.Version = ver
	go s.resume(context.WithoutCancel(ctx), in.RunID, in.TaskID, in.Decision)
	return ResumeOutput{Result: "RESUMED", Toast: "已恢复执行", Run: run}, nil
}

func (s *Service) resume(ctx context.Context, runID, taskID, decision string) {
	run, err := s.Store.GetRun(ctx, runID)
	if err != nil {
		return
	}
	// 恢复同样要抢会话租约：否则「人工批准」与「同会话新消息」会并行写同一张卡片/同一段记忆。
	var inputs runInputs
	_ = json.Unmarshal(run.Inputs, &inputs)
	if key := inputs.ConversationKey; key != "" && s.ConvLock != nil {
		release, err := s.ConvLock.Acquire(ctx, "sb:lease:conv:"+key, 10*time.Second)
		if err != nil {
			s.Log.Warn("conversation lease not acquired on resume", "run", runID, "err", err)
			return
		}
		defer release()
	}
	cp, err := s.Store.LatestCheckpoint(ctx, runID)
	if err != nil || cp == nil {
		s.finishWithVersion(ctx, runID, run.Version, "failed", nil, "SB-RUN-1006", "缺少 checkpoint，无法恢复")
		return
	}
	runCtx, cancel := s.trackRun(ctx, runID)
	defer cancel()
	s.resumeFromCheckpoint(runCtx, run, cp, taskID, decision)
}

// resumeFromCheckpoint 从快照原地续跑：state 就是 HarnessState 本体，没有兼容壳。
// 恢复只信快照（AGENTS §5.7）：绝不按 run 反查全部待办、绝不重跑已完成的工具。
func (s *Service) resumeFromCheckpoint(ctx context.Context, run *domain.Run, cp *domain.Checkpoint, taskID, decision string) {
	st, err := decodeHarnessState(cp.State)
	if err != nil {
		s.finishWithVersion(ctx, run.ID, run.Version, "failed", nil, "SB-RUN-1006", "checkpoint 损坏")
		return
	}
	spec, _, err := s.loadAgentSpec(ctx, run)
	if err != nil || spec == nil {
		s.finishWithVersion(ctx, run.ID, run.Version, "failed", nil, "SB-RUN-1005", "版本快照不可用")
		return
	}
	s.resumeAgentRun(ctx, run, spec, st, dsl.ResumeDecision{TaskID: taskID, Value: strings.TrimPrefix(decision, "answer:")})
}

// GetRun 返回运行 + 事件（控制台回放）。
// ConversationRuns / Conversations 是控制台会话历史的只读入口（纯转发，无业务规则）。
func (s *Service) ConversationRuns(ctx context.Context, tenantID, employeeID, convKey, memberID string, limit int) ([]domain.ConversationRun, error) {
	return s.Store.ConversationRuns(ctx, tenantID, employeeID, convKey, memberID, limit)
}

func (s *Service) Conversations(ctx context.Context, tenantID, employeeID, memberID string, limit int) ([]domain.ConversationBrief, error) {
	return s.Store.Conversations(ctx, tenantID, employeeID, memberID, limit)
}

func (s *Service) GetRun(ctx context.Context, runID string, fromSeq int64) (*domain.Run, []domain.Event, error) {
	run, err := s.Store.GetRun(ctx, runID)
	if err != nil {
		return nil, nil, err
	}
	evs, err := s.Store.ListEvents(ctx, runID, fromSeq)
	return run, evs, err
}

func (s *Service) PendingApprovals(ctx context.Context, tenantID, employeeID, status string) ([]domain.PendingApproval, error) {
	return s.Store.ListPending(ctx, tenantID, employeeID, status)
}

// Cancel 是唯一的取消入口：先条件更新状态（拿不到就是已终态/已被别人取消），
// 再把中断真正传给正在跑的那个循环，最后落一条 run.cancelled（IM 靠它收口卡片）。
func (s *Service) Cancel(ctx context.Context, runID, reason string) (bool, error) {
	run, err := s.Store.GetRun(ctx, runID)
	if err != nil {
		return false, err
	}
	_, ok, err := s.Store.UpdateStatus(ctx, runID, []domain.Status{domain.Queued, domain.Running, domain.Paused}, domain.Cancelled, run.Version)
	if err != nil || !ok {
		return ok, err
	}
	// 有活着的执行者 → 只负责中断，run.cancelled 由循环收口时发（避免重复投递两张取消卡）；
	// 排队中/挂起中 → 没有执行者，这里补发终态事件。
	// 广播给**所有**副本：请求打到 B、goroutine 跑在 A 时，本地 Map 是空的。
	// 本地有就直接取消（少一次往返），同时仍要广播（本地 Map 命中不代表别的副本没在跑）。
	if s.CancelBus != nil {
		if err := s.CancelBus.Publish(ctx, runID); err != nil {
			s.Log.Warn("cancel broadcast failed (local cancel still applied)", "run", runID, "err", err)
		}
	}
	if cancel, found := s.cancels.Load(runID); found {
		cancel.(context.CancelFunc)()
	} else {
		sink := newEventSink(s, run, run.TraceID, run.LastSeq)
		sink.emit("run.cancelled", map[string]any{"reason": pick(reason, "用户取消")})
	}
	s.Log.Info("run cancelled", "run", runID, "reason", reason)
	return true, nil
}

// RunCancelSubscriber 在后台订阅取消广播，收到即中断本进程持有的 goroutine。
//
// 返回的 stop 会同时退出订阅 goroutine（Kit 的 Subscribe 在 ctx 结束时注销回调，
// 否则闭包会一直被 bus 持有 —— 重启/测试里就是泄漏）。
func (s *Service) RunCancelSubscriber(ctx context.Context) func() {
	if s.CancelBus == nil {
		return func() {}
	}
	subCtx, stop := context.WithCancel(ctx)
	go s.CancelBus.Subscribe(subCtx, func(runID string) {
		if cancel, found := s.cancels.Load(runID); found {
			cancel.(context.CancelFunc)()
			s.Log.Info("run cancelled by remote replica", "run", runID)
		}
	})
	return stop
}
