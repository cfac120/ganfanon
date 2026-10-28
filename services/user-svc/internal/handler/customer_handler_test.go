package handler_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/user-svc/internal/handler"
	"github.com/cfac120/ganfanon/services/user-svc/internal/service"
	"github.com/cfac120/ganfanon/services/user-svc/internal/store"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newCustomerHandler(m *mockCustomerSvc) *handler.CustomerHandler {
	return handler.NewCustomerHandler(m)
}

func TestCustomerHandler_List_SearchFilterPaginate(t *testing.T) {
	h := newCustomerHandler(&mockCustomerSvc{
		listFn: func(ctx context.Context, q store.CustomerQuery, operatorID, operatorRole string) (*service.CustomerListResponse, error) {
			assert.Equal(t, store.CustomerQuery{Search: "王", Page: 1, PageSize: 25}, q)
			return &service.CustomerListResponse{Items: []service.CustomerItem{}, Total: 0, Page: 1, PageSize: 25}, nil
		},
	})
	c, w := testutil.QueryContext(t, http.MethodGet, "/api/v1/admin/customers?page=1&page_size=25&q=王")
	c.Set("user_id", "admin1")
	c.Set("role", "admin")

	h.List(c)

	assert.Equal(t, http.StatusOK, w.Code)
	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Contains(t, resp, "items")
	assert.Equal(t, float64(25), resp["page_size"])
}

func TestCustomerHandler_List_SalesScoped(t *testing.T) {
	h := newCustomerHandler(&mockCustomerSvc{
		listFn: func(ctx context.Context, q store.CustomerQuery, operatorID, operatorRole string) (*service.CustomerListResponse, error) {
			// sales 角色：service 收到操作者身份，数据范围过滤在 service 层
			assert.Equal(t, "sales1", operatorID)
			assert.Equal(t, "sales", operatorRole)
			return &service.CustomerListResponse{Items: []service.CustomerItem{}, Total: 0, Page: 1, PageSize: 20}, nil
		},
	})
	c, w := testutil.QueryContext(t, http.MethodGet, "/api/v1/admin/customers")
	c.Set("user_id", "sales1")
	c.Set("role", "sales")

	h.List(c)

	assert.Equal(t, http.StatusOK, w.Code)
}

// TestCustomerHandler_List_PageSizeUpperBoundDelegatedToService 锁分页上界的
// 归属：binding 只拦负值，page_size>100 由 service 层 db.Paginate 判（映射 400），
// handler 须把越界值原样透传。
func TestCustomerHandler_List_PageSizeUpperBoundDelegatedToService(t *testing.T) {
	var got store.CustomerQuery
	h := newCustomerHandler(&mockCustomerSvc{
		listFn: func(ctx context.Context, q store.CustomerQuery, operatorID, operatorRole string) (*service.CustomerListResponse, error) {
			got = q
			return &service.CustomerListResponse{}, nil
		},
	})
	c, w := testutil.QueryContext(t, http.MethodGet, "/api/v1/admin/customers?page_size=101")

	h.List(c)

	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, 101, got.PageSize, "上界不由 binding 拦，须原样透传给 service")
}

func TestCustomerHandler_Detail_BasicOnly(t *testing.T) {
	h := newCustomerHandler(&mockCustomerSvc{
		getFn: func(ctx context.Context, customerID, operatorID, operatorRole string) (*service.CustomerItem, error) {
			assert.Equal(t, "c1", customerID)
			return &service.CustomerItem{UserID: "c1", Email: "a@b.com", Name: "张三", Status: "active", Country: "CN", RegionID: 1}, nil
		},
	})
	c, w := testutil.QueryContext(t, http.MethodGet, "/api/v1/admin/customers/c1")
	c.Params = gin.Params{{Key: "id", Value: "c1"}}
	c.Set("user_id", "admin1")
	c.Set("role", "admin")

	h.Detail(c)

	assert.Equal(t, http.StatusOK, w.Code)
	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "c1", resp["user_id"])
	assert.Equal(t, "a@b.com", resp["email"])
	// 基础信息 + sales_id/country/region，不含订单统计字段
	assert.Contains(t, resp, "sales_id")
	assert.Contains(t, resp, "country")
	assert.Contains(t, resp, "region_id")
	assert.NotContains(t, resp, "orders")
	assert.NotContains(t, resp, "order_count")
	assert.NotContains(t, resp, "total_amount")
}

