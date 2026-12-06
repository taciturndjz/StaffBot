package dsl

import (
	"strconv"
	"strings"
)

// 上下文压缩（BeforeModel Hook）：token 预算感知 + 保留最近 N 轮 + 绝不拆散 tool_calls 配对。
//
// 为什么要「配对」：OpenAI 兼容接口要求 assistant(tool_calls) 后面必须紧跟对应的 tool 消息，
// 把一条 assistant(tool_calls) 压走而留下 tool 结果，会让后续所有模型调用直接 400。

const (
	// ToolOutputLimit 是单次工具输出进上下文的硬上限（超出首尾保留并留引用提示）。
	ToolOutputLimit = 16 * 1024
	// TruncateHeadRatio 是超长输出里「头部」占比，其余留给尾部（报错通常在尾部）。
	TruncateHeadRatio = 6
)

// EstimateTokens 是保守的 token 估算：中文按 ~1 字/token、ASCII 按 ~4 字符/token。
// 不做精确计费（那是 provider 返回的 usage），只用于「是否该压缩」的阈值判断。
func EstimateTokens(msgs []HCMessage) int {
	total := 0
	for _, m := range msgs {
		total += estimateText(m.Content)
		for _, c := range m.ToolCalls {
			total += estimateText(c.Arguments) + 8
		}
		total += 6 // 每条消息的角色与结构开销
	}
	return total
}

func estimateText(s string) int {
	if s == "" {
		return 0
	}
	cjk, other := 0, 0
	for _, r := range s {
		if r > 0x2e80 {
			cjk++
		} else {
			other++
		}
	}
	return cjk + other/4 + 1
}

// SplitHistory 把消息栈拆成「将被压缩的旧历史」与「保留的最近 N 轮」。
//
// 规则：
//  1. system 消息永远保留在最前面（不进 compacted）；
//  2. 一轮 = 一条 user 消息起到下一条 user 消息之前（含 assistant/tool）；
//  3. 切点若落在 tool 消息上，向后挪到 tool 全部结束，保证配对完整。
func SplitHistory(msgs []HCMessage, keepTurns int) (system []HCMessage, compacted []HCMessage, recent []HCMessage) {
	if keepTurns <= 0 {
		keepTurns = 1
	}
	i := 0
	for i < len(msgs) && msgs[i].Role == "system" {
		system = append(system, msgs[i])
		i++
	}
	rest := msgs[i:]
	// 从尾部数 keepTurns 条 user 消息，切点即倒数第 keepTurns+1 条 user。
	seen := 0
	cut := 0
	for j := len(rest) - 1; j >= 0; j-- {
		if rest[j].Role != "user" {
			continue
		}
		seen++
		if seen == keepTurns {
			cut = j
			break
		}
	}
	// 切点落在 tool 上说明配对会被拆散，向后挪到整组结束。
	for cut < len(rest) && rest[cut].Role == "tool" {
		cut++
	}
	return system, rest[:cut], rest[cut:]
}

// RenderForSummary 把旧历史渲染成给压缩器看的纯文本（tool 结果只留摘要）。
func RenderForSummary(msgs []HCMessage) string {
	var b strings.Builder
	for _, m := range msgs {
		switch m.Role {
		case "user":
			b.WriteString("用户：" + m.Content + "\n")
		case "assistant":
			if m.Content != "" {
				b.WriteString("助手：" + m.Content + "\n")
			}
			for _, c := range m.ToolCalls {
				b.WriteString("（调用工具 " + c.Name + " 参数 " + truncateRunes(c.Arguments, 200) + "）\n")
			}
		case "tool":
			b.WriteString("工具结果：" + truncateRunes(m.Content, 200) + "\n")
		}
	}
	return b.String()
}

// TruncateToolOutput 是 PostToolUse 的默认实现：超过 limit 首尾保留并如实标注截断。
// 不承诺「完整内容见审计记录」——审计里只有 args_hash 与决策，没有输出正文。
func TruncateToolOutput(output string, limit int) string {
	if limit <= 0 {
		limit = ToolOutputLimit
	}
	r := []rune(output)
	if len(r) <= limit {
		return output
	}
	head := limit * TruncateHeadRatio / 10
	tail := limit - head
	return string(r[:head]) + "\n…（输出过长已截断 " + strconv.Itoa(len(r)-limit) + " 字；请缩小查询范围或分页读取）…\n" + string(r[len(r)-tail:])
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// MicroCompactToolResults 是 L1 微压缩：把「较早的 tool 消息正文」换成占位，零 LLM 成本。
//
// 只改 Content，不动顺序与角色 —— 因此 assistant(tool_calls) ↔ tool 的配对**必然**保持不变
// （这正是拆历史时最容易踩的 400 陷阱）。保留最近 keepRecentTools 条原文，
// 占位里留 ToolCallID 与前 120 字，模型仍能判断「那条结果大概说了什么」，需要细节可重新调用工具。
func MicroCompactToolResults(msgs []HCMessage, keepRecentTools int) ([]HCMessage, int) {
	if keepRecentTools < 0 {
		keepRecentTools = 0
	}
	toolIdx := make([]int, 0, len(msgs))
	for i := range msgs {
		if msgs[i].Role == "tool" {
			toolIdx = append(toolIdx, i)
		}
	}
	cut := len(toolIdx) - keepRecentTools
	if cut <= 0 {
		return msgs, 0
	}
	out := make([]HCMessage, len(msgs))
	copy(out, msgs)
	saved := 0
	for _, i := range toolIdx[:cut] {
		m := out[i]
		if len([]rune(m.Content)) <= microCompactMinRunes {
			continue // 已经很短，换了也省不下什么，反而丢信息
		}
		if strings.HasPrefix(m.Content, microCompactMarker) {
			continue // 幂等：重复压缩不叠加前缀
		}
		before := estimateText(m.Content)
		m.Content = microCompactMarker + "（tool_call_id=" + m.ToolCallID + "）" + truncateRunes(m.Content, microCompactHeadRunes)
		out[i] = m
		if delta := before - estimateText(m.Content); delta > 0 {
			saved += delta
		}
	}
	return out, saved
}

const (
	microCompactMarker    = "…[旧工具输出已压缩] "
	microCompactHeadRunes = 120
	microCompactMinRunes  = 200
)
