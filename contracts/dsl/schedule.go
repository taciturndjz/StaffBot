// 定时触发的纯函数：可视化频率 → cron，cron → 下一次触发时间。
// 参考 Dify `api/services/trigger/schedule_service.py` 的 to_schedule_config / calculate_next_run_at：
// 逻辑留在契约层，服务（trigger-svc / control-plane）只做 IO 与轮询。
package dsl

import (
	"fmt"
	"strings"
	"time"

	"github.com/robfig/cron/v3"

	// 内嵌 IANA 时区库：容器（alpine）默认没有 tzdata，
	// 不内嵌会导致 Asia/Shanghai 解析失败（cron 时区错就等于定时错）。
	_ "time/tzdata"
)

// Schedule 是 Agent 的定时触发配置（随版本冻结）。
type Schedule struct {
	Mode      string `json:"mode"`                // visual | cron
	Expr      string `json:"cron,omitempty"`      // mode=cron 时的表达式（5 段）
	Frequency string `json:"frequency,omitempty"` // hourly | daily | weekly（mode=visual）
	Hour      int    `json:"hour,omitempty"`      // visual: 0-23
	Minute    int    `json:"minute,omitempty"`    // visual: 0-59
	Weekday   int    `json:"weekday,omitempty"`   // visual weekly: 0(周日)-6
	Timezone  string `json:"timezone,omitempty"`  // IANA，默认 UTC
	Prompt    string `json:"prompt"`              // 触发时送入 Agent 的用户输入
	Enabled   bool   `json:"enabled"`
}

// CronExpr 把可视化频率折算成 5 段 cron；mode=cron 时原样返回并做合法性校验。
func (s Schedule) CronExpr() (string, error) {
	expr := strings.TrimSpace(s.Expr)
	switch s.Mode {
	case "cron":
		if expr == "" {
			return "", fmt.Errorf("cron 表达式必填")
		}
	case "visual", "":
		switch s.Frequency {
		case "hourly":
			expr = fmt.Sprintf("%d * * * *", min(max(s.Minute, 0), 59))
		case "daily":
			expr = fmt.Sprintf("%d %d * * *", min(max(s.Minute, 0), 59), min(max(s.Hour, 0), 23))
		case "weekly":
			expr = fmt.Sprintf("%d %d * * %d", min(max(s.Minute, 0), 59), min(max(s.Hour, 0), 23), min(max(s.Weekday, 0), 6))
		default:
			return "", fmt.Errorf("不支持的频率：%s（hourly/daily/weekly）", s.Frequency)
		}
	default:
		return "", fmt.Errorf("不支持的调度模式：%s", s.Mode)
	}
	if _, err := Parser().Parse(expr); err != nil {
		return "", fmt.Errorf("cron 表达式不合法：%w", err)
	}
	return expr, nil
}

// Parser 是统一的 5 段解析器（不含秒）。
func Parser() cron.Parser {
	return cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)
}

// parseAt 解析 expr + tz，返回调度器与该时区（NextRunAt / Occurrences 共用）。
func parseAt(expr, tz string) (cron.Schedule, *time.Location, error) {
	loc := time.UTC
	if tz != "" && tz != "UTC" {
		l, err := time.LoadLocation(tz)
		if err != nil {
			return nil, nil, fmt.Errorf("时区不合法：%w", err)
		}
		loc = l
	}
	sched, err := Parser().Parse(expr)
	if err != nil {
		return nil, nil, fmt.Errorf("cron 表达式不合法：%w", err)
	}
	return sched, loc, nil
}

// NextRunAt 计算 expr 在 from 之后的下一次触发（按 tz 解释，返回 UTC）。
func NextRunAt(expr, from string, tz string) (time.Time, error) {
	sched, loc, err := parseAt(expr, tz)
	if err != nil {
		return time.Time{}, err
	}
	base := time.Now().UTC()
	if from != "" {
		if t, err := time.Parse(time.RFC3339, from); err == nil {
			base = t
		}
	}
	return sched.Next(base.In(loc)).UTC(), nil
}

// Occurrences 返回 (from, to] 区间内的触发时刻，最多 max 个。
// truncated 表示「还有更多」——用于错过补偿时区分「跑完就够」与「还有被丢弃的触发」。
// 边界：from 之后的第一个触发才算（不含 from 本身），避免同一时刻被重复执行。
func Occurrences(expr, tz string, from, to time.Time, max int) (times []time.Time, truncated bool, err error) {
	if max <= 0 {
		return nil, false, nil
	}
	sched, loc, err := parseAt(expr, tz)
	if err != nil {
		return nil, false, err
	}
	cur := from.In(loc)
	for len(times) < max {
		next := sched.Next(cur)
		if next.IsZero() || next.After(to) {
			return times, false, nil
		}
		times = append(times, next.UTC())
		cur = next
	}
	// 达到上限：再看一眼是否还有下一次，决定是否标记 truncated（不贪心遍历）。
	if nxt := sched.Next(cur); !nxt.IsZero() && !nxt.After(to) {
		return times, true, nil
	}
	return times, false, nil
}