func TestCustomerHandler_Detail_NotFound(t *testing.T) {
	h := newCustomerHandler(&mockCustomerSvc{
		getFn: func(ctx context.Context, customerID, operatorID, operatorRole string) (*service.CustomerItem, error) {
			return nil, apperr.ErrNotFound.WithMessage("客户不存在")
		},
	})
	c, w := testutil.QueryContext(t, http.MethodGet, "/api/v1/admin/customers/ghost")
	c.Params = gin.Params{{Key: "id", Value: "ghost"}}
	c.Set("user_id", "admin1")
	c.Set("role", "admin")

	h.Detail(c)

	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestCustomerHandler_Detail_SalesForbidden(t *testing.T) {
	h := newCustomerHandler(&mockCustomerSvc{
		getFn: func(ctx context.Context, customerID, operatorID, operatorRole string) (*service.CustomerItem, error) {
			return nil, apperr.ErrForbidden.WithMessage("非本人名下客户")
		},
	})
	c, w := testutil.QueryContext(t, http.MethodGet, "/api/v1/admin/customers/c1")
	c.Params = gin.Params{{Key: "id", Value: "c1"}}
	c.Set("user_id", "sales1")
	c.Set("role", "sales")

	h.Detail(c)

	assert.Equal(t, http.StatusForbidden, w.Code)
}

func TestCustomerHandler_BindSales_Success(t *testing.T) {
	h := newCustomerHandler(&mockCustomerSvc{
		bindSalesFn: func(ctx context.Context, customerID, salesID, operatorID, operatorRole string) (*service.CustomerItem, error) {
			assert.Equal(t, "c1", customerID)
			assert.Equal(t, "sales9", salesID)
			assert.Equal(t, "admin1", operatorID)
			assert.Equal(t, "admin", operatorRole)
			return &service.CustomerItem{UserID: customerID, SalesID: &salesID}, nil
		},
	})
	c, w := testutil.JSONContext(t, http.MethodPut, "/api/v1/admin/customers/c1/sales", `{"sales_id":"sales9"}`)
	c.Params = gin.Params{{Key: "id", Value: "c1"}}
	c.Set("user_id", "admin1")
	c.Set("role", "admin")

	h.BindSales(c)

	assert.Equal(t, http.StatusOK, w.Code)
	var body map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.Equal(t, "sales9", body["sales_id"], "成功 200 必须携带 U16 客户详情响应体")
}

func TestCustomerHandler_BindSales_SalesForbidden(t *testing.T) {
	// 换绑仅 admin/senior_admin：sales 角色在 service 层被拒（含本人名下客户，U17 修订口径）
	h := newCustomerHandler(&mockCustomerSvc{
		bindSalesFn: func(ctx context.Context, customerID, salesID, operatorID, operatorRole string) (*service.CustomerItem, error) {
			return nil, apperr.ErrForbidden.WithMessage("销售无权换绑")
		},
	})
	c, w := testutil.JSONContext(t, http.MethodPut, "/api/v1/admin/customers/c1/sales", `{"sales_id":"sales9"}`)
	c.Params = gin.Params{{Key: "id", Value: "c1"}}
	c.Set("user_id", "sales1")
	c.Set("role", "sales")

	h.BindSales(c)

	assert.Equal(t, http.StatusForbidden, w.Code)
}

func TestCustomerHandler_BindSales_InvalidTarget(t *testing.T) {
	h := newCustomerHandler(&mockCustomerSvc{
		bindSalesFn: func(ctx context.Context, customerID, salesID, operatorID, operatorRole string) (*service.CustomerItem, error) {
			return nil, apperr.ErrInvalidParam.WithMessage("目标销售非启用状态")
		},
	})
	c, w := testutil.JSONContext(t, http.MethodPut, "/api/v1/admin/customers/c1/sales", `{"sales_id":"ghost"}`)
	c.Params = gin.Params{{Key: "id", Value: "c1"}}
	c.Set("user_id", "admin1")
	c.Set("role", "admin")

	h.BindSales(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestCustomerHandler_BindSales_MissingSalesID(t *testing.T) {
	h := newCustomerHandler(&mockCustomerSvc{})
	c, w := testutil.JSONContext(t, http.MethodPut, "/api/v1/admin/customers/c1/sales", `{}`)
	c.Params = gin.Params{{Key: "id", Value: "c1"}}
	c.Set("user_id", "admin1")
	c.Set("role", "admin")

	h.BindSales(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}
