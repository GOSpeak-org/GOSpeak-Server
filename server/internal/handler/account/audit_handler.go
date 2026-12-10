package account

import (
	"GOSpeak/internal/handler/shared"
	"time"

	"GOSpeak/internal/audit"
	"GOSpeak/internal/pkg"

	"github.com/gin-gonic/gin"
)

// AuditHandler 暴露审计日志的只读查询接口，供管理员审计追溯。
type AuditHandler struct {
	auditSvc *audit.Service
}

// NewAuditHandler 创建审计查询 handler。
func NewAuditHandler(auditSvc *audit.Service) *AuditHandler {
	return &AuditHandler{auditSvc: auditSvc}
}

// AuditMaxPage 是允许请求的最大页码。
// offset = (page-1)*page_size，page 无上限时超大值会把 int 乘溢出成负 OFFSET，
// 让请求报错或错误地返回第一页；这里同时限制页码并用 int64 计算。
const AuditMaxPage = 10000

// AuditPageBounds 把分页参数收敛到合法区间，并用 int64 计算 offset。
func AuditPageBounds(page, pageSize int) (int, int, int64) {
	if page <= 0 {
		page = 1
	}
	if page > AuditMaxPage {
		page = AuditMaxPage
	}
	if pageSize <= 0 || pageSize > audit.AuditMaxLimit {
		pageSize = audit.AuditDefaultLimit
	}
	return page, pageSize, int64(page-1) * int64(pageSize)
}

// List 分页查询审计日志。
// @Summary      查询审计日志
// @Description  管理员按动作/操作者/目标/时间范围过滤查询审计记录，仅可读
// @Tags         审计
// @Accept       json
// @Produce      json
// @Security     BearerAuth
// @Param        request  body      object{action=string,actor_uuid=string,target_type=string,target_id=string,start=string,end=string,page=int,page_size=int}  true  "查询条件"
// @Success      200      {object}  pkg.Response
// @Router       /audit/list [post]
func (h *AuditHandler) List(c *gin.Context) {
	var req struct {
		Action     string `json:"action"`
		ActorUUID  string `json:"actor_uuid"`
		TargetType string `json:"target_type"`
		TargetID   string `json:"target_id"`
		Start      string `json:"start"` // RFC3339
		End        string `json:"end"`   // RFC3339
		Page       int    `json:"page"`
		PageSize   int    `json:"page_size"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		pkg.Fail(c, pkg.INVALID_PARAMS, shared.InvalidBodyMsg)
		return
	}
	if req.Action != "" && !audit.IsValidAction(req.Action) {
		pkg.Fail(c, pkg.INVALID_PARAMS, "invalid action")
		return
	}
	if req.TargetType != "" && !audit.IsValidTargetType(req.TargetType) {
		pkg.Fail(c, pkg.INVALID_PARAMS, "invalid target_type")
		return
	}

	page, pageSize, offset := AuditPageBounds(req.Page, req.PageSize)

	q := audit.Query{
		Action:     req.Action,
		ActorUUID:  req.ActorUUID,
		TargetType: req.TargetType,
		TargetID:   req.TargetID,
		Limit:      pageSize,
		// page 已被 AuditMaxPage 限幅，int64 结果必然落在 int 安全范围。
		Offset: int(offset),
	}
	if req.Start != "" {
		t, err := time.Parse(time.RFC3339, req.Start)
		if err != nil {
			pkg.Fail(c, pkg.INVALID_PARAMS, "invalid start time format, want RFC3339")
			return
		}
		q.Start = &t
	}
	if req.End != "" {
		t, err := time.Parse(time.RFC3339, req.End)
		if err != nil {
			pkg.Fail(c, pkg.INVALID_PARAMS, "invalid end time format, want RFC3339")
			return
		}
		q.End = &t
	}

	logs, total, err := h.auditSvc.List(q)
	if err != nil {
		pkg.HandleError(c, err)
		return
	}

	pkg.Success(c, gin.H{
		"list":      logs,
		"total":     total,
		"page":      page,
		"page_size": pageSize,
	})
}
