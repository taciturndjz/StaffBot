package triggersvc

import (
	"github.com/gin-gonic/gin"
)

// 触发日志 / 定时预览的 HTTP 边缘。

// listTriggerLogs 返回定时任务的运行历史。
func (s *Service) listTriggerLogs(c *gin.Context) {
	tenant := c.GetHeader("X-SB-Tenant")
	limit := 50
	if v := c.Query("limit"); v != "" {
		if n, err := parseInt(v); err == nil {
			limit = n
		}
	}
	list, err := s.Store.ListTriggerLogs(c.Request.Context(), tenant, c.Query("source_id"), limit)
	if err != nil {
		c.JSON(500, gin.H{"code": "SB-INTERNAL-0001", "message": err.Error()})
		return
	}
	c.JSON(200, list)
}

// previewSchedule 把「自然语言 / 可视化周期」翻成 cron 并给出未来 3 次。
//
// 自然语言解析走确定性规则（不调模型）：定时任务是每天要跑的东西，
// 一次模型抖动就可能把「每工作日九点」解析成完全不同的时刻，代价远大于收益。
func (s *Service) previewSchedule(c *gin.Context) {
	var in struct {
		Text     string `json:"text"`
		Mode     string `json:"mode"`
		Cron     string `json:"cron"`
		Timezone string `json:"timezone"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(400, gin.H{"code": "SB-REQ-1001", "message": "请求体不是合法 JSON"})
		return
	}
	out := PreviewSchedule(in.Text, in.Mode, in.Cron, firstNonEmpty(in.Timezone, "UTC"), s.now())
	if out.Cron == "" {
		c.JSON(422, gin.H{"code": "SB-CP-1019", "message": "无法识别的定时描述"})
		return
	}
	c.JSON(200, out)
}

func parseInt(v string) (int, error) {
	n := 0
	for _, r := range v {
		if r < '0' || r > '9' {
			return 0, errBadInt
		}
		n = n*10 + int(r-'0')
	}
	return n, nil
}

var errBadInt = errInt("bad int")

type errInt string

func (e errInt) Error() string { return string(e) }
