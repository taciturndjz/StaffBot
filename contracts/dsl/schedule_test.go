package dsl

import (
	"testing"
	"time"
)

// Dify 的 visual→cron 折算与 next_run_at 在契约层锁死。
func TestScheduleVisualToCron(t *testing.T) {
	cases := []struct {
		in   Schedule
		want string
	}{
		{Schedule{Mode: "visual", Frequency: "hourly", Minute: 5}, "5 * * * *"},
		{Schedule{Mode: "visual", Frequency: "daily", Hour: 9, Minute: 0}, "0 9 * * *"},
		{Schedule{Mode: "visual", Frequency: "weekly", Weekday: 1, Hour: 8, Minute: 30}, "30 8 * * 1"},
		{Schedule{Mode: "cron", Expr: "*/15 * * * *"}, "*/15 * * * *"},
	}
	for _, c := range cases {
		got, err := c.in.CronExpr()
		if err != nil || got != c.want {
			t.Fatalf("%+v → %q err=%v，期望 %q", c.in, got, err, c.want)
		}
	}
	if _, err := (Schedule{Mode: "visual", Frequency: "yearly"}).CronExpr(); err == nil {
		t.Fatal("非法频率必须报错")
	}
	if _, err := (Schedule{Mode: "cron", Expr: "bad expr"}).CronExpr(); err == nil {
		t.Fatal("非法 cron 必须报错")
	}
}

func TestNextRunAt(t *testing.T) {
	next, err := NextRunAt("0 9 * * *", "2026-11-21T00:00:00Z", "UTC")
	if err != nil {
		t.Fatalf("next: %v", err)
	}
	if want := "2026-11-21T09:00:00Z"; next.Format("2006-01-02T15:04:05Z") != want {
		t.Fatalf("next = %s，期望 %s", next.Format("2006-01-02T15:04:05Z"), want)
	}
	// 上海时区 9:00 == UTC 1:00
	sh, err := NextRunAt("0 9 * * *", "2026-11-21T00:00:00Z", "Asia/Shanghai")
	if err != nil {
		t.Fatalf("next sh: %v", err)
	}
	if want := "2026-11-21T01:00:00Z"; sh.Format("2006-01-02T15:04:05Z") != want {
		t.Fatalf("shanghai next = %s，期望 %s", sh.Format("2006-01-02T15:04:05Z"), want)
	}
	if _, err := NextRunAt("0 9 * * *", "", "Mars/Base"); err == nil {
		t.Fatal("非法时区必须报错")
	}
}

// 错过补偿的纯函数：取 (from, to] 内的触发时刻，并标记「还有更多」。
func TestOccurrences(t *testing.T) {
	from := mustTime(t, "2026-11-21T00:00:00Z")
	to := mustTime(t, "2026-11-21T03:00:00Z")

	got, truncated, err := Occurrences("0 * * * *", "UTC", from, to, 10)
	if err != nil {
		t.Fatalf("occurrences: %v", err)
	}
	if len(got) != 3 || truncated {
		t.Fatalf("小时整点应命中 3 次，得 %d truncated=%v", len(got), truncated)
	}
	if got[0].Format("15:04") != "01:00" {
		t.Fatalf("首次应是 01:00（不含 from 本身），得 %s", got[0].Format("15:04"))
	}

	// 上限截断：max=2 时应标记 truncated
	got2, trunc2, err := Occurrences("0 * * * *", "UTC", from, to, 2)
	if err != nil || len(got2) != 2 || !trunc2 {
		t.Fatalf("截断标记不对: len=%d truncated=%v err=%v", len(got2), trunc2, err)
	}

	// 区间内没有触发
	empty, _, err := Occurrences("0 9 * * *", "UTC", from, to, 5)
	if err != nil || len(empty) != 0 {
		t.Fatalf("不应有触发: %#v err=%v", empty, err)
	}

	// 时区：上海 9 点 == UTC 1 点
	sh, _, err := Occurrences("0 9 * * *", "Asia/Shanghai", from, to, 5)
	if err != nil || len(sh) != 1 || sh[0].Format("15:04") != "01:00" {
		t.Fatalf("上海时区换算不对: %#v err=%v", sh, err)
	}
}

func mustTime(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatalf("parse %s: %v", s, err)
	}
	return v
}
