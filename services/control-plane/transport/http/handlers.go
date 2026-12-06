// Package http 是 control-plane 的控制台 API（契约 §4，基于 Gin 边缘层）。
package http

import (
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"staffbot/services/control-plane/app"
	"staffbot/services/control-plane/domain"
)

const principalKey = "staffbot.principal"

type Handler struct {
	Svc *app.Service
	// InternalSecret 是内网服务间共享密钥（MCP 等内网调用用；空 = 相关接口一律 401）。
	InternalSecret string
}

// Register 将全部控制台路由注册到指定 Gin 分组（通常为 /api/console/v1）。
func (h *Handler) Register(rg *gin.RouterGroup) {
	// 统一认证：真实登录/注册 + dev-login（仅 dev 环境，保留给 e2e 自动化）。
	rg.POST("/auth/dev-login", h.devLogin)
	rg.POST("/auth/login", h.login)
	rg.POST("/auth/register", h.register)
	h.registerPublicTeamRoutes(rg)
	// 图标读取是公开能力 URL（<img> 带不上 Authorization）：只放行 tenants/*/avatars/*。
	rg.GET("/avatars/*key", h.serveAvatar)

	authed := rg.Group("", h.authMiddleware())
	authed.GET("/me/permissions", h.mePermissions)
	authed.POST("/me/password", h.changePassword)
	authed.PUT("/me/profile", h.updateProfile)
	authed.POST("/avatars", h.uploadAvatar)
	authed.GET("/me/memories", h.myMemories)
	authed.DELETE("/me/memories/:id", h.deleteMyMemory)
	authed.GET("/directory/members", h.directoryMembers)

	// Agent 生命周期：/agents 是唯一路径。
	h.registerAgentRoutes(authed.Group("/agents"))

	kb := authed.Group("/knowledge")
	kb.GET("/sources", h.listKnowledgeSources)
	kb.POST("/sources", h.createKnowledgeSource)
	kb.POST("/sources/text", h.createTextKnowledgeSource)
	kb.POST("/sources/batch", h.createKnowledgeSourcesBatch)
	kb.POST("/sources/:id/sync", h.syncKnowledgeSource)
	kb.POST("/sources/:id/reindex", h.reindexKnowledgeSource)
	kb.DELETE("/sources/:id", h.deleteKnowledgeSource)

	authed.GET("/approvals", h.listApprovals)
	authed.POST("/approvals", h.createApproval)
	authed.POST("/approvals/:id/cancel", h.cancelApproval)
	authed.GET("/approvals/:id/remind-candidates", h.remindCandidates)
	authed.POST("/approvals/:id/remind", h.remindApproval)

	// 触发历史 + 定时预览（代理 trigger-svc）。
	authed.GET("/triggers/logs", h.listTriggerLogs)
	authed.POST("/schedules/preview", h.previewSchedule)

	// 会话历史：按「我」过滤（member 来自登录态），换设备也能找回。
	authed.GET("/conversations", h.listConversations)
	authed.GET("/conversations/runs", h.listConversationRuns)

	runs := authed.Group("/runs")
	runs.GET("/pending-approvals", h.pendingApprovals)
	runs.GET("/:id", h.getRun)
	runs.POST("/:id/resume", h.resumeRun)
	runs.POST("/:id/steer", h.steerRun)
	// Trace 透视台：cp 通过 runtime 的 GetRunTrace 聚合（不直连 rt.run_event）。
	runs.GET("/:id/trace", h.runTrace)

	notify := authed.Group("/notify")
	notify.GET("/configs", h.listNotifyConfigs)
	notify.POST("/configs", h.saveNotifyConfig)
	notify.DELETE("/configs/:id", h.deleteNotifyConfig)

	authed.GET("/agents/:id/my-mode", h.myAgentMode)
	authed.PUT("/agents/:id/my-mode", h.setMyAgentMode)
	authed.GET("/agents/:id/schedules", h.listSchedules)
	authed.POST("/agents/:id/schedules", h.saveSchedule)
	authed.DELETE("/schedules/:id", h.deleteSchedule)
	authed.GET("/schedules", h.listMySchedules)
	authed.GET("/schedules/plaza", h.listPlazaSchedules)
	authed.PUT("/schedules/:id/visibility", h.setScheduleVisibility)
	authed.POST("/schedules/:id/clone", h.cloneSchedule)

	admin := authed.Group("/admin")
	admin.POST("/approvals/:id/decide", h.decideApproval)
	admin.GET("/agents", h.adminEmployees)
	admin.POST("/agents/:id/disable", h.disableEmployee)
	admin.POST("/members", h.createMember)
	admin.PUT("/members/:id/status", h.setMemberStatus)
	admin.GET("/members", h.listMembers)
	admin.PUT("/members/:id/manager", h.setMemberManager)
	admin.GET("/members/:id/roles", h.getMemberRoles)
	admin.PUT("/members/:id/roles", h.setMemberRoles)

	authed.GET("/audit", h.listAudit)

	// 技能是租户级资源（不挂在某个 Agent 下）：读全员可用，写需 workspace.employee_govern。
	// MCP 目录：读全员（AgentSpecPanel 要能选），写/测试需超管或 workspace.employee_govern。
	authed.GET("/admin/mcp-servers", h.listMCPServers)
	authed.POST("/admin/mcp-servers", h.upsertMCPServer)
	authed.PUT("/admin/mcp-servers/:name", h.upsertMCPServer)
	authed.DELETE("/admin/mcp-servers/:name", h.deleteMCPServer)
	authed.POST("/admin/mcp-servers/:name/test", h.testMCPServer)

	// 工作区文件（E1 附件/产物）：归属权在 app 层校验，越权一律 404。
	authed.POST("/workspaces/upload", h.uploadWorkspaceFile)
	authed.GET("/workspaces/file", h.downloadWorkspaceFile)

	authed.GET("/skills", h.listSkills)
	authed.POST("/skills", h.upsertSkill)
	authed.GET("/skills/:name", h.getSkill)
	authed.PUT("/skills/:name", h.upsertSkill)
	authed.DELETE("/skills/:name", h.deleteSkill)

	h.registerGovernanceRoutes(authed, admin)
	h.registerModelRoutes(authed, admin)
}

