// Package triggersvc 是 trigger-svc 服务的装配点：Name、Port、路由都归它，cmd 只做一次调用。
package triggersvc

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"

	"staffbot/contracts/dsl"
	"staffbot/kit/bootstrap"
	"staffbot/kit/idgen"
)

const (
	Name = "trigger-svc"
	Port = 8085
)

// Service 持有本服务的依赖（由 cmd 装配）。
type Service struct {
	Store    *Store
	Sched    *Scheduler
	Internal string
	Log      *slog.Logger
	// Now 可注入（预览的时钟）。
	Now func() time.Time
	// RuntimeAddr 是 runtime gRPC 地址（定时触发调用 SubmitTurn）。
	RuntimeAddr string
}

// NewService 建立 pg 连接并装配调度器。
func NewService(ctx context.Context, dsn, internal string) (*Service, error) {
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, err
	}
	st := &Store{Pool: pool}
	svc := &Service{Store: st, Sched: &Scheduler{Store: st}, Internal: internal, Log: slog.Default(),
		Now: time.Now}
	return svc, nil
}

// Routes 返回本服务独享的 Gin 引擎；/healthz 由 bootstrap 统一注册。
func Routes(svc *Service) *gin.Engine {
	r := bootstrap.NewEngine(Name)
	g := r.Group("/api/trg/v1", svc.auth())
	g.GET("/schedules", svc.list)
	g.GET("/schedules/mine", svc.listMine)
	g.GET("/schedules/plaza", svc.listPlaza)
	g.PUT("/schedules/:id/visibility", svc.setVisibility)
	g.POST("/schedules/:id/clone", svc.clone)
	g.POST("/schedules", svc.upsert)
	g.PUT("/schedules/:id/status", svc.setStatus)
	g.DELETE("/schedules/:id", svc.delete)
	// 定时任务运行历史。
	g.GET("/triggers/logs", svc.listTriggerLogs)
	// 自然语言/可视化周期 → cron + 未来 3 次。
	g.POST("/schedules/preview", svc.previewSchedule)

	return r
}

// auth 用内网共享密钥保护（调用方是 control-plane）。
func (s *Service) auth() gin.HandlerFunc {
	return func(c *gin.Context) {
		if s.Internal == "" || c.GetHeader("X-SB-Internal") != s.Internal {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"code": "SB-AUTHZ-1001", "message": "内部调用未授权"})
			return
		}
		c.Next()
	}
}

type upsertReq struct {
	ID         string       `json:"id"`
	TenantID   string       `json:"tenant_id"`
	EmployeeID string       `json:"employee_id"`
	VersionID  string       `json:"version_id"`
	Prompt     string       `json:"prompt"`
	Status     string       `json:"status"`
	Title      string       `json:"title"`
	Visibility string       `json:"visibility"`
	Schedule   dsl.Schedule `json:"schedule"`
}

func (s *Service) list(c *gin.Context) {
	tenant := c.GetHeader("X-SB-Tenant")
	list, err := s.Store.List(c.Request.Context(), tenant, c.Query("employee_id"))
	if err != nil {
		c.JSON(500, gin.H{"code": "SB-INTERNAL-0001", "message": err.Error()})
		return
	}
	c.JSON(200, list)
}

func (s *Service) upsert(c *gin.Context) {
	var in upsertReq
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(400, gin.H{"code": "SB-REQ-1001", "message": "请求体不是合法 JSON"})
		return
	}
	if strings.TrimSpace(in.TenantID) == "" || strings.TrimSpace(in.EmployeeID) == "" {
		c.JSON(422, gin.H{"code": "SB-REQ-1002", "message": "tenant_id 与 employee_id 必填"})
		return
	}
	expr, err := in.Schedule.CronExpr()
	if err != nil {
		c.JSON(422, gin.H{"code": "SB-CP-1019", "message": "调度配置不合法：" + err.Error()})
		return
	}
	next, err := dsl.NextRunAt(expr, time.Now().UTC().Format(time.RFC3339), in.Schedule.Timezone)
	if err != nil {
		c.JSON(422, gin.H{"code": "SB-CP-1019", "message": "调度配置不合法：" + err.Error()})
		return
	}
	sch := Schedule{
		ID: in.ID, TenantID: in.TenantID, EmployeeID: in.EmployeeID, VersionID: in.VersionID,
		Mode: in.Schedule.Mode, Cron: expr, Timezone: firstNonEmpty(in.Schedule.Timezone, "UTC"),
		Prompt: in.Prompt, Status: firstNonEmpty(in.Status, "enabled"),
		NextRunAt: next.Format(time.RFC3339), CreatedBy: c.GetHeader("X-SB-Member"),
		Title: in.Title, Visibility: firstNonEmpty(in.Visibility, "private"),
	}
	if sch.ID == "" {
		sch.ID = idgen.New()
	}
	if err := s.Store.Upsert(c.Request.Context(), &sch); err != nil {
		c.JSON(500, gin.H{"code": "SB-INTERNAL-0001", "message": err.Error()})
		return
	}
	c.JSON(201, sch)
}

