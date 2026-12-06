// 定时任务：存储 + 每 tick 扫描到期任务并调 runtime SubmitTurn。
// 参考 Dify trigger_schedule：cron 纯函数在 contracts/dsl，本服务只做 IO 与轮询。
package triggersvc

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"staffbot/contracts/dsl"
)

// Schedule 是一条定时任务。
type Schedule struct {
	ID         string `json:"id"`
	TenantID   string `json:"tenant_id"`
	EmployeeID string `json:"employee_id,omitempty"`
	VersionID  string `json:"version_id,omitempty"`
	Mode       string `json:"mode"`
	Cron       string `json:"cron"`
	Timezone   string `json:"timezone"`
	Prompt     string `json:"prompt"`
	Status     string `json:"status"`
	RetryCount int    `json:"retry_count"`
	Missed     int    `json:"missed_count"`
	NextRunAt  string `json:"next_run_at"`
	LastRunAt  string `json:"last_run_at,omitempty"`
	LastError  string `json:"last_error,omitempty"`
	LastRunID  string `json:"last_run_id,omitempty"`
	CreatedBy  string `json:"created_by,omitempty"`
	Title      string `json:"title,omitempty"`
	Visibility string `json:"visibility"` // private | public
	ClonedFrom string `json:"cloned_from,omitempty"`
	CreatedAt  string `json:"created_at"`
}

// Store 是 trg.schedule 的仓储（本服务独占该 schema）。
type Store struct{ Pool *pgxpool.Pool }

const cols = `SELECT id,tenant_id,COALESCE(employee_id::text,''),version_id,mode,cron,timezone,prompt,status,
retry_count,missed_count,
next_run_at,COALESCE(last_run_at,to_timestamp(0)),last_error,last_run_id,
COALESCE(created_by::text,''),title,visibility,COALESCE(cloned_from::text,''),created_at
FROM trg.schedule`

func scan(row pgx.Row) (*Schedule, error) {
	var s Schedule
	var next, last, created time.Time
	var verID *string
	err := row.Scan(&s.ID, &s.TenantID, &s.EmployeeID, &verID, &s.Mode, &s.Cron, &s.Timezone,
		&s.Prompt, &s.Status, &s.RetryCount, &s.Missed, &next, &last, &s.LastError, &s.LastRunID, &s.CreatedBy,
		&s.Title, &s.Visibility, &s.ClonedFrom, &created,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, pgx.ErrNoRows
	}
	if err != nil {
		return nil, err
	}
	if verID != nil {
		s.VersionID = *verID
	}
	s.NextRunAt = next.UTC().Format(time.RFC3339)
	if !last.IsZero() && last.Unix() > 0 {
		s.LastRunAt = last.UTC().Format(time.RFC3339)
	}
	s.CreatedAt = created.UTC().Format(time.RFC3339)
	return &s, nil
}

func (st *Store) List(ctx context.Context, tenantID, employeeID string) ([]Schedule, error) {
	q := cols + ` WHERE tenant_id=$1`
	args := []any{tenantID}
	if employeeID != "" {
		q += ` AND employee_id=$2`
		args = append(args, employeeID)
	}
	rows, err := st.Pool.Query(ctx, q+` ORDER BY created_at`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Schedule{}
	for rows.Next() {
		s, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *s)
	}
	return out, rows.Err()
}

func (st *Store) Get(ctx context.Context, tenantID, id string) (*Schedule, error) {
	return scan(st.Pool.QueryRow(ctx, cols+` WHERE tenant_id=$1 AND id=$2`, tenantID, id))
}

