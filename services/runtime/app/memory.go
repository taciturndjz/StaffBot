package app

import (
	"context"
	"strings"
	"time"

	"staffbot/contracts/dsl"
	"staffbot/services/runtime/domain"
)

// compactMessages 是 harness 的结构化压缩：把旧历史压成「目标/决策/待办」摘要。
// 12s 限时 + 失败 fail-open（返回 ok=false 由调用方退回滑动截断），绝不阻断主对话。
func (s *Service) compactMessages(ctx context.Context, run *domain.Run, modelRef, transcript string) (string, bool) {
	if strings.TrimSpace(transcript) == "" {
		return "", false
	}
	cctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	res, err := s.LLM.Chat(cctx, dsl.LLMRequest{
		NodeID:   "__harness_compact",
		ModelRef: modelRef,
		System: "你是会话记忆压缩器。把下面的历史压缩成结构化中文摘要（≤400字），必须保留：" +
			"①当前目标 ②已确认的事实与决策 ③关键对象/参数名 ④未办事项。禁止编造，禁止丢掉未办事项。",
		Prompt:   transcript,
		Params:   map[string]float64{"temperature": 0.1, "max_tokens": 500},
		TenantID: run.TenantID,
		RunID:    run.ID,
		// 压缩同样是模型调用：受限路由按 Agent 归属人判权，漏传就等于压缩必 403，
		// 结果是每个长会话都退回滑动截断（信息永久丢失）。
		AgentOwnerID: run.AgentOwner,
	})
	if err != nil || strings.TrimSpace(res.Text) == "" {
		s.Log.Warn("harness compaction failed (fail-open)", "run", run.ID, "err", err)
		return "", false
	}
	return strings.TrimSpace(res.Text), true
}