func (s *Service) setStatus(c *gin.Context) {
	var in struct {
		Status string `json:"status"`
	}
	if err := c.ShouldBindJSON(&in); err != nil || (in.Status != "enabled" && in.Status != "disabled") {
		c.JSON(422, gin.H{"code": "SB-REQ-1002", "message": "status 只能是 enabled/disabled"})
		return
	}
	if err := s.Store.SetStatus(c.Request.Context(), c.GetHeader("X-SB-Tenant"), c.Param("id"), in.Status); err != nil {
		c.JSON(404, gin.H{"code": "SB-AUTHZ-1003", "message": "任务不存在"})
		return
	}
	c.JSON(200, gin.H{"status": in.Status})
}

func (s *Service) delete(c *gin.Context) {
	if err := s.Store.Delete(c.Request.Context(), c.GetHeader("X-SB-Tenant"), c.Param("id")); err != nil {
		c.JSON(404, gin.H{"code": "SB-AUTHZ-1003", "message": "任务不存在"})
		return
	}
	c.Status(204)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func (s *Service) listPlaza(c *gin.Context) {
	list, err := s.Store.ListScoped(c.Request.Context(), c.GetHeader("X-SB-Tenant"), "", "public")
	if err != nil {
		c.JSON(500, gin.H{"code": "SB-INTERNAL-0001", "message": err.Error()})
		return
	}
	c.JSON(200, list)
}

func (s *Service) listMine(c *gin.Context) {
	list, err := s.Store.ListScoped(c.Request.Context(), c.GetHeader("X-SB-Tenant"), c.GetHeader("X-SB-Member"), "mine")
	if err != nil {
		c.JSON(500, gin.H{"code": "SB-INTERNAL-0001", "message": err.Error()})
		return
	}
	c.JSON(200, list)
}

func (s *Service) setVisibility(c *gin.Context) {
	var in struct {
		Visibility string `json:"visibility"`
	}
	if err := c.ShouldBindJSON(&in); err != nil || (in.Visibility != "public" && in.Visibility != "private") {
		c.JSON(422, gin.H{"code": "SB-REQ-1002", "message": "visibility 只能是 public | private"})
		return
	}
	if err := s.Store.SetVisibility(c.Request.Context(), c.GetHeader("X-SB-Tenant"), c.GetHeader("X-SB-Member"),
		c.Param("id"), in.Visibility); err != nil {
		c.JSON(404, gin.H{"code": "SB-AUTHZ-1003", "message": "任务不存在或不是你的"})
		return
	}
	c.JSON(200, gin.H{"ok": true, "visibility": in.Visibility})
}

func (s *Service) clone(c *gin.Context) {
	var in struct {
		EmployeeID string `json:"employee_id"`
	}
	if err := c.ShouldBindJSON(&in); err != nil || strings.TrimSpace(in.EmployeeID) == "" {
		c.JSON(422, gin.H{"code": "SB-REQ-1002", "message": "employee_id 必填"})
		return
	}
	src, err := s.Store.Get(c.Request.Context(), c.GetHeader("X-SB-Tenant"), c.Param("id"))
	if err != nil {
		c.JSON(404, gin.H{"code": "SB-AUTHZ-1003", "message": "任务不存在"})
		return
	}
	at, err := dsl.NextRunAt(src.Cron, time.Now().UTC().Format(time.RFC3339), src.Timezone)
	if err != nil {
		c.JSON(422, gin.H{"code": "SB-TRG-1001", "message": "cron 不合法：" + err.Error()})
		return
	}
	out, err := s.Store.Clone(c.Request.Context(), c.GetHeader("X-SB-Tenant"), c.GetHeader("X-SB-Member"),
		c.Param("id"), in.EmployeeID, idgen.New(), at)
	if err != nil {
		c.JSON(404, gin.H{"code": "SB-AUTHZ-1003", "message": "任务不存在或不可复制"})
		return
	}
	c.JSON(201, out)
}

// now 是注入时钟（测试固定时间用）。
func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}
