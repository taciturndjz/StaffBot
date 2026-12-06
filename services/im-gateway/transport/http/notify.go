package http

import (
	"errors"

	"github.com/gin-gonic/gin"

	"staffbot/services/im-gateway/app"
	"staffbot/services/im-gateway/domain"
)

// ---------- 内部通知 / 机器人设置 ----------

func (h *Handler) internalNotify(c *gin.Context) {
	if h.InternalSecret == "" || c.GetHeader("X-SB-Internal") != h.InternalSecret {
		c.JSON(401, gin.H{"code": "SB-AUTHZ-1001", "message": "内部调用未授权"})
		return
	}
	var in struct {
		TenantID  string `json:"tenant_id"`
		ChannelID string `json:"channel_id"`
		ChatID    string `json:"chat_id"`
		MemberID  string `json:"member_id"`
		Title     string `json:"title"`
		Body      string `json:"body"`
		URL       string `json:"url"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(400, gin.H{"code": "SB-REQ-1001", "message": "请求体不是合法 JSON"})
		return
	}
	err := h.Svc.Notify(c.Request.Context(), app.NotifyInput{
		TenantID: in.TenantID, ChannelID: in.ChannelID, ChatID: in.ChatID,
		MemberID: in.MemberID, Title: in.Title, Body: in.Body, URL: in.URL,
	})
	if err != nil {
		// 成员未绑定 IM → 409，明确失败（不静默改用群发）。
		status, code := 502, "SB-NOTIFY-1001"
		if errors.Is(err, domain.ErrNotFound) {
			status, code = 409, "SB-NOTIFY-1002"
		}
		c.JSON(status, gin.H{"code": code, "message": err.Error()})
		return
	}
	c.JSON(200, gin.H{"status": "sent"})
}

func (h *Handler) listChatGroups(c *gin.Context) {
	p := getPrincipal(c)
	list, err := h.Svc.ChatGroups(c.Request.Context(), p.TenantID, c.Query("channel_id"))
	if err != nil {
		c.JSON(500, gin.H{"code": "SB-INTERNAL-0001", "message": err.Error()})
		return
	}
	c.JSON(200, list)
}

// listChannelGroups 返回渠道下已登记的群 + 各自绑定的部门。
func (h *Handler) listChannelGroups(c *gin.Context) {
	p := getPrincipal(c)
	list, err := h.Svc.ChatGroups(c.Request.Context(), p.TenantID, c.Param("id"))
	if err != nil {
		c.JSON(500, gin.H{"code": "SB-INTERNAL-0001", "message": err.Error()})
		return
	}
	c.JSON(200, list)
}

// bindGroupTeam 绑定群的归属部门（team_name="" 即解绑）。
//
// 只允许租户已存在分组名：拼错一个团队名会让群静默只能看公开资料（用户以为"资料没同步"），
// 所以这里做一次权威字典校验，而不是接受任意字符串。
func (h *Handler) bindGroupTeam(c *gin.Context) {
	p := getPrincipal(c)
	var in struct {
		TeamName string `json:"team_name"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(400, gin.H{"code": "SB-REQ-1001", "message": "请求体不是合法 JSON"})
		return
	}
	if err := h.Svc.BindGroupTeam(c.Request.Context(), p.TenantID, p.MemberID, c.Param("id"), c.Param("chat_id"), in.TeamName); err != nil {
		// 校验失败一律 422（分组名不存在/渠道不合法），不返回 500 —— 这是用户输入问题。
		c.JSON(422, gin.H{"code": "SB-IM-1010", "message": err.Error()})
		return
	}
	c.JSON(200, gin.H{"ok": true, "team_name": in.TeamName})
}

