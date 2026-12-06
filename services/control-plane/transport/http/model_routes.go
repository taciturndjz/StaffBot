package http

import (
	"github.com/gin-gonic/gin"

	"staffbot/services/control-plane/app"
)

func (h *Handler) registerModelRoutes(authed, admin *gin.RouterGroup) {
	authed.GET("/models/routes", h.listModelRoutes)
	// 自助：普通成员添加/管理「自己的」模型（BYOK）；企业管理员走同一接口建组织级路由。
	authed.POST("/models/routes", h.createModelRoute)
	authed.PUT("/models/routes/:id", h.updateModelRoute)
	authed.DELETE("/models/routes/:id", h.deleteModelRoute)
	authed.POST("/models/routes/:id/test", h.testModelRoute)

	// 管理面：全量列表（含 disabled 与个人路由的元数据）+ 使用范围矩阵。
	admin.GET("/model-routes", h.adminListModelRoutes)
	admin.POST("/model-routes", h.createModelRoute)
	admin.PUT("/model-routes/:id", h.updateModelRoute)
	admin.DELETE("/model-routes/:id", h.deleteModelRoute)
	admin.POST("/model-routes/:id/test", h.testModelRoute)
}

func (h *Handler) listModelRoutes(c *gin.Context) {
	list, err := h.Svc.ListModelRoutes(c.Request.Context(), principal(c))
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, list)
}

func (h *Handler) adminListModelRoutes(c *gin.Context) {
	list, err := h.Svc.AdminListModelRoutes(c.Request.Context(), principal(c))
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, list)
}

func (h *Handler) createModelRoute(c *gin.Context) {
	var in app.ModelRouteInput
	if err := decode(c, &in); err != nil {
		writeErr(c, app.Err(400, "SB-REQ-1001", "请求体不是合法 JSON"))
		return
	}
	v, err := h.Svc.SaveModelRoute(c.Request.Context(), principal(c), "", in)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(201, v)
}

func (h *Handler) updateModelRoute(c *gin.Context) {
	var in app.ModelRouteInput
	if err := decode(c, &in); err != nil {
		writeErr(c, app.Err(400, "SB-REQ-1001", "请求体不是合法 JSON"))
		return
	}
	v, err := h.Svc.SaveModelRoute(c.Request.Context(), principal(c), c.Param("id"), in)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, v)
}

func (h *Handler) deleteModelRoute(c *gin.Context) {
	if err := h.Svc.DeleteModelRoute(c.Request.Context(), principal(c), c.Param("id")); err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, gin.H{"ok": true})
}

func (h *Handler) testModelRoute(c *gin.Context) {
	res, err := h.Svc.TestModelRoute(c.Request.Context(), principal(c), c.Param("id"))
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, res)
}

// modelRouteScope 返回「使用范围」矩阵：团队勾选态由服务端算（全员可用才勾上），
// 前端只渲染，避免两边各推一遍规则导致勾选态与实际可用性不一致。
