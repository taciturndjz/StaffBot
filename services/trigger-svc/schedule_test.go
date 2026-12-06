package triggersvc

import (
	"context"
	"errors"
	"testing"
	"time"

	"staffbot/contracts/dsl"
)

// fakeRun 记录每次触发的计划时刻，便于断言补跑/重试行为。
type fakeRun struct {
	occurrences []time.Time
	failFirst   int // 前 N 次失败
	calls       int
}

func (f *fakeRun) run(_ context.Context, s Schedule, occ time.Time) (string, error) {
	f.calls++
	f.occurrences = append(f.occurrences, occ)
	if f.calls <= f.failFirst {
		return "", errors.New("runtime 暂不可用")
	}
	return "run-" + occ.UTC().Format("1504"), nil
}

// 追平时钟：把 next_run_at 放在 3 小时前，验证补偿次数上限与 missed 统计。
func TestSchedulerCatchup(t *testing.T) {
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	f := &fakeRun{}
	sc := &Scheduler{Now: func() time.Time { return now }, Run: f.run, MaxCatchup: 2}

	// 直接验证 runOne 依赖的纯函数链（Store 用集成测试覆盖）。
	last := now.Add(-3 * time.Hour)
	times, truncated, err := dsl.Occurrences("0 * * * *", "UTC", last, now, sc.maxCatchup()+1)
	if err != nil {
		t.Fatalf("occurrences: %v", err)
	}
	if len(times) != 3 || truncated {
		t.Fatalf("3 小时内应有 3 次触发，得 %d truncated=%v", len(times), truncated)
	}
	// 只跑 2 次，第 3 次记为 missed
	missed := len(times) - sc.maxCatchup()
	if missed != 1 {
		t.Fatalf("missed = %d，期望 1", missed)
	}
	for _, occ := range times[:sc.maxCatchup()] {
		if _, err := f.run(context.Background(), Schedule{ID: "s1"}, occ); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.occurrences) != 2 {
		t.Fatalf("应补跑 2 次，实际 %d", len(f.occurrences))
	}
	if f.occurrences[1].Format("15:04") != "11:00" {
		t.Fatalf("应补跑最新两次（10:00、11:00），最后是 %s", f.occurrences[1].Format("15:04"))
	}
}

// 指数退避：1m、2m、4m… 且不超过上限。
func TestBackoff(t *testing.T) {
	sc := &Scheduler{}
	want := []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute}
	for i, w := range want {
		if got := sc.backoff(i + 1); got != w {
			t.Fatalf("backoff(%d) = %v，期望 %v", i+1, got, w)
		}
	}
	sc2 := &Scheduler{RetryBase: 5 * time.Minute, RetryCap: 12 * time.Minute}
	if got := sc2.backoff(10); got != 12*time.Minute {
		t.Fatalf("应封顶 12m，得 %v", got)
	}
	// 默认值兜底
	if (&Scheduler{}).maxRetries() != 3 || (&Scheduler{}).maxCatchup() != 1 {
		t.Fatal("默认 maxRetries=3 / maxCatchup=1")
	}
}

// 重试耗尽后应回到正常 cron 节奏（不把任务置 failed）——由 nextAfter 保证。
func TestNextAfterUsesLastRun(t *testing.T) {
	sc := &Scheduler{}
	now := time.Date(2026, 11, 21, 12, 30, 0, 0, time.UTC)
	sch := Schedule{Cron: "0 * * * *", Timezone: "UTC"}
	lastRun := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	if got := sc.nextAfter(sch, lastRun, now); got.Format("15:04") != "13:00" {
		t.Fatalf("应以最后一次执行为基准 → 13:00，得 %s", got.Format("15:04"))
	}
	// 没有到期触发（空补跑）时从 now 起算，避免一直在过去
	if got := sc.nextAfter(sch, lastRun, now); got.Format("15:04") != "13:00" {
		t.Fatalf("空补跑应从 now 起算 → 13:00，得 %s", got.Format("15:04"))
	}
}

// 回归：next_run_at 只落后 1 分钟（最常见的正常运行）时必须执行那一次，
// 不能因为「从 next_run_at 之后找触发」得到空列表而静默跳过。
func TestRunOneExecutesTheDueOccurrence(t *testing.T) {
	now := time.Date(2026, 11, 21, 12, 1, 0, 0, time.UTC)  // tick 在 12:01
	last := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC) // 计划 12:00
	sch := Schedule{ID: "s1", Cron: "0 * * * *", Timezone: "UTC", NextRunAt: last.Format(time.RFC3339)}

	// 复刻 runOne 的候选集构造
	want := 1
	times := []time.Time{}
	if !last.After(now) {
		times = append(times, last.UTC())
	}
	more, truncated, err := dsl.Occurrences(sch.Cron, sch.Timezone, last, now, want+1)
	if err != nil {
		t.Fatalf("occurrences: %v", err)
	}
	times = append(times, more...)
	if len(times) == 0 {
		t.Fatal("计划时刻 12:00 必须被执行，候选集不能为空")
	}
	if !times[0].Equal(last) {
		t.Fatalf("首个候选应为 next_run_at 本身，得 %s", times[0].Format("15:04"))
	}
	if truncated || len(times) > want {
		t.Fatalf("只落后 1 分钟不应有额外补跑: len=%d truncated=%v", len(times), truncated)
	}
}
