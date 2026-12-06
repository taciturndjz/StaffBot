package http

import (
	"errors"

	"github.com/gin-gonic/gin"

	"staffbot/kit/jwt"
	"staffbot/services/im-gateway/domain"
	"staffbot/services/im-gateway/ports"
)

const channelsPrincipalKey = "staffbot.channels.principal"

// channelsPrincipal 是控制台 Token 解析出的最小身份。
type channelsPrincipal struct {
	TenantID  string
	MemberID  string
	Roles     []string
	PermEpoch int64
}

// authMiddleware 校验控制台 JWT（与控制面同一 secret），失败一律 401。
func (h *Handler) authMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		claims, err := h.JWT.Verify(jwt.Bearer(c.GetHeader("Authorization")))
		if err != nil {
			c.AbortWithStatusJSON(401, gin.H{"code": "SB-AUTH-1002", "message": "登录已失效：" + err.Error()})
			return
		}
		c.Set(channelsPrincipalKey, channelsPrincipal{
			TenantID: claims.Tid, MemberID: claims.Sub, Roles: claims.Roles, PermEpoch: claims.Epoch,
		})
		c.Next()
	}
}

func getPrincipal(c *gin.Context) channelsPrincipal {
	v, _ := c.Get(channelsPrincipalKey)
	p, _ := v.(channelsPrincipal)
	return p
}

// requireChannelManage 单向调用 control-plane 的 AuthzService（fail-closed）。
func (h *Handler) requireChannelManage() gin.HandlerFunc {
	return func(c *gin.Context) {
		p := getPrincipal(c)
		ok, reason, err := h.Authz.Check(c.Request.Context(), ports.Principal{
			TenantID: p.TenantID, MemberID: p.MemberID, Roles: p.Roles, PermEpoch: p.PermEpoch,
		}, "channel.manage", "", "")
		if err != nil {
			h.Svc.Log.Error("authz unavailable", "member", p.MemberID, "err", err)
			c.AbortWithStatusJSON(503, gin.H{"code": "SB-IM-1002", "message": "鉴权服务不可用，请稍后重试"})
			return
		}
		if !ok {
			h.Svc.Log.Info("channel authz denied", "member", p.MemberID, "reason", reason)
			c.AbortWithStatusJSON(403, gin.H{"code": "SB-AUTHZ-1002", "message": "无权管理渠道"})
			return
		}
		c.Next()
	}
}

// listChannels 是管理员渠道列表（需要 channel.manage）。
func (h *Handler) listChannels(c *gin.Context) {
	p := getPrincipal(c)
	list, err := h.Svc.ListChannels(c.Request.Context(), p.TenantID)
	if err != nil {
		c.PureJSON(500, gin.H{"code": "SB-IM-1003", "message": err.Error()})
		return
	}
	out := make([]map[string]any, 0, len(list))
	for i := range list {
		out = append(out, h.channelJSON(&list[i]))
	}
	c.PureJSON(200, out)
}

// channelCatalog 是只读渠道目录：任何登录成员可见（员工绑定渠道用，不含凭据）。
func (h *Handler) channelCatalog(c *gin.Context) {
	p := getPrincipal(c)
	list, err := h.Svc.ListChannels(c.Request.Context(), p.TenantID)
	if err != nil {
		c.PureJSON(500, gin.H{"code": "SB-IM-1003", "message": err.Error()})
		return
	}
	out := make([]map[string]any, 0, len(list))
	for i := range list {
		if list[i].Status == "active" {
			out = append(out, h.channelJSON(&list[i]))
		}
	}
	c.PureJSON(200, out)
}

// upsertChannel 处理 POST /channels 与 PUT /channels/:id（部分更新只改 status 时保留密文）。
func (h *Handler) upsertChannel(c *gin.Context) {
	p := getPrincipal(c)
	var in struct {
		ChannelID        string `json:"channel_id"`
		Provider         string `json:"provider"`
		ProviderTenantID string `json:"provider_tenant_id"`
		Status           string `json:"status"`
		CredentialsJSON  string `json:"credentials_json"`
	}
	if err := decodeJSON(c, &in); err != nil {
		c.PureJSON(400, gin.H{"code": "SB-REQ-1001", "message": "请求体不是合法 JSON"})
		return
	}
	if id := c.Param("id"); id != "" {
		in.ChannelID = id
	}
	ch, err := h.Svc.UpsertChannel(c.Request.Context(), ports.ChannelUpsert{
		TenantID: p.TenantID, ChannelID: in.ChannelID, Provider: in.Provider,
		ProviderTenantID: in.ProviderTenantID, Status: in.Status, CredentialsJSON: in.CredentialsJSON,
	})
	if err != nil {
		c.PureJSON(422, gin.H{"code": "SB-IM-1002", "message": err.Error()})
		return
	}
	c.PureJSON(200, h.channelJSON(ch))
}

// deleteChannel 删除渠道（管理员能力）：渠道与其派生数据一起清理。
func (h *Handler) deleteChannel(c *gin.Context) {
	p := getPrincipal(c)
	if err := h.Svc.DeleteChannel(c.Request.Context(), p.TenantID, c.Param("id")); err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			c.PureJSON(404, gin.H{"code": "SB-AUTHZ-1003", "message": "渠道不存在"})
			return
		}
		c.PureJSON(500, gin.H{"code": "SB-IM-1001", "message": err.Error()})
		return
	}
	c.PureJSON(200, gin.H{"ok": true})
}

// channelJSON 与 openapi Channel schema 对齐；webhook_url 由本服务拼装（含 webhook_id）。
func (h *Handler) channelJSON(c *domain.Channel) map[string]any {
	return map[string]any{
		"channel_id": c.ID, "tenant_id": c.TenantID, "provider": c.Provider,
		"provider_tenant_id": c.ProviderTenantID, "webhook_id": c.WebhookID,
		"webhook_url": h.Svc.WebhookURL(c), "status": c.Status,
		"masked_credentials": "***", "updated_at": c.UpdatedAt,
	}
}
