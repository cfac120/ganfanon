package handler

import (
	"net/http"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/cfac120/ganfanon/services/user-svc/internal/store"
	"github.com/gin-gonic/gin"
)

// CustomerHandler 客户列表/详情/换绑（U16/U17，RequireRole(sales, admin, senior_admin)；
// sales 仅见本人名下客户——数据范围与换绑归属校验在 service 层，handler 透传操作者身份）。
// customerSvc 窄接口定义见 user_handler.go（接口在使用处定义，两处共用）。
type CustomerHandler struct {
	customerSvc customerSvc
}

// NewCustomerHandler 构造 CustomerHandler。
func NewCustomerHandler(customerSvc customerSvc) *CustomerHandler {
	return &CustomerHandler{customerSvc: customerSvc}
}

// customerListQuery 客户列表查询参数：共享分页 + q 邮箱/姓名模糊搜索 +
// sales_id 按销售筛选（U16 筛选；仅对 admin/senior_admin 生效——sales 角色的
// 值由 service 层强制覆盖为本人，不可越权查看他人名下客户）。
type customerListQuery struct {
	middleware.PagingQuery
	Q       string `form:"q"`
	SalesID string `form:"sales_id"`
}

// List GET /api/v1/admin/customers（U16 分页列表）。
func (h *CustomerHandler) List(c *gin.Context) {
	var req customerListQuery
	if err := c.ShouldBindQuery(&req); err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("invalid pagination or filter parameters"))
		return
	}
	resp, err := h.customerSvc.ListCustomers(c.Request.Context(), store.CustomerQuery{
		Search:   req.Q,
		SalesID:  req.SalesID,
		Page:     req.Page,
		PageSize: req.PageSize,
	}, middleware.CtxUserID(c), middleware.CtxUserRole(c))
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, resp)
}

// Detail GET /api/v1/admin/customers/:id（U16 详情——基础信息，不含订单统计）。
func (h *CustomerHandler) Detail(c *gin.Context) {
	item, err := h.customerSvc.GetCustomer(c.Request.Context(), c.Param("id"), middleware.CtxUserID(c), middleware.CtxUserRole(c))
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, item)
}

type bindSalesReq struct {
	SalesID string `json:"sales_id" binding:"required"`
}

// BindSales PUT /api/v1/admin/customers/:id/sales（U17 换绑，仅 admin/senior_admin——
// sales 操作含本人名下客户在 service 层 403，GC8 归属校验）。
func (h *CustomerHandler) BindSales(c *gin.Context) {
	var req bindSalesReq
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("sales_id is required"))
		return
	}
	if err := h.customerSvc.BindSales(c.Request.Context(), c.Param("id"), req.SalesID, middleware.CtxUserID(c), middleware.CtxUserRole(c)); err != nil {
		respondError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}