func (st *Store) Upsert(ctx context.Context, s *Schedule) error {
	next, err := time.Parse(time.RFC3339, s.NextRunAt)
	if err != nil {
		return err
	}
	_, err = st.Pool.Exec(ctx, `INSERT INTO trg.schedule
(id,tenant_id,employee_id,version_id,mode,cron,timezone,prompt,status,next_run_at,created_by,title,visibility,cloned_from)
VALUES ($1,$2,NULLIF($3,'')::uuid,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,NULLIF($14,'')::uuid)
ON CONFLICT (id) DO UPDATE SET
  version_id=EXCLUDED.version_id, mode=EXCLUDED.mode, cron=EXCLUDED.cron, timezone=EXCLUDED.timezone,
  prompt=EXCLUDED.prompt, status=EXCLUDED.status, next_run_at=EXCLUDED.next_run_at,
  title=EXCLUDED.title, visibility=EXCLUDED.visibility, updated_at=now()`,
		s.ID, s.TenantID, s.EmployeeID, nullify(s.VersionID), s.Mode, s.Cron, s.Timezone, s.Prompt, s.Status, next,
		nullify(s.CreatedBy), s.Title, s.Visibility, s.ClonedFrom)
	return err
}

// Due 取到期的启用任务（最多 limit 条）。
func (st *Store) Due(ctx context.Context, now time.Time, limit int) ([]Schedule, error) {
	rows, err := st.Pool.Query(ctx, cols+` WHERE status='enabled' AND next_run_at <= $1 ORDER BY next_run_at LIMIT $2`, now, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Schedule{}
	for rows.Next() {
		s, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *s)
	}
	return out, rows.Err()
}

// MarkRun 记录一次成功触发：清空错误与重试计数，推进下一次时间。
func (st *Store) MarkRun(ctx context.Context, id, nextRunAt, runID string, missed int) error {
	next, _ := time.Parse(time.RFC3339, nextRunAt)
	_, err := st.Pool.Exec(ctx, `UPDATE trg.schedule SET last_run_at=now(), last_run_id=$2, last_error='',
retry_count=0, missed_count=$3, next_run_at=$4, updated_at=now() WHERE id=$1`, id, runID, missed, next)
	return err
}

// MarkRetry 记录一次失败触发：**保持 enabled**，写入退避后的下一次时间与重试计数。
// 只有重试耗尽（retryCount 归零）才回到正常 cron 节奏，任务不会被一次失败永久停掉。
func (st *Store) MarkRetry(ctx context.Context, id, nextRunAt, errMsg string, retryCount, missed int) error {
	next, _ := time.Parse(time.RFC3339, nextRunAt)
	// 不把 status 强行改回 enabled：用户在本次重试窗口里停用了任务，不该被失败补偿悄悄打开。
	_, err := st.Pool.Exec(ctx, `UPDATE trg.schedule SET last_run_at=now(), last_error=$2,
retry_count=$3, missed_count=$4, next_run_at=$5, updated_at=now()
WHERE id=$1 AND status='enabled'`,
		id, errMsg, retryCount, missed, next)
	return err
}

func (st *Store) SetStatus(ctx context.Context, tenantID, id, status string) error {
	tag, err := st.Pool.Exec(ctx, `UPDATE trg.schedule SET status=$3, updated_at=now() WHERE tenant_id=$1 AND id=$2`, tenantID, id, status)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return nil
}