// registerAgentRoutes 把 Agent（员工）生命周期路由挂到同一分组，供 /agents 与 /employees 共用。
func (h *Handler) registerAgentRoutes(g *gin.RouterGroup) {
	g.GET("", h.listEmployees)
	g.POST("", h.createEmployee)
	// 静态路由必须注册在 /:id 之前（gin 的 radix 树对同层 static/param 有顺序要求）。
	g.GET("/capability-catalog", h.capabilityCatalog)
	g.POST("/quick-build", h.quickBuild)
	g.GET("/:id", h.getEmployee)
	g.PUT("/:id/dsl", h.saveDSL)
	g.PUT("/:id/channels", h.bindChannels)
	g.POST("/:id/versions", h.createVersion)
	g.POST("/:id/submit-approval", h.submitApproval)
	g.POST("/:id/publish", h.publish)
	g.GET("/:id/access", h.getAccess)
	g.POST("/:id/simulate", h.simulate)
	g.DELETE("/:id", h.deleteAgent)
}

func (h *Handler) authMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		p, err := h.Svc.Authenticate(c.Request.Context(), c.GetHeader("Authorization"))
		if err != nil {
			writeErr(c, err)
			c.Abort()
			return
		}
		c.Set(principalKey, p)
		c.Next()
	}
}

func principal(c *gin.Context) domain.Principal {
	p, _ := c.Get(principalKey)
	out, _ := p.(domain.Principal)
	return out
}

// ---------- 基础工具 ----------

func writeErr(c *gin.Context, err error) {
	ae := &app.AppError{Status: 500, Code: "SB-INTERNAL-0001", Message: "内部错误"}
	if errors.As(err, &ae) {
	} else if invalidUUID(err) {
		// 路径/请求体里的 id 不是 uuid：是"参数不合法"，不是 500，也不该冒充 404
		// （审批已通过但副作用失败也会命中这里，冒充 404 会让审批人以为单子不存在）。
		ae = app.Err(422, "SB-REQ-1002", "参数格式不正确：id 必须是 uuid")
	} else if err != nil {
		ae.Message = err.Error()
	}
	reqID := c.GetString("request_id")
	if reqID == "" {
		reqID = c.GetHeader("X-Request-Id")
	}
	body := gin.H{"code": ae.Code, "message": ae.Message, "request_id": reqID}
	if len(ae.Details) > 0 {
		body["details"] = ae.Details
	}
	c.JSON(ae.Status, body)
}

// invalidUUID 判定 PG 的 22P02（invalid_text_representation）与 pgx 的封装错误。
// 路径参数是用户可控字符串：/agents/xyz 必须是 404，不能把驱动消息当 500 吐出去。
func invalidUUID(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "SQLSTATE 22P02") || strings.Contains(msg, "invalid input syntax for type uuid")
}