func (h *Handler) saveChatGroup(c *gin.Context) {
	p := getPrincipal(c)
	var in struct {
		ID             string `json:"id"`
		ChannelID      string `json:"channel_id"`
		ChatID         string `json:"chat_id"`
		Name           string `json:"name"`
		RequireMention bool   `json:"require_mention"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(400, gin.H{"code": "SB-REQ-1001", "message": "请求体不是合法 JSON"})
		return
	}
	g, err := h.Svc.SaveChatGroup(c.Request.Context(), &domain.ChatGroup{
		ID: in.ID, TenantID: p.TenantID, ChannelID: in.ChannelID, ChatID: in.ChatID,
		Name: in.Name, RequireMention: in.RequireMention,
	})
	if err != nil {
		c.JSON(422, gin.H{"code": "SB-NOTIFY-1003", "message": err.Error()})
		return
	}
	c.JSON(201, g)
}

func (h *Handler) joinChatGroup(c *gin.Context) {
	p := getPrincipal(c)
	var in struct {
		ChannelID string `json:"channel_id"`
		ChatID    string `json:"chat_id"`
		Name      string `json:"name"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(400, gin.H{"code": "SB-REQ-1001", "message": "请求体不是合法 JSON"})
		return
	}
	g, err := h.Svc.JoinChatGroup(c.Request.Context(), p.TenantID, in.ChannelID, in.ChatID, in.Name)
	if err != nil {
		switch {
		case errors.Is(err, domain.ErrNotFound):
			c.JSON(404, gin.H{"code": "SB-AUTHZ-1003", "message": "渠道不存在"})
		case errors.Is(err, app.ErrNotSupported):
			c.JSON(501, gin.H{"code": "SB-NOTIFY-1004", "message": "该渠道不支持机器人入群（钉钉需在群里手工添加机器人）"})
		default:
			// 飞书侧的 code/msg 原样透出：缺 im:chat 权限、未审核、chat_id 不存在都能被用户看懂。
			c.JSON(422, gin.H{"code": "SB-NOTIFY-1005", "message": err.Error()})
		}
		return
	}
	c.JSON(201, g)
}

func (h *Handler) deleteChatGroup(c *gin.Context) {
	p := getPrincipal(c)
	if err := h.Svc.DeleteChatGroup(c.Request.Context(), p.TenantID, c.Param("id")); err != nil {
		c.JSON(404, gin.H{"code": "SB-AUTHZ-1003", "message": "群不存在"})
		return
	}
	c.Status(204)
}

// listBindings 返回「我的 IM 身份」。
func (h *Handler) listBindings(c *gin.Context) {
	p := getPrincipal(c)
	list, err := h.Svc.ListMyBindings(c.Request.Context(), p.TenantID, p.MemberID)
	if err != nil {
		c.JSON(500, gin.H{"code": "SB-INTERNAL-0001", "message": err.Error()})
		return
	}
	c.JSON(200, list)
}

// internalNotifyMember 给单个成员发定向私聊（催办）。
// 未绑定 → 409 + SB-NOTIFY-1002（调用方据此报「对方未绑定 IM」，绝不改用群发）。
func (h *Handler) internalNotifyMember(c *gin.Context) {
	if h.InternalSecret == "" || c.GetHeader("X-SB-Internal") != h.InternalSecret {
		c.JSON(401, gin.H{"code": "SB-AUTHZ-1001", "message": "内部调用未授权"})
		return
	}
	var in struct {
		TenantID string `json:"tenant_id"`
		MemberID string `json:"member_id"`
		Title    string `json:"title"`
		Body     string `json:"body"`
		URL      string `json:"url"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(400, gin.H{"code": "SB-REQ-1001", "message": "请求体不是合法 JSON"})
		return
	}
	err := h.Svc.NotifyMember(c.Request.Context(), app.NotifyMemberInput{
		TenantID: in.TenantID, MemberID: in.MemberID, Title: in.Title, Body: in.Body, URL: in.URL,
	})
	if err != nil {
		status, code := 502, "SB-NOTIFY-1001"
		if errors.Is(err, domain.ErrNotFound) {
			status, code = 409, "SB-NOTIFY-1002"
		}
		c.JSON(status, gin.H{"code": code, "message": err.Error()})
		return
	}
	c.JSON(200, gin.H{"status": "sent"})
}

// internalBoundMembers 批量查绑定状态：{bound: [member_id...]}（未绑定的不出现）。
func (h *Handler) internalBoundMembers(c *gin.Context) {
	if h.InternalSecret == "" || c.GetHeader("X-SB-Internal") != h.InternalSecret {
		c.JSON(401, gin.H{"code": "SB-AUTHZ-1001", "message": "内部调用未授权"})
		return
	}
	var in struct {
		TenantID  string   `json:"tenant_id"`
		MemberIDs []string `json:"member_ids"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(400, gin.H{"code": "SB-REQ-1001", "message": "请求体不是合法 JSON"})
		return
	}
	bound, err := h.Svc.BoundMembers(c.Request.Context(), in.TenantID, in.MemberIDs)
	if err != nil {
		c.JSON(500, gin.H{"code": "SB-INTERNAL-0001", "message": err.Error()})
		return
	}
	c.JSON(200, gin.H{"bound": bound})
}
