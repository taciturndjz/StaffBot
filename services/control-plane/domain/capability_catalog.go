package domain

// CapabilityChip 是「快速创建」里的能力胶囊（前后端单一事实源：后端下发，前端只渲染）。
//
// 只描述「对用户意味着什么」与「现在能不能开」；把它翻译成 AgentSpec 字段是 app 层的事
// （domain 不 import dsl，也不该知道 soul_md / tools.builtin 这些实现细节）。
type CapabilityChip struct {
	ID       string   `json:"id"`
	Title    string   `json:"title"`
	Icon     string   `json:"icon"` // 前端图标名：doc | memory | shield | plan | box
	Summary  string   `json:"summary"`
	UseCases []string `json:"use_cases"`
	// PermissionNote 说明它会不会引入审批/权限要求（悬停时给用户看的「代价」）。
	PermissionNote string `json:"permission_note"`
	Available      bool   `json:"available"`
	// UnavailableHint 只在 available=false 时有值：解释什么时候开放，避免「假开关」。
	UnavailableHint string `json:"unavailable_hint,omitempty"`
}

// CapabilityCatalog 是权威目录。available=false 的项在 UI 里灰显且不可勾选。
// sandbox 是否可用由调用方按**部署事实**传入（配置了 capability-hub 才是 true）：
// 目录里翻绿意味着「勾了就能用」，所以不能靠猜，也不能永远灰着。
func CapabilityCatalog(sandboxReady bool) []CapabilityChip {
	return []CapabilityChip{
		{
			ID: "knowledge_rag", Title: "知识库问答", Icon: "doc",
			Summary:        "从企业知识库里按提问检索最相关的片段再回答，答案有据可查。",
			UseCases:       []string{"查制度/SOP/手册", "飞书文档长期同步", "需要给出处的问题"},
			PermissionNote: "检索自动按提问人阅读权限过滤；群聊仅检索团队共享资料，个人私有文档不会在群聊中暴露。",
			Available:      true,
		},
		{
			ID: "user_memory", Title: "长期记忆", Icon: "memory",
			Summary:        "跨会话记住你的稳定偏好与事实（如「习惯表格 + 中文摘要」），下次自动生效。",
			UseCases:       []string{"固定输出格式偏好", "常用项目/设备别名", "长期跟进的待办"},
			PermissionNote: "严格按「人」隔离；群聊既不读也不写个人记忆，可在「我的权限 → 我的记忆」随时删除。",
			Available:      true,
		},
		{
			ID: "human_approval", Title: "高危操作审批", Icon: "shield",
			Summary:        "写操作、外部调用等高风险行为先发送审批卡，人工确认通过后才执行。",
			UseCases:       []string{"改配置/下发指令", "对外发消息", "涉及资金或权限的流程"},
			PermissionNote: "默认采用「每次确认」；批准权归审批人，发起人仅可确认自己发起的运行。",
			Available:      true,
		},
		{
			ID: "dynamic_plan", Title: "自主规划与追问", Icon: "plan",
			Summary:        "多步任务先制定分步计划并实时更新进度；信息不足时主动向你追问。",
			UseCases:       []string{"排查类任务", "需要多轮取证的问答", "跨系统串联操作"},
			PermissionNote: "受单轮步数与时长预算约束（默认 12 步），超限自动终止以避免无限循环。",
			Available:      true,
		},
		{
			ID: "sandbox_files", Title: "沙箱文件与本地目录", Icon: "box",
			Summary:         "在安全隔离容器中读写文件、运行脚本，或挂载工作目录对比差异后写回。",
			UseCases:        []string{"改代码/跑测试", "处理上传的 CSV/日志", "目录批量编辑"},
			PermissionNote:  "隔离环境默认只读且断网；写回文件前必须经人工确认差异。",
			Available:       sandboxReady,
			UnavailableHint: sandboxHint(sandboxReady),
		},
	}
}

// sandboxHint 只在不可用时给理由（可用时留空，避免前端误显示）。
func sandboxHint(ready bool) string {
	if ready {
		return ""
	}
	return "当前部署未启用沙箱（未配置 capability-hub）"
}