func decode(c *gin.Context, v any) error {
	return json.NewDecoder(io.LimitReader(c.Request.Body, 1<<20)).Decode(v)
}

// ---------- auth ----------

func (h *Handler) devLogin(c *gin.Context) {
	var in struct {
		Email    string `json:"email"`
		MemberID string `json:"member_id"`
	}
	if err := decode(c, &in); err != nil {
		writeErr(c, app.Err(400, "SB-REQ-1001", "请求体不是合法 JSON"))
		return
	}
	res, err := h.Svc.DevLogin(c.Request.Context(), in.Email, in.MemberID)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, res)
}

func (h *Handler) login(c *gin.Context) {
	var in struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := decode(c, &in); err != nil {
		writeErr(c, app.Err(400, "SB-REQ-1001", "请求体不是合法 JSON"))
		return
	}
	res, err := h.Svc.Login(c.Request.Context(), in.Email, in.Password)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, res)
}

func (h *Handler) register(c *gin.Context) {
	var in struct {
		Email       string `json:"email"`
		Password    string `json:"password"`
		DisplayName string `json:"display_name"`
		TeamName    string `json:"team_name"`
	}
	if err := decode(c, &in); err != nil {
		writeErr(c, app.Err(400, "SB-REQ-1001", "请求体不是合法 JSON"))
		return
	}
	res, err := h.Svc.Register(c.Request.Context(), in.Email, in.Password, in.DisplayName, in.TeamName)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(201, res)
}

func (h *Handler) changePassword(c *gin.Context) {
	var in struct {
		OldPassword string `json:"old_password"`
		NewPassword string `json:"new_password"`
	}
	if err := decode(c, &in); err != nil {
		writeErr(c, app.Err(400, "SB-REQ-1001", "请求体不是合法 JSON"))
		return
	}
	if err := h.Svc.ChangePassword(c.Request.Context(), principal(c), in.OldPassword, in.NewPassword); err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, gin.H{"ok": true})
}

func (h *Handler) createMember(c *gin.Context) {
	var in app.CreateMemberInput
	if err := decode(c, &in); err != nil {
		writeErr(c, app.Err(400, "SB-REQ-1001", "请求体不是合法 JSON"))
		return
	}
	m, err := h.Svc.CreateMemberByAdmin(c.Request.Context(), principal(c), in)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(201, m)
}

func (h *Handler) setMemberStatus(c *gin.Context) {
	var in struct {
		Status string `json:"status"`
	}
	if err := decode(c, &in); err != nil {
		writeErr(c, app.Err(400, "SB-REQ-1001", "请求体不是合法 JSON"))
		return
	}
	m, err := h.Svc.SetMemberStatus(c.Request.Context(), principal(c), c.Param("id"), in.Status)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, m)
}

func (h *Handler) mePermissions(c *gin.Context) {
	res, err := h.Svc.MyPermissions(c.Request.Context(), principal(c))
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, gin.H{"member": memberJSON(res.Member), "permission_keys": res.PermissionKeys,
		"is_admin": res.IsAdmin, "is_enterprise_admin": res.IsEnterpriseAdmin, "primary_role": res.PrimaryRole})
}

// ---------- employees ----------

func (h *Handler) listEmployees(c *gin.Context) {
	view, sortKey, order := listParams(c)
	list, err := h.Svc.ListAgents(c.Request.Context(), principal(c), view, sortKey, order)
	if err != nil {
		writeErr(c, err)
		return
	}
	out := make([]map[string]any, 0, len(list))
	for _, e := range list {
		out = append(out, employeeJSON(e))
	}
	c.JSON(200, out)
}

func (h *Handler) createEmployee(c *gin.Context) {
	var in app.BasicInput
	if err := decode(c, &in); err != nil {
		writeErr(c, app.Err(400, "SB-REQ-1001", "请求体不是合法 JSON"))
		return
	}
	emp, err := h.Svc.CreateEmployee(c.Request.Context(), principal(c), in)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(201, employeeJSON(*emp))
}

// listSkills 返回租户可用技能（只带 name/description/version）。
func (h *Handler) listSkills(c *gin.Context) {
	list, err := h.Svc.ListSkills(c.Request.Context(), principal(c))
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, gin.H{"skills": list})
}

func (h *Handler) getSkill(c *gin.Context) {
	sk, err := h.Svc.GetSkill(c.Request.Context(), principal(c), c.Param("name"))
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, sk)
}

