package app

import (
	"context"
	"log/slog"
	"time"

	"staffbot/kit/mq"
	"staffbot/services/runtime/domain"
	"staffbot/services/runtime/ports"
)

// Relay 是事务性发件箱的投递协程（契约 §6.1）。
// 事件先与状态同事务落库，再由 Relay 按写入顺序投递（Redis Streams）；失败只累计 attempts，不丢事件。
// ponytail: 单协程顺序投递，吞吐上限约 500 msg/s；obs 需要独立消费者时再分片。
type Relay struct {
	Store ports.Store
	Pub   mq.Publisher
	Log   *slog.Logger
	wake  chan struct{}
}

// NewRelay 建投递器；Pub 为 nil 时 Relay 不启动（outbox 仅落库，MQ 恢复后补发）。
func NewRelay(store ports.Store, pub mq.Publisher, log *slog.Logger) *Relay {
	if log == nil {
		log = slog.Default()
	}
	return &Relay{Store: store, Pub: pub, Log: log, wake: make(chan struct{}, 1)}
}

// Wake 在事务提交后立即触发一次投递（延迟目标 < 20ms）。
func (r *Relay) Wake() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// Run 阻塞直到 ctx 结束；500ms 兜底轮询 + 提交即唤醒。
func (r *Relay) Run(ctx context.Context) {
	if r.Pub == nil {
		r.Log.Warn("mq disabled: outbox will accumulate until nameservers configured")
		return
	}
	t := time.NewTicker(500 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-r.wake:
		case <-t.C:
		}
		r.Flush(ctx, 50)
	}
}

// Flush 投递一批未发布事件；返回成功条数（测试与运维手动补发共用）。
func (r *Relay) Flush(ctx context.Context, limit int) int {
	rows, err := r.Store.UnpublishedOutbox(ctx, limit)
	if err != nil {
		r.Log.Error("outbox query", "err", err)
		return 0
	}
	sent := 0
	// 队头阻塞是有意的：outbox 按写入顺序投递，失败就停在这一条。
	// 跳过它去投后面的 seq 会让同一 run 的事件乱序（消费端 Coalescer 按 seq 丢弃 → 文本丢失）。
	for _, row := range rows {
		if err := r.Pub.Publish(ctx, mq.Message{
			Topic: row.Topic, Tag: row.Tag, Key: row.ShardingKey, Payload: row.Payload,
		}); err != nil {
			r.Log.Warn("outbox publish failed (head-of-line, later events wait)", "id", row.ID, "tag", row.Tag, "attempt", row.Attempts+1, "err", err)
			_ = r.Store.MarkOutboxFailed(ctx, row.ID, err.Error())
			break
		}
		if err := r.Store.MarkOutboxPublished(ctx, row.ID); err != nil {
			// 已投递但标记失败：整批停下等下一轮重投（重复由 (run_id,seq) 去重吸收），
			// 继续往下投会把这条永久留在队头制造乱序。
			r.Log.Error("outbox mark published (stop this batch)", "id", row.ID, "err", err)
			break
		}
		sent++
	}
	return sent
}

// StartReclaimer 启动崩溃补偿：周期扫描超时的 queued/running 并接管（契约 §3.4）。
func (s *Service) StartReclaimer(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 10 * time.Second
	}
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.ReclaimOnce(ctx)
			}
		}
	}()
}

// ReclaimOnce 执行一轮补偿（导出供测试与运维手动触发）。
func (s *Service) ReclaimOnce(ctx context.Context) {
	runs, err := s.Store.StaleRuns(ctx, 30*time.Second, 20)
	if err != nil {
		s.Log.Error("reclaimer scan", "err", err)
		return
	}
	for i := range runs {
		r := runs[i]
		switch r.Status {
		case domain.Queued:
			go s.execute(context.WithoutCancel(ctx), r.ID)
		case domain.Running:
			go s.takeOver(context.WithoutCancel(ctx), &r)
		}
	}
}

// takeOver 用两次 CAS 抢到执行权（running → resumable → running），避免多副本重复执行。
func (s *Service) takeOver(ctx context.Context, stale *domain.Run) {
	ver, ok, err := s.Store.UpdateStatus(ctx, stale.ID, []domain.Status{domain.Running}, domain.Resumable, stale.Version)
	if err != nil || !ok {
		return
	}
	ver, ok, err = s.Store.UpdateStatus(ctx, stale.ID, []domain.Status{domain.Resumable}, domain.Running, ver)
	if err != nil || !ok {
		return
	}
	run, err := s.Store.GetRun(ctx, stale.ID)
	if err != nil || domain.Terminal(run.Status) {
		return
	}
	run.Version = ver
	cp, err := s.Store.LatestCheckpoint(ctx, run.ID)
	if err != nil || cp == nil {
		s.Log.Warn("reclaim without checkpoint, restart from entry", "run", run.ID)
		s.startRun(ctx, run)
		return
	}
	if _, err := decodeHarnessState(cp.State); err != nil {
		s.finishWithVersion(ctx, run.ID, run.Version, "failed", nil, "SB-RUN-1006", "checkpoint 损坏")
		return
	}
	s.Log.Info("reclaimed stale run", "run", run.ID, "seq", cp.Seq)
	s.resumeFromCheckpoint(ctx, run, cp, "", "")
}

// startRun 从入口开跑（无 checkpoint 的补偿 / 首次执行）：只有一个执行内核（Agent Harness）。
func (s *Service) startRun(ctx context.Context, run *domain.Run) {
	spec, _, err := s.loadAgentSpec(ctx, run)
	if err != nil || spec == nil {
		s.finishWithVersion(ctx, run.ID, run.Version, "failed", nil, "SB-RUN-1005", "员工版本快照不可用")
		return
	}
	s.startAgentRun(ctx, run, spec)
}

// StartApprovalSweeper 每 30s 扫描超期审批待办，并按节点 on_timeout 策略自动推进（W2.3）。
// 判定与推进都走条件更新：多副本同时扫到同一条待办时只有一个能成功。
func (s *Service) StartApprovalSweeper(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 30 * time.Second
	}
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.SweepExpiredApprovalsOnce(ctx)
			}
		}
	}()
}

// SweepExpiredApprovalsOnce 执行一轮超时清扫，返回真正推进的条数（导出供测试与运维手动触发）。
func (s *Service) SweepExpiredApprovalsOnce(ctx context.Context) int {
	list, err := s.Store.ExpiredPending(ctx, s.Now(), 20)
	if err != nil {
		s.Log.Error("sweep expired approvals", "err", err)
		return 0
	}
	swept := 0
	for _, p := range list {
		run, err := s.Store.GetRun(ctx, p.RunID)
		if err != nil {
			continue
		}
		if run.Status != domain.Paused {
			continue
		}
		ok, err := s.Store.DecidePending(ctx, p.RunID, p.TaskID, "expired", "timeout", "system:sweeper", nil)
		if err != nil || !ok {
			continue
		}
		ver, ok, err := s.Store.UpdateStatus(ctx, p.RunID, []domain.Status{domain.Paused}, domain.Running, run.Version)
		if err != nil || !ok {
			continue
		}
		run.Version = ver
		s.Log.Info("approval expired", "run", p.RunID, "task", p.TaskID, "node", p.NodeID)
		s.resume(ctx, p.RunID, p.TaskID, "timeout")
		swept++
	}
	return swept
}
