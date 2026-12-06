package adapter

import (
	"regexp"
	"strings"
)

var (
	headingRE  = regexp.MustCompile(`^\s{0,3}(#{1,6})\s+(.*?)\s*#*\s*$`)
	tableSepRE = regexp.MustCompile(`^\|?[\s:|-]*\|[\s:|-]*$`)
)

// markdownForIM 把标准 Markdown 收敛成 IM 卡片真能渲染的子集。
//
// 飞书的 lark_md 与钉钉 actionCard 都**不支持**标题、代码围栏、表格、分隔线：
// 直接透传的结果就是气泡里原样出现「# 角色」「|---|---|」「```sh」。
// 这里只做减法（不新增语法），目标顺序为：能渲染就渲染，不能渲染就去掉标记只留文字。
func markdownForIM(s string) string {
	if s == "" {
		return s
	}
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	inFence := false
	for _, ln := range lines {
		t := strings.TrimSpace(ln)
		if strings.HasPrefix(t, "```") {
			// 围栏标记本身毫无信息量：丢掉，代码行原样保留（IM 里至少还能读）。
			inFence = !inFence
			continue
		}
		if inFence {
			out = append(out, ln)
			continue
		}
		if m := headingRE.FindStringSubmatch(ln); m != nil {
			// 标题 → 加粗（lark_md 支持 **）。
			if text := strings.TrimSpace(m[2]); text != "" {
				out = append(out, "**"+text+"**")
			}
			continue
		}
		if tableSepRE.MatchString(t) || t == "---" || t == "***" || t == "___" {
			// 表格分隔行 / 分隔线：渲染出来只是一排乱码，直接丢。
			continue
		}
		if strings.HasPrefix(t, ">") {
			// 引用块 → 去掉 > 前缀，保留文字（IM 无引用样式）。
			if v := strings.TrimSpace(strings.TrimPrefix(t, ">")); v != "" {
				out = append(out, v)
			}
			continue
		}
		out = append(out, ln)
	}
	// 连续空行收成一个：标题/分隔线被删掉后容易留下成片空白。
	res := strings.Join(out, "\n")
	for strings.Contains(res, "\n\n\n") {
		res = strings.ReplaceAll(res, "\n\n\n", "\n\n")
	}
	return strings.TrimSpace(res)
}