func (h *Handler) upsertSkill(c *gin.Context) {
	var in app.SkillView
	if err := decode(c, &in); err != nil {
		writeErr(c, app.Err(400, "SB-REQ-1001", "请求体不是合法 JSON"))
		return
	}
	// 路径参数优先（PUT /skills/{name} 时 body 里的 name 可以为空）。
	if name := c.Param("name"); name != "" {
		in.Name = name
	}
	if err := h.Svc.UpsertSkill(c.Request.Context(), principal(c), in); err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, gin.H{"ok": true, "name": in.Name})
}

func (h *Handler) deleteSkill(c *gin.Context) {
	ok, err := h.Svc.DeleteSkill(c.Request.Context(), principal(c), c.Param("name"))
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, gin.H{"deleted": ok})
}

// listMCPServers 返回 MCP 目录（绝不含凭据）。
func (h *Handler) listMCPServers(c *gin.Context) {
	list, err := h.Svc.ListMCPServers(c.Request.Context(), principal(c))
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, gin.H{"servers": list})
}

func (h *Handler) upsertMCPServer(c *gin.Context) {
	var in app.MCPServerInput
	if err := decode(c, &in); err != nil {
		writeErr(c, app.Err(400, "SB-REQ-1001", "请求体不是合法 JSON"))
		return
	}
	if name := c.Param("name"); name != "" {
		in.Name = name
	}
	if err := h.Svc.UpsertMCPServer(c.Request.Context(), principal(c), in); err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, gin.H{"ok": true, "name": in.Name})
}

func (h *Handler) deleteMCPServer(c *gin.Context) {
	ok, err := h.Svc.DeleteMCPServer(c.Request.Context(), principal(c), c.Param("name"))
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, gin.H{"deleted": ok})
}

func (h *Handler) testMCPServer(c *gin.Context) {
	ok, msg, tools, err := h.Svc.TestMCPServer(c.Request.Context(), principal(c), c.Param("name"))
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, gin.H{"ok": ok, "message": msg, "tool_names": tools})
}

// capabilityCatalog 下发能力胶囊目录（前后端单一事实源，available=false 的项前端置灰）。
func (h *Handler) capabilityCatalog(c *gin.Context) {
	c.JSON(200, gin.H{"capabilities": h.Svc.CapabilityCatalog()})
}

// quickBuild 是快速创建的两个动作：interview（追问）/ synthesize（合成 AgentSpec）。
func (h *Handler) quickBuild(c *gin.Context) {
	var in app.QuickBuildInput
	if err := decode(c, &in); err != nil {
		writeErr(c, app.Err(400, "SB-REQ-1001", "请求体不是合法 JSON"))
		return
	}
	out, err := h.Svc.QuickBuild(c.Request.Context(), principal(c), in)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, out)
}

func (h *Handler) getEmployee(c *gin.Context) {
	view, err := h.Svc.GetEmployee(c.Request.Context(), principal(c), c.Param("id"))
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, employeeDetailJSON(view))
}

// saveDSL 保存 AgentSpec（唯一文档类型）：规范化后落草稿列，发布时按 spec_hash 冻结。
func (h *Handler) saveDSL(c *gin.Context) {
	raw, err := c.GetRawData()
	if err != nil {
		writeErr(c, app.Err(400, "SB-REQ-1001", "请求体读取失败"))
		return
	}
	spec, hash, issues, err := h.Svc.SaveAgentSpec(c.Request.Context(), principal(c), c.Param("id"), raw)
	if err != nil {
		if len(issues) > 0 {
			c.JSON(422, gin.H{"code": "SB-DSL-0001", "message": "AgentSpec 校验未通过", "issues": issues})
			return
		}
		writeErr(c, err)
		return
	}
	c.JSON(200, gin.H{"spec": spec, "dsl_hash": hash, "issues": []any{}})
}

func (h *Handler) bindChannels(c *gin.Context) {
	var in struct {
		ChannelIDs  []string        `json:"channel_ids"`
		TriggerRule json.RawMessage `json:"trigger_rule"`
	}
	if err := decode(c, &in); err != nil {
		writeErr(c, app.Err(400, "SB-REQ-1001", "请求体不是合法 JSON"))
		return
	}
	bindings, err := h.Svc.BindChannels(c.Request.Context(), principal(c), c.Param("id"), in.ChannelIDs, in.TriggerRule)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, bindings)
}