func (st *Store) Delete(ctx context.Context, tenantID, id string) error {
	tag, err := st.Pool.Exec(ctx, `DELETE FROM trg.schedule WHERE tenant_id=$1 AND id=$2`, tenantID, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return nil
}

// loggerOf 是 trigger-svc 唯一的日志兜底（Scheduler 与 Service 共用，避免两份同样的三行）。
func loggerOf(l *slog.Logger) *slog.Logger {
	if l != nil {
		return l
	}
	return slog.Default()
}

// LockKey 是调度器的主从选举锁（PG 会话级 advisory lock）。
// 多副本同时启动时只有一个拿到锁并执行 tick，其余跳过本轮（下一 tick 再抢）。
const LockKey int64 = 0x53425452_0001 // "SBTR" + 0x0001，稳定值，换值会双跑

// WithLock 在一条独占连接上持有 advisory lock 执行 fn：
// 拿到 → 执行并返回 true；被其它副本持有 → 直接返回 false（本轮跳过，不打日志噪音）。
func (st *Store) WithLock(ctx context.Context, key int64, fn func(context.Context) error) (bool, error) {
	conn, err := st.Pool.Acquire(ctx)
	if err != nil {
		return false, err
	}
	defer conn.Release()
	var got bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, key).Scan(&got); err != nil {
		return false, err
	}
	if !got {
		return false, nil
	}
	defer func() {
		_, _ = conn.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock($1)`, key)
	}()
	return true, fn(ctx)
}

func nullify(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// RunFunc 是执行一次定时任务的钩子（生产实现调 runtime SubmitTurn）。
// occurrence 是本次触发对应的计划时刻，用于生成幂等键（补跑时不互相顶掉）。
type RunFunc func(ctx context.Context, s Schedule, occurrence time.Time) (runID string, err error)

// Scheduler 每分钟扫一次到期任务；同一时刻最多 8 个并发（超过留到下一 tick）。
type Scheduler struct {
	Store *Store
	Run   RunFunc
	Log   *slog.Logger
	Now   func() time.Time
	Tick  time.Duration
	// MaxCatchup 是单次 tick 最多补跑几次错过的触发（默认 1，其余记 missed_count）。
	MaxCatchup int
	// MaxRetries 是失败后最多重试几次（默认 3），退避 base*2^n、上限 RetryCap。
	MaxRetries int
	RetryBase  time.Duration
	RetryCap   time.Duration

	mu sync.Mutex
}

// Start 阻塞运行直到 ctx 取消。
func (s *Scheduler) Start(ctx context.Context) {
	tick := s.Tick
	if tick <= 0 {
		tick = time.Minute
	}
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		s.RunOnce(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// RunOnce 是单次扫描（可单测，不依赖真实时钟）。
// 先抢 advisory lock：多副本只有 master 执行，其余副本本轮跳过（幂等、无重复触发）。
func (s *Scheduler) RunOnce(ctx context.Context) {
	if s.Store == nil || s.Run == nil {
		return
	}
	got, err := s.Store.WithLock(ctx, LockKey, func(ctx context.Context) error {
		s.runOnceLocked(ctx)
		return nil
	})
	if err != nil {
		loggerOf(s.Log).Error("scheduler lock", "err", err)
		return
	}
	if !got {
		return // 另一个副本是 master
	}
}

// runOnceLocked 是拿到调度锁后的一次扫描。
//
// 一次 tick 对每个到期任务做三件事：
//  1. 错过补偿：取 (next_run_at, now] 内的触发时刻，最多跑 MaxCatchup 次，其余记为 missed；
//  2. 执行：每次用「任务 ID + 该次触发时刻」做幂等键，补跑不会互相顶掉；
//  3. 结果：成功 → 推进到下一次正常触发并清空 retry；失败 → 指数退避重试（不把任务置 failed）。
func (s *Scheduler) runOnceLocked(ctx context.Context) {
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	due, err := s.Store.Due(ctx, now().UTC(), 8)
	if err != nil {
		loggerOf(s.Log).Error("scan due schedules", "err", err)
		return
	}
	loggerOf(s.Log).Info("scheduler tick", "due", len(due), "catchup", s.maxCatchup(), "max_retries", s.maxRetries())
	for _, sch := range due {
		s.runOne(ctx, sch, now().UTC())
	}
}

func (s *Scheduler) runOne(ctx context.Context, sch Schedule, now time.Time) {
	last, perr := time.Parse(time.RFC3339, sch.NextRunAt)
	if perr != nil {
		last = now
	}
	want := s.maxCatchup()
	// next_run_at 本身就是「该执行的那一次」，必须算进候选：
	// 若只从 next_run_at 之后找，正常运行（落后 1 分钟）会得到空列表 → 这次触发被静默吞掉。
	times := make([]time.Time, 0, want)
	if !last.After(now) {
		times = append(times, last.UTC())
	}
	more, truncated, err := dsl.Occurrences(sch.Cron, sch.Timezone, last, now, want+1)
	if err != nil {
		// cron 坏了：只记错，别把任务永久停掉（改表达式后能自愈）。
		_ = s.Store.MarkRetry(ctx, sch.ID, now.Add(s.backoff(1)).Format(time.RFC3339),
			"cron 不合法："+err.Error(), sch.RetryCount+1, 0)
		loggerOf(s.Log).Error("schedule cron invalid", "schedule", sch.ID, "cron", sch.Cron, "err", err)
		return
	}
	times = append(times, more...)
	missed := 0
	if len(times) > want {
		missed = len(times) - want
		times = times[:want]
	}
	if truncated {
		missed++
	}

	loggerOf(s.Log).Info("schedule due", "schedule", sch.ID, "candidates", len(times), "missed", missed,
		"next_run_at", sch.NextRunAt, "now", now.Format(time.RFC3339))
	base := now
	var lastRunID string
	var runErr error
	for _, occ := range times {
		lastRunID, runErr = s.Run(ctx, sch, occ)
		if runErr != nil {
			break
		}
		base = occ
	}

	next := s.nextAfter(sch, base, now)
	if runErr != nil {
		retry := sch.RetryCount + 1
		if retry > s.maxRetries() {
			// 重试耗尽：回到正常节奏，错误留档，等下一次正常触发。
			if err := s.Store.MarkRetry(ctx, sch.ID, next.Format(time.RFC3339),
				runErr.Error()+"（重试耗尽）", 0, missed); err != nil {
				loggerOf(s.Log).Error("mark schedule retry-exhausted", "schedule", sch.ID, "err", err)
			}
			loggerOf(s.Log).Warn("schedule retries exhausted", "schedule", sch.ID, "retries", retry-1, "err", runErr)
			return
		}
		if err := s.Store.MarkRetry(ctx, sch.ID, now.Add(s.backoff(retry)).Format(time.RFC3339),
			runErr.Error(), retry, missed); err != nil {
			loggerOf(s.Log).Error("mark schedule retry", "schedule", sch.ID, "err", err)
		}
		// 失败也要留痕（用户看到「没跑」时能查到失败原因）。
		if err := s.Store.LogTrigger(ctx, &TriggerLog{
			TenantID: sch.TenantID, SourceKind: "schedule", SourceID: sch.ID,
			EmployeeID: sch.EmployeeID, Status: "failed", Reason: runErr.Error(),
		}); err != nil {
			loggerOf(s.Log).Error("log schedule failure", "schedule", sch.ID, "err", err)
		}
		loggerOf(s.Log).Warn("schedule run failed, retrying", "schedule", sch.ID, "retry", retry, "err", runErr)
		return
	}
	if err := s.Store.MarkRun(ctx, sch.ID, next.Format(time.RFC3339), lastRunID, missed); err != nil {
		loggerOf(s.Log).Error("mark schedule run", "schedule", sch.ID, "err", err)
	}
	// 每次定时触发都要落一条日志：否则「今天没跑」与「跑了但没记」无法区分。
	if err := s.Store.LogTrigger(ctx, &TriggerLog{
		TenantID: sch.TenantID, SourceKind: "schedule", SourceID: sch.ID,
		EmployeeID: sch.EmployeeID, Status: "triggered", RunID: lastRunID,
	}); err != nil {
		loggerOf(s.Log).Error("log schedule trigger", "schedule", sch.ID, "err", err)
	}
	if missed > 0 {
		loggerOf(s.Log).Warn("schedule missed occurrences skipped", "schedule", sch.ID, "missed", missed, "max_catchup", want)
	}
}

// nextAfter 决定下一次触发：以最后一次实际执行时刻为基准，避免持续漂移。
// base 早于 now（补跑/正常落后）时从 now 起算，否则从 base 起算。
func (s *Scheduler) nextAfter(sch Schedule, base, now time.Time) time.Time {
	from := base
	if !base.After(now) {
		from = now
	}
	next, err := dsl.NextRunAt(sch.Cron, from.Format(time.RFC3339), sch.Timezone)
	if err != nil || next.IsZero() {
		// cron 下一次算不出来：用重试基准（默认 1 分钟）兜底，不把任务卡死。
		if s.RetryBase > 0 {
			return now.Add(s.RetryBase)
		}
		return now.Add(time.Minute)
	}
	return next
}

func (s *Scheduler) maxCatchup() int {
	if s.MaxCatchup <= 0 {
		return 1
	}
	return s.MaxCatchup
}

func (s *Scheduler) maxRetries() int {
	if s.MaxRetries <= 0 {
		return 3
	}
	return s.MaxRetries
}

// backoff 是指数退避：base * 2^(retry-1)，上限 cap。
// ponytail: 进程内计算、不落库随机抖动；多副本靠 RunOnce 的 advisory lock 串行。
func (s *Scheduler) backoff(retry int) time.Duration {
	base := s.RetryBase
	if base <= 0 {
		base = time.Minute
	}
	capDur := s.RetryCap
	if capDur <= 0 {
		capDur = 30 * time.Minute
	}
	d := base
	for i := 1; i < retry && d < capDur; i++ {
		d *= 2
	}
	if d > capDur {
		return capDur
	}
	return d
}

// ListScoped 按可见性取列表：mine=我创建的；public=全租户公开的（广场）。
func (st *Store) ListScoped(ctx context.Context, tenantID, memberID, scope string) ([]Schedule, error) {
	q := cols + ` WHERE tenant_id=$1`
	args := []any{tenantID}
	if scope == "public" {
		q += ` AND visibility='public' AND status='enabled'`
	} else {
		q += ` AND created_by=$2`
		args = append(args, memberID)
	}
	rows, err := st.Pool.Query(ctx, q+` ORDER BY created_at DESC LIMIT 200`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Schedule{}
	for rows.Next() {
		sc, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *sc)
	}
	return out, rows.Err()
}

// Clone 把一条（本人或公开的）任务复制到目标 Agent：cron/时区/prompt 复制，归属与审计跟接收者走。
func (st *Store) Clone(ctx context.Context, tenantID, memberID, sourceID, employeeID, newID string, nextRun time.Time) (*Schedule, error) {
	src, err := st.Get(ctx, tenantID, sourceID)
	if err != nil {
		return nil, err
	}
	if src.Visibility != "public" && src.CreatedBy != memberID {
		return nil, pgx.ErrNoRows
	}
	title := src.Title
	if title != "" {
		title += "（副本）"
	}
	cp := &Schedule{ID: newID, TenantID: tenantID, EmployeeID: employeeID, Mode: src.Mode,
		Cron: src.Cron, Timezone: src.Timezone, Prompt: src.Prompt, Status: "enabled",
		NextRunAt: nextRun.Format(time.RFC3339), CreatedBy: memberID, Title: title,
		Visibility: "private", ClonedFrom: src.ID}
	if err := st.Upsert(ctx, cp); err != nil {
		return nil, err
	}
	return st.Get(ctx, tenantID, newID)
}

// SetVisibility 只允许创建者改自己的任务（tenant + created_by 双条件）。
func (st *Store) SetVisibility(ctx context.Context, tenantID, memberID, id, visibility string) error {
	tag, err := st.Pool.Exec(ctx, `UPDATE trg.schedule SET visibility=$4, updated_at=now()
WHERE tenant_id=$1 AND id=$2 AND created_by=$3`, tenantID, id, memberID, visibility)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return nil
}
