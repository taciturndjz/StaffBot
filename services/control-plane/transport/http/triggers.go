package http

import (
	"strconv"

	"github.com/gin-gonic/gin"

	"staffbot/services/control-plane/app"
)

// H2：Webhook 触发器 / 触发历史 / 定时预览的 HTTP 边缘（业务在 app 层）。

func (h *Handler) listTriggerLogs(c *gin.Context) {
	limit, _ := strconv.Atoi(c.Query("limit"))
	list, err := h.Svc.TriggerLogs(c.Request.Context(), principal(c), c.Query("source_id"), limit)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, list)
}

func (h *Handler) previewSchedule(c *gin.Context) {
	var in struct {
		Text     string `json:"text"`
		Mode     string `json:"mode"`
		Cron     string `json:"cron"`
		Timezone string `json:"timezone"`
	}
	if err := decode(c, &in); err != nil {
		writeErr(c, app.Err(400, "SB-REQ-1001", "请求体不是合法 JSON"))
		return
	}
	out, err := h.Svc.PreviewSchedule(c.Request.Context(), principal(c), in.Text, in.Mode, in.Cron, in.Timezone)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(200, out)
}