func (h *Handler) createVersion(c *gin.Context) {
	v, err := h.Svc.CreateVersion(c.Request.Context(), principal(c), c.Param("id"))
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(201, versionJSON(*v))
}

func (h *Handler) submitApproval(c *gin.Context) {
	var in struct {
		Comment string `json:"comment"`
	}
	_ = decode(c, &in)
	a, err := h.Svc.SubmitApproval(c.Request.Context(), principal(c), c.Param("id"), in.Comment)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(201, approvalJSON(*a))
}

func (h *Handler) publish(c *gin.Context) {
	var in struct {
		DSLHash   string `json:"dsl_hash"`
		VersionID string `json:"version_id"`
	}
	_ = decode(c, &in)
	emp, err := h.Svc.Publish(c.Request.Context(), principal(c), c.Param("id"), in.DSLHash, in.VersionID)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, employeeJSON(*emp))
}

func (h *Handler) getAccess(c *gin.Context) {
	scope, acl, err := h.Svc.Access(c.Request.Context(), principal(c), c.Param("id"))
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, gin.H{"visibility_scope": scope, "acl": acl})
}

func (h *Handler) simulate(c *gin.Context) {
	var in app.SimulateInput
	_ = decode(c, &in)
	run, err := h.Svc.SimulateEx(c.Request.Context(), principal(c), c.Param("id"), in)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, runJSON(*run))
}

// ---------- approvals: 催促审批 ----------

// remindCandidates 返回当前步骤「谁真的能批」+ IM 绑定状态 + 冷却剩余（后端算，前端不传权限）。
func (h *Handler) remindCandidates(c *gin.Context) {
	list, err := h.Svc.RemindCandidates(c.Request.Context(), principal(c), c.Param("id"))
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, gin.H{"candidates": list})
}

// remindApproval 向所选审批人发 IM 催办；越权 ID 直接 403，冷却中的进 skipped_cooldown。
func (h *Handler) remindApproval(c *gin.Context) {
	var in struct {
		ApproverIDs []string `json:"approver_ids"`
		Note        string   `json:"note"`
	}
	if err := decode(c, &in); err != nil {
		writeErr(c, app.Err(400, "SB-REQ-1001", "请求体不是合法 JSON"))
		return
	}
	res, err := h.Svc.Remind(c.Request.Context(), principal(c), c.Param("id"), in.ApproverIDs, in.Note)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, res)
}

// ---------- approvals ----------

func (h *Handler) listApprovals(c *gin.Context) {
	list, err := h.Svc.ListApprovals(c.Request.Context(), principal(c), c.Query("status"), c.Query("scope"))
	if err != nil {
		writeErr(c, err)
		return
	}
	out := make([]map[string]any, 0, len(list))
	for _, a := range list {
		out = append(out, approvalJSON(a))
	}
	c.JSON(200, out)
}

func (h *Handler) createApproval(c *gin.Context) {
	var in app.ApprovalCreateInput
	if err := decode(c, &in); err != nil {
		writeErr(c, app.Err(400, "SB-REQ-1001", "请求体不是合法 JSON"))
		return
	}
	a, err := h.Svc.CreateApproval(c.Request.Context(), principal(c), in)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(201, approvalJSON(*a))
}

func (h *Handler) decideApproval(c *gin.Context) {
	var in struct {
		Decision string `json:"decision"`
		Comment  string `json:"comment"`
		Version  int64  `json:"version"`
	}
	if err := decode(c, &in); err != nil {
		writeErr(c, app.Err(400, "SB-REQ-1001", "请求体不是合法 JSON"))
		return
	}
	a, err := h.Svc.DecideApproval(c.Request.Context(), principal(c), c.Param("id"), in.Decision, in.Comment, in.Version)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, approvalJSON(*a))
}

// ---------- runs ----------

func (h *Handler) pendingApprovals(c *gin.Context) {
	list, err := h.Svc.PendingApprovals(c.Request.Context(), principal(c))
	if err != nil {
		writeErr(c, err)
		return
	}
	out := make([]map[string]any, 0, len(list))
	for _, a := range list {
		out = append(out, pendingJSON(a))
	}
	c.JSON(200, out)
}

func (h *Handler) getRun(c *gin.Context) {
	run, err := h.Svc.GetRun(c.Request.Context(), principal(c), c.Param("id"))
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, runJSON(*run))
}

