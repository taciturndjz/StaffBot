// 追加路由：动态策略 / 多级审批 / 团队共享 / 收藏 / 资产交接 / 实名更名。
// 保持与既有 handlers.go 同一 package，不复制任何业务逻辑。

package http

import (
	"strconv"

	"github.com/gin-gonic/gin"

	"staffbot/services/control-plane/app"
	"staffbot/services/control-plane/domain"
)

// registerPublicTeamRoutes 注册「未登录也能读」的分组字典（注册页下拉必需，故挂公开组）。
func (h *Handler) registerPublicTeamRoutes(rg *gin.RouterGroup) {
	rg.GET("/teams", h.publicTeams)
}

func (h *Handler) registerGovernanceRoutes(authed *gin.RouterGroup, admin *gin.RouterGroup) {
	// 公开的 /teams 只给名称+人数；管理端用 /admin/teams 拿完整行（含 id/负责人）。
	admin.GET("/teams", h.listTeams)
	admin.POST("/teams", h.createTeam)
	admin.PUT("/teams/:id", h.updateTeam)
	admin.DELETE("/teams/:id", h.deleteTeam)
	admin.POST("/agents/:id/transfer-owner", h.transferEmployeeOwner)
	admin.POST("/agents/:id/restore", h.restoreEmployee)
	admin.PUT("/members/:id/team", h.setMemberTeam)

	authed.POST("/agents/:id/favorite", h.setFavorite)
	authed.PUT("/agents/:id/access", h.setAccessV2)
}

func (h *Handler) transferEmployeeOwner(c *gin.Context) {
	var in struct {
		NewOwnerID string `json:"new_owner_id"`
	}
	if err := decode(c, &in); err != nil {
		writeErr(c, app.Err(400, "SB-REQ-1001", "请求体不是合法 JSON"))
		return
	}
	if err := h.Svc.TransferEmployeeOwner(c.Request.Context(), principal(c), c.Param("id"), in.NewOwnerID); err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, gin.H{"ok": true})
}

func (h *Handler) restoreEmployee(c *gin.Context) {
	if err := h.Svc.RestoreEmployee(c.Request.Context(), principal(c), c.Param("id")); err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, gin.H{"ok": true})
}

func (h *Handler) setMemberTeam(c *gin.Context) {
	var in struct {
		TeamName   string `json:"team_name"`
		CreateTeam bool   `json:"create_team"`
	}
	if err := decode(c, &in); err != nil {
		writeErr(c, app.Err(400, "SB-REQ-1001", "请求体不是合法 JSON"))
		return
	}
	m, err := h.Svc.SetMemberTeam(c.Request.Context(), principal(c), c.Param("id"), in.TeamName, in.CreateTeam)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, memberJSON(*m))
}

func (h *Handler) setFavorite(c *gin.Context) {
	var in struct {
		Favorited bool `json:"favorited"`
	}
	if err := decode(c, &in); err != nil {
		writeErr(c, app.Err(400, "SB-REQ-1001", "请求体不是合法 JSON"))
		return
	}
	p := principal(c)
	on, at, count, err := h.Svc.SetFavorite(c.Request.Context(), p, c.Param("id"), in.Favorited, p.TenantID)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, gin.H{"favorited": on, "favorited_at": at, "favorite_count": count})
}

func (h *Handler) setAccessV2(c *gin.Context) {
	var in struct {
		VisibilityScope string            `json:"visibility_scope"`
		ACL             []domain.ACLEntry `json:"acl"`
	}
	if err := decode(c, &in); err != nil {
		writeErr(c, app.Err(400, "SB-REQ-1001", "请求体不是合法 JSON"))
		return
	}
	if err := h.Svc.SetEmployeeAccessV2(c.Request.Context(), principal(c), c.Param("id"), in.VisibilityScope, in.ACL); err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, gin.H{"ok": true})
}

// 兼容旧 listEmployees 的排序/作用域参数（前端旧版仍可工作）。
func listParams(c *gin.Context) (view, sortKey, order string) {
	view = c.DefaultQuery("view", "available")
	if c.Query("scope") != "" && view == "available" {
		view = c.Query("scope")
	}
	sortKey = c.Query("sort")
	order = c.Query("order")
	if order != "asc" {
		order = "desc"
	}
	_ = strconv.Itoa // 保留导入以防后续扩展
	return
}

/* ---------- 分组字典 ---------- */

func (h *Handler) publicTeams(c *gin.Context) {
	list, err := h.Svc.AnonymousTeams(c.Request.Context())
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, list)
}

func (h *Handler) listTeams(c *gin.Context) {
	list, err := h.Svc.ListTeams(c.Request.Context(), principal(c))
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, list)
}

func (h *Handler) createTeam(c *gin.Context) {
	var in app.TeamInput
	if err := decode(c, &in); err != nil {
		writeErr(c, app.Err(400, "SB-REQ-1001", "请求体不是合法 JSON"))
		return
	}
	t, err := h.Svc.CreateTeam(c.Request.Context(), principal(c), in)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(201, t)
}

func (h *Handler) updateTeam(c *gin.Context) {
	var in app.TeamInput
	if err := decode(c, &in); err != nil {
		writeErr(c, app.Err(400, "SB-REQ-1001", "请求体不是合法 JSON"))
		return
	}
	t, err := h.Svc.UpdateTeam(c.Request.Context(), principal(c), c.Param("id"), in)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, t)
}

func (h *Handler) deleteTeam(c *gin.Context) {
	var in struct {
		TransferTo string `json:"transfer_to"`
	}
	_ = decode(c, &in)
	if err := h.Svc.DeleteTeam(c.Request.Context(), principal(c), c.Param("id"), in.TransferTo); err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, gin.H{"ok": true})
}
