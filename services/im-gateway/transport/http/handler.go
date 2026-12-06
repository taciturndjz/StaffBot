package http

import (
	"encoding/json"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"

	"staffbot/kit/jwt"
	"staffbot/services/im-gateway/app"
	"staffbot/services/im-gateway/ports"
)

// Handler 是 im-gateway 的 HTTP 面（Gin）：入站 webhook + 控制台的渠道管理。
type Handler struct {
	Svc   *app.Service
	JWT   *jwt.Signer
	Authz ports.Authorizer
	// InternalSecret 保护 /im/v1/notify（只有 control-plane 能推通知）。
	InternalSecret string
}

// Register 将入站 Webhook 与控制台渠道路由挂载到 Gin 引擎。
func (h *Handler) Register(r *gin.Engine) {
	r.POST("/im/v1/webhook/:provider/:webhook_id", h.webhook)
	r.GET("/im/v1/webhook/:provider/:webhook_id", func(c *gin.Context) {
		// 部分平台的 URL 校验用 GET；真实校验仍在 POST 的 challenge 分支。
		c.String(http.StatusOK, "ok")
	})

	// 渠道管理归本服务（解环：control-plane 不再代理 /channels）。
	ch := r.Group("/api/console/v1/channels", h.authMiddleware())
	ch.GET("/catalog", h.channelCatalog)

	// 内部接口：控制面推送通知（共享密钥，不走用户 JWT）。
	r.POST("/im/v1/notify", h.internalNotify)
	// 内部接口：按成员定向私聊（催办用；渠道由 im 自己挑，cp 不碰渠道数据）
	r.POST("/im/v1/notify-member", h.internalNotifyMember)
	// 内部接口：批量查绑定状态（催办候选要标「未绑定」）
	r.POST("/im/v1/bindings/lookup", h.internalBoundMembers)

	// 「我的 IM 身份」：任何登录成员只能看自己的绑定。
	ch.GET("/bindings", h.listBindings)

	// 渠道治理动作（含群登记）统一要 channel.manage，避免普通成员删掉管理员的审批通知群。
	manage := ch.Group("", h.requireChannelManage())
	manage.GET("", h.listChannels)
	manage.POST("", h.upsertChannel)
	manage.PUT("/:id", h.upsertChannel)
	manage.DELETE("/:id", h.deleteChannel)
	manage.GET("/groups", h.listChatGroups)
	manage.POST("/groups", h.saveChatGroup)
	manage.POST("/groups/join", h.joinChatGroup)
	manage.DELETE("/groups/:id", h.deleteChatGroup)
	// 群 ↔ 部门绑定：群聊木桶作用域取「群的部门」而不是「提问人的部门」。
	// 路径刻意不叫 /:channel_id/groups —— 与上面的静态 /groups 在 gin 里是冲突路由。
	// 通配符必须叫 :id —— gin 同一层级不允许两个不同名的 wildcard（与上面的 /:id 冲突）。
	manage.GET("/:id/group-bindings", h.listChannelGroups)
	manage.PUT("/:id/group-bindings/:chat_id/team", h.bindGroupTeam)
}

func (h *Handler) webhook(c *gin.Context) {
	body, err := io.ReadAll(io.LimitReader(c.Request.Body, 1<<20))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "body read"})
		return
	}
	status, payload, _ := h.Svc.HandleWebhook(c.Request.Context(), c.Param("provider"), c.Param("webhook_id"), c.Request, body)
	c.PureJSON(status, payload)
}

func decodeJSON(c *gin.Context, dst any) error {
	return json.NewDecoder(io.LimitReader(c.Request.Body, 1<<20)).Decode(dst)
}