func (h *Handler) resumeRun(c *gin.Context) {
	var in struct {
		TaskID     string            `json:"task_id"`
		Decision   string            `json:"decision"`
		FormValues map[string]string `json:"form_values"`
	}
	if err := decode(c, &in); err != nil {
		writeErr(c, app.Err(400, "SB-REQ-1001", "请求体不是合法 JSON"))
		return
	}
	p := principal(c)
	result, toast, err := h.Svc.ResumeRun(c.Request.Context(), p, c.Param("id"), in.TaskID, in.Decision)
	if err != nil {
		writeErr(c, err)
		return
	}
	run, _ := h.Svc.GetRun(c.Request.Context(), p, c.Param("id"))
	c.JSON(200, gin.H{"result": result, "toast": toast, "run": runJSONPtr(run)})
}

// runTrace 返回结构化轨迹视图（已脱敏）。跨租户由 runtime 判 404。
func (h *Handler) listConversations(c *gin.Context) {
	limit, _ := strconv.Atoi(c.Query("limit"))
	list, err := h.Svc.Conversations(c.Request.Context(), principal(c), c.Query("agent_id"), limit)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, list)
}

func (h *Handler) listConversationRuns(c *gin.Context) {
	limit, _ := strconv.Atoi(c.Query("limit"))
	list, err := h.Svc.ConversationRuns(c.Request.Context(), principal(c), c.Query("agent_id"), c.Query("key"), limit)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, list)
}

func (h *Handler) runTrace(c *gin.Context) {
	tr, err := h.Svc.RunTrace(c.Request.Context(), principal(c), c.Param("id"))
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, tr)
}

// ---------- 强发布门禁 ----------

func (h *Handler) steerRun(c *gin.Context) {
	var in struct {
		Text string `json:"text"`
	}
	if err := decode(c, &in); err != nil {
		writeErr(c, app.Err(400, "SB-REQ-1001", "请求体不是合法 JSON"))
		return
	}
	out, err := h.Svc.SteerRun(c.Request.Context(), principal(c), c.Param("id"), in.Text)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, out)
}

// ---------- admin ----------

func (h *Handler) adminEmployees(c *gin.Context) {
	list, err := h.Svc.AdminEmployees(c.Request.Context(), principal(c), c.Query("status"), c.Query("q"), c.Query("scope"))
	if err != nil {
		writeErr(c, err)
		return
	}
	out := make([]map[string]any, 0, len(list))
	for _, e := range list {
		out = append(out, employeeJSON(e))
	}
	c.JSON(200, out)
}

func (h *Handler) disableEmployee(c *gin.Context) {
	var in struct {
		Reason string `json:"reason"`
	}
	_ = decode(c, &in)
	if err := h.Svc.DisableEmployee(c.Request.Context(), principal(c), c.Param("id"), in.Reason); err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, gin.H{"ok": true})
}

func (h *Handler) listMembers(c *gin.Context) {
	// 分页：limit 默认 200（上限 500），after 是上一页最后一条的 id。
	// 响应体保持数组（前端与既有契约不变），下一页游标走 X-Next-Cursor 头。
	limit := 0
	if v := c.Query("limit"); v != "" {
		limit, _ = strconv.Atoi(v)
	}
	list, next, err := h.Svc.ListMembers(c.Request.Context(), principal(c), c.Query("after"), limit)
	if err != nil {
		writeErr(c, err)
		return
	}
	if next != "" {
		c.Header("X-Next-Cursor", next)
	}
	c.JSON(200, list)
}

func (h *Handler) getMemberRoles(c *gin.Context) {
	v, err := h.Svc.MemberRoles(c.Request.Context(), principal(c), c.Param("id"))
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, v)
}

func (h *Handler) setMemberRoles(c *gin.Context) {
	var in struct {
		Roles []string `json:"roles"`
	}
	if err := decode(c, &in); err != nil {
		writeErr(c, app.Err(400, "SB-REQ-1001", "请求体不是合法 JSON"))
		return
	}
	v, err := h.Svc.SetMemberRoles(c.Request.Context(), principal(c), c.Param("id"), in.Roles)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, v)
}

func (h *Handler) updateProfile(c *gin.Context) {
	var in app.ProfileUpdateInput
	if err := decode(c, &in); err != nil {
		writeErr(c, app.Err(400, "SB-REQ-1001", "请求体不是合法 JSON"))
		return
	}
	v, err := h.Svc.UpdateMyProfile(c.Request.Context(), principal(c), in)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, v)
}

func (h *Handler) directoryMembers(c *gin.Context) {
	list, err := h.Svc.DirectoryMembers(c.Request.Context(), principal(c))
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, list)
}

