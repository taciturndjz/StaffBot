package triggersvc

import (
	"regexp"
	"strconv"
	"strings"
	"time"

	"staffbot/contracts/dsl"
)

// SchedulePreview 是 /schedules/preview 的返回体。
type SchedulePreview struct {
	Cron     string   `json:"cron"`
	Mode     string   `json:"mode"`
	Timezone string   `json:"timezone"`
	NextRuns []string `json:"next_runs"`
	// Degraded=true 表示自然语言没被完整理解，用了确定性解析（用户必须自己核对）。
	Degraded bool   `json:"degraded"`
	Summary  string `json:"summary"`
}

var (
	reEveryNMin  = regexp.MustCompile(`每\s*(\d+)\s*分钟`)
	reEveryNHour = regexp.MustCompile(`每\s*(\d+)\s*(?:个)?小时`)
	reClock      = regexp.MustCompile(`(\d{1,2})[:：点](\d{2})?`)
	reWeekday    = regexp.MustCompile(`工作日|周一到周五|星期一至星期五`)
	reWeeklyDay  = regexp.MustCompile(`每周([一二三四五六日天])`)
)

// PreviewSchedule 把「自然语言 / 可视化周期」翻成 cron，并给出未来 3 次触发时间。
//
// **确定性、不调模型**：定时任务每天都要跑，一次模型抖动就可能把「每工作日九点」
// 解析成完全不同的时刻。解析不出来就返回空 cron，由前端提示用户改可视化。
func PreviewSchedule(text, mode, cron, tz string, now time.Time) SchedulePreview {
	out := SchedulePreview{Timezone: tz, Mode: firstNonEmpty(mode, "daily")}
	expr := strings.TrimSpace(cron)
	degraded := false

	if expr == "" {
		expr = cronFromText(strings.TrimSpace(text))
		degraded = text != ""
	}
	if expr == "" {
		expr, degraded = cronFromMode(mode, degraded)
	}
	if expr == "" {
		return out
	}
	out.Cron = expr
	if out.Mode == "" || out.Mode == "daily" {
		// 让前端知道实际用的是哪一档（用户点了「每天」但我们解析成了工作日，要看得出差别）。
		switch {
		case strings.Contains(expr, "1-5"):
			out.Mode = "weekly"
		case strings.Contains(expr, "*/"):
			out.Mode = "interval"
		}
	}
	nexts, _, err := dsl.Occurrences(expr, tz, now.UTC(), now.UTC().Add(60*24*time.Hour), 3)
	if err != nil {
		out.Degraded = true
		out.Summary = "表达式无法计算触发时间：" + err.Error()
		return out
	}
	for _, t := range nexts {
		out.NextRuns = append(out.NextRuns, t.UTC().Format(time.RFC3339))
	}
	out.Degraded = degraded
	out.Summary = describeCron(expr)
	return out
}

// cronFromText 抽取「每 N 分钟 / 每 N 小时 / 每天 H 点 / 每周X / 工作日 H 点」。
func cronFromText(text string) string {
	if text == "" {
		return ""
	}
	if m := reEveryNMin.FindStringSubmatch(text); m != nil {
		if n, err := strconv.Atoi(m[1]); err == nil && n > 0 && n < 60 {
			return "*/" + m[1] + " * * * *"
		}
	}
	if m := reEveryNHour.FindStringSubmatch(text); m != nil {
		if n, err := strconv.Atoi(m[1]); err == nil && n > 0 && n < 24 {
			return "0 */" + m[1] + " * * *"
		}
	}
	hour, minute := 9, 0
	if m := reClock.FindStringSubmatch(text); m != nil {
		if h, err := strconv.Atoi(m[1]); err == nil && h >= 0 && h < 24 {
			hour = h
			if m[2] != "" {
				if mm, err := strconv.Atoi(m[2]); err == nil && mm >= 0 && mm < 60 {
					minute = mm
				}
			}
		}
	}
	clock := strconv.Itoa(minute) + " " + strconv.Itoa(hour)
	if reWeekday.MatchString(text) {
		return clock + " * * 1-5"
	}
	if m := reWeeklyDay.FindStringSubmatch(text); m != nil {
		dow := map[string]string{"一": "1", "二": "2", "三": "3", "四": "4", "五": "5", "六": "6", "日": "0", "天": "0"}
		if d, ok := dow[m[1]]; ok {
			return clock + " * * " + d
		}
	}
	if strings.Contains(text, "每天") || strings.Contains(text, "每日") || reClock.MatchString(text) {
		return clock + " * * *"
	}
	return ""
}

// cronFromMode 按可视化档位给默认表达式（用户只选了「每天」没填时刻 → 09:00）。
func cronFromMode(mode string, degraded bool) (string, bool) {
	switch strings.TrimSpace(mode) {
	case "daily":
		return "0 9 * * *", degraded
	case "weekly":
		return "0 9 * * 1", degraded
	case "monthly":
		return "0 9 1 * *", degraded
	}
	return "", true
}

// describeCron 给人读的一句话（前端在预览卡上加粗显示）。
func describeCron(expr string) string {
	parts := strings.Fields(expr)
	if len(parts) != 5 {
		return expr
	}
	if strings.HasPrefix(parts[0], "*/") {
		return "每 " + strings.TrimPrefix(parts[0], "*/") + " 分钟"
	}
	if strings.HasPrefix(parts[1], "*/") {
		return "每 " + strings.TrimPrefix(parts[1], "*/") + " 小时"
	}
	at := parts[1] + ":" + parts[0]
	switch parts[4] {
	case "*":
		return "每天 " + at
	case "1-5":
		return "每个工作日 " + at
	default:
		names := map[string]string{"0": "周日", "1": "周一", "2": "周二", "3": "周三", "4": "周四", "5": "周五", "6": "周六"}
		if n, ok := names[parts[4]]; ok {
			return "每" + n + " " + at
		}
	}
	return "按 cron " + expr
}