func (h *Handler) deleteAgent(c *gin.Context) {
	if err := h.Svc.DeleteAgent(c.Request.Context(), principal(c), c.Param("id")); err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, gin.H{"ok": true})
}

func (h *Handler) cancelApproval(c *gin.Context) {
	a, err := h.Svc.CancelApproval(c.Request.Context(), principal(c), c.Param("id"))
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, approvalJSON(*a))
}

func (h *Handler) setMemberManager(c *gin.Context) {
	var in struct {
		ManagerID string `json:"manager_id"`
	}
	if err := decode(c, &in); err != nil {
		writeErr(c, app.Err(400, "SB-REQ-1001", "请求体不是合法 JSON"))
		return
	}
	v, err := h.Svc.SetMemberManager(c.Request.Context(), principal(c), c.Param("id"), in.ManagerID)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, v)
}

func (h *Handler) listAudit(c *gin.Context) {
	limit, _ := strconv.Atoi(c.Query("limit"))
	list, err := h.Svc.ListAudit(c.Request.Context(), principal(c), limit, c.Query("action"))
	if err != nil {
		writeErr(c, err)
		return
	}
	out := make([]map[string]any, 0, len(list))
	for _, a := range list {
		out = append(out, map[string]any{"id": a.ID, "actor_type": a.ActorType, "actor_id": a.ActorID,
			"actor_name": a.ActorName, "action": a.Action, "resource_type": a.ResourceType, "resource_id": a.ResourceID,
			"decision": a.Decision, "detail": rawJSON(a.Detail), "trace_id": a.TraceID, "occurred_at": a.OccurredAt})
	}
	c.JSON(200, out)
}

// ---------- 知识源（飞书文档） ----------

func (h *Handler) listKnowledgeSources(c *gin.Context) {
	list, err := h.Svc.ListKnowledgeSources(c.Request.Context(), principal(c))
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, list)
}

func (h *Handler) createKnowledgeSource(c *gin.Context) {
	var in struct {
		URL string `json:"url"`
	}
	if err := decode(c, &in); err != nil {
		writeErr(c, app.Err(400, "SB-REQ-1001", "请求体不是合法 JSON"))
		return
	}
	src, err := h.Svc.CreateKnowledgeSource(c.Request.Context(), principal(c), in.URL)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(201, src)
}

func (h *Handler) syncKnowledgeSource(c *gin.Context) {
	src, err := h.Svc.SyncKnowledgeSource(c.Request.Context(), principal(c), c.Param("id"))
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, src)
}

func (h *Handler) reindexKnowledgeSource(c *gin.Context) {
	src, err := h.Svc.ReindexKnowledgeSource(c.Request.Context(), principal(c), c.Param("id"))
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, src)
}

func (h *Handler) deleteKnowledgeSource(c *gin.Context) {
	if err := h.Svc.DeleteKnowledgeSource(c.Request.Context(), principal(c), c.Param("id")); err != nil {
		writeErr(c, err)
		return
	}
	c.Status(204)
}

// createTextKnowledgeSource：手写/上传的正文也建成知识源（切片+向量+ACL 与飞书源一致）。
func (h *Handler) createTextKnowledgeSource(c *gin.Context) {
	var in struct {
		Title    string `json:"title"`
		Markdown string `json:"markdown"`
	}
	if err := decode(c, &in); err != nil {
		writeErr(c, app.Err(400, "SB-REQ-1001", "请求体不是合法 JSON"))
		return
	}
	src, err := h.Svc.CreateTextKnowledgeSource(c.Request.Context(), principal(c), in.Title, in.Markdown)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(201, src)
}

func (h *Handler) createKnowledgeSourcesBatch(c *gin.Context) {
	var in struct {
		URLs []string `json:"urls"`
	}
	if err := decode(c, &in); err != nil {
		writeErr(c, app.Err(400, "SB-REQ-1001", "请求体不是合法 JSON"))
		return
	}
	res, err := h.Svc.CreateKnowledgeSources(c.Request.Context(), principal(c), in.URLs)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(201, res)
}

// ---------- IM 通知配置 ----------

func (h *Handler) listNotifyConfigs(c *gin.Context) {
	list, err := h.Svc.ListNotifyConfigs(c.Request.Context(), principal(c))
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, list)
}

func (h *Handler) saveNotifyConfig(c *gin.Context) {
	var in struct {
		ID                string `json:"id"`
		ChannelID         string `json:"channel_id"`
		ChatID            string `json:"chat_id"`
		ChatName          string `json:"chat_name"`
		OnApprovalCreated bool   `json:"on_approval_created"`
		OnApprovalDecided bool   `json:"on_approval_decided"`
		Enabled           bool   `json:"enabled"`
	}
	if err := decode(c, &in); err != nil {
		writeErr(c, app.Err(400, "SB-REQ-1001", "请求体不是合法 JSON"))
		return
	}
	out, err := h.Svc.SaveNotifyConfig(c.Request.Context(), principal(c), domain.IMNotifyConfig{
		ChannelID: in.ChannelID, ChatID: in.ChatID, ChatName: in.ChatName,
		OnApprovalCreated: in.OnApprovalCreated, OnApprovalDecided: in.OnApprovalDecided, Enabled: in.Enabled,
	})
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(201, out)
}

func (h *Handler) deleteNotifyConfig(c *gin.Context) {
	if err := h.Svc.DeleteNotifyConfig(c.Request.Context(), principal(c), c.Param("id")); err != nil {
		writeErr(c, err)
		return
	}
	c.Status(204)
}

// ---------- 定时任务（trg.schedule） ----------

func (h *Handler) listSchedules(c *gin.Context) {
	list, err := h.Svc.ListSchedules(c.Request.Context(), principal(c), c.Param("id"))
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, list)
}

func (h *Handler) saveSchedule(c *gin.Context) {
	var in app.ScheduleInput
	if err := decode(c, &in); err != nil {
		writeErr(c, app.Err(400, "SB-REQ-1001", "请求体不是合法 JSON"))
		return
	}
	out, err := h.Svc.SaveSchedule(c.Request.Context(), principal(c), c.Param("id"), in)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(201, out)
}

func (h *Handler) deleteSchedule(c *gin.Context) {
	if err := h.Svc.DeleteSchedule(c.Request.Context(), principal(c), c.Param("id")); err != nil {
		writeErr(c, err)
		return
	}
	c.Status(204)
}

func (h *Handler) listMySchedules(c *gin.Context) {
	list, err := h.Svc.ListMySchedules(c.Request.Context(), principal(c))
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, list)
}

func (h *Handler) listPlazaSchedules(c *gin.Context) {
	list, err := h.Svc.ListPlazaSchedules(c.Request.Context(), principal(c))
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, list)
}

func (h *Handler) setScheduleVisibility(c *gin.Context) {
	var in struct {
		Visibility string `json:"visibility"`
	}
	if err := decode(c, &in); err != nil {
		writeErr(c, app.Err(400, "SB-REQ-1001", "请求体不是合法 JSON"))
		return
	}
	if err := h.Svc.SetScheduleVisibility(c.Request.Context(), principal(c), c.Param("id"), in.Visibility); err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, gin.H{"ok": true})
}

func (h *Handler) cloneSchedule(c *gin.Context) {
	var in struct {
		EmployeeID string `json:"employee_id"`
	}
	if err := decode(c, &in); err != nil {
		writeErr(c, app.Err(400, "SB-REQ-1001", "请求体不是合法 JSON"))
		return
	}
	out, err := h.Svc.CloneSchedule(c.Request.Context(), principal(c), c.Param("id"), in.EmployeeID)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(201, out)
}

func (h *Handler) myAgentMode(c *gin.Context) {
	v, err := h.Svc.MyAgentMode(c.Request.Context(), principal(c), c.Param("id"))
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, v)
}

func (h *Handler) setMyAgentMode(c *gin.Context) {
	var in struct {
		Mode string `json:"mode"`
	}
	if err := decode(c, &in); err != nil {
		writeErr(c, app.Err(400, "SB-REQ-1001", "请求体不是合法 JSON"))
		return
	}
	v, err := h.Svc.SetMyAgentMode(c.Request.Context(), principal(c), c.Param("id"), in.Mode)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, v)
}

// ---------- 我的记忆（长期用户记忆，隐私可控） ----------

func (h *Handler) myMemories(c *gin.Context) {
	p := principal(c)
	list, err := h.Svc.MyMemories(c.Request.Context(), p, c.Query("agent_id"))
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, gin.H{"memories": list})
}

func (h *Handler) deleteMyMemory(c *gin.Context) {
	p := principal(c)
	deleted, cleared, err := h.Svc.DeleteMyMemory(c.Request.Context(), p, c.Param("id"), c.Query("agent_id"))
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, gin.H{"deleted": deleted, "cleared": cleared})
}
