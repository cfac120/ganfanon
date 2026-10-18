package handler_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/user-svc/internal/handler"
	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
	"github.com/cfac120/ganfanon/services/user-svc/internal/service"
	"github.com/cfac120/ganfanon/services/user-svc/internal/store"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// mockSupplierSvc 实现 handler 包 supplierSvc 窄接口。
type mockSupplierSvc struct {
	listTagsFn  func(ctx context.Context, supplierID string) ([]model.SupplierTag, error)
	upsertTagFn func(ctx context.Context, supplierID, category string, qualityStandard int, operatorID string) ([]model.SupplierTag, error)
	deleteTagFn func(ctx context.Context, supplierID, category, operatorID string) ([]model.SupplierTag, error)
	listFn      func(ctx context.Context, q store.SupplierQuery) (*service.SupplierListResponse, error)
	getFn       func(ctx context.Context, supplierID string) (*service.SupplierItem, error)
	reviewFn    func(ctx context.Context, supplierID, action, reason, operatorID string) error
}

func (m *mockSupplierSvc) ListTags(ctx context.Context, supplierID string) ([]model.SupplierTag, error) {
	return m.listTagsFn(ctx, supplierID)
}
func (m *mockSupplierSvc) UpsertTag(ctx context.Context, supplierID, category string, qualityStandard int, operatorID string) ([]model.SupplierTag, error) {
	return m.upsertTagFn(ctx, supplierID, category, qualityStandard, operatorID)
}
func (m *mockSupplierSvc) DeleteTag(ctx context.Context, supplierID, category, operatorID string) ([]model.SupplierTag, error) {
	return m.deleteTagFn(ctx, supplierID, category, operatorID)
}
func (m *mockSupplierSvc) ListSuppliers(ctx context.Context, q store.SupplierQuery) (*service.SupplierListResponse, error) {
	return m.listFn(ctx, q)
}
func (m *mockSupplierSvc) GetSupplier(ctx context.Context, supplierID string) (*service.SupplierItem, error) {
	return m.getFn(ctx, supplierID)
}
func (m *mockSupplierSvc) Review(ctx context.Context, supplierID, action, reason, operatorID string) error {
	return m.reviewFn(ctx, supplierID, action, reason, operatorID)
}

func newSupplierHandler(m *mockSupplierSvc) *handler.SupplierHandler {
	return handler.NewSupplierHandler(m)
}

func tagParams(id string, extra ...gin.Param) gin.Params {
	p := gin.Params{{Key: "id", Value: id}}
	return append(p, extra...)
}

func TestSupplierHandler_TagList_Success(t *testing.T) {
	h := newSupplierHandler(&mockSupplierSvc{
		listTagsFn: func(ctx context.Context, supplierID string) ([]model.SupplierTag, error) {
			assert.Equal(t, "sup1", supplierID)
			return []model.SupplierTag{{ID: "t1", Category: "quality_standard", QualityStandard: model.QualityStandardISO9001}}, nil
		},
	})
	c, w := testutil.QueryContext(t, http.MethodGet, "/api/v1/admin/suppliers/sup1/tags")
	c.Params = tagParams("sup1")
	c.Set("user_id", "admin1")

	h.TagList(c)

	assert.Equal(t, http.StatusOK, w.Code)
	var resp []map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Len(t, resp, 1)
	assert.Equal(t, "t1", resp[0]["id"])
	assert.Equal(t, float64(2), resp[0]["quality_standard"])
}

func TestSupplierHandler_TagList_NotFound(t *testing.T) {
	h := newSupplierHandler(&mockSupplierSvc{
		listTagsFn: func(ctx context.Context, supplierID string) ([]model.SupplierTag, error) {
			return nil, apperr.ErrNotFound.WithMessage("供应商不存在")
		},
	})
	c, w := testutil.QueryContext(t, http.MethodGet, "/api/v1/admin/suppliers/ghost/tags")
	c.Params = tagParams("ghost")
	c.Set("user_id", "admin1")

	h.TagList(c)

	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestSupplierHandler_TagUpsert_Success(t *testing.T) {
	h := newSupplierHandler(&mockSupplierSvc{
		upsertTagFn: func(ctx context.Context, supplierID, category string, qualityStandard int, operatorID string) ([]model.SupplierTag, error) {
			assert.Equal(t, "sup1", supplierID)
			assert.Equal(t, "quality_standard", category)
			assert.Equal(t, model.QualityStandardLFGB, qualityStandard)
			assert.Equal(t, "admin1", operatorID)
			return []model.SupplierTag{{Category: category, QualityStandard: qualityStandard}}, nil
		},
	})
	c, w := testutil.JSONContext(t, http.MethodPut, "/api/v1/admin/suppliers/sup1/tags", `{"category":"quality_standard","quality_standard":5}`)
	c.Params = tagParams("sup1")
	c.Set("user_id", "admin1")

	h.TagUpsert(c)

	assert.Equal(t, http.StatusOK, w.Code)
	var resp []map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "quality_standard", resp[0]["category"])
}

func TestSupplierHandler_TagUpsert_InvalidQuality(t *testing.T) {
	h := newSupplierHandler(&mockSupplierSvc{})
	c, w := testutil.JSONContext(t, http.MethodPut, "/api/v1/admin/suppliers/sup1/tags", `{"category":"quality_standard","quality_standard":6}`)
	c.Params = tagParams("sup1")
	c.Set("user_id", "admin1")

	h.TagUpsert(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestSupplierHandler_TagUpsert_MissingCategory(t *testing.T) {
	h := newSupplierHandler(&mockSupplierSvc{})
	c, w := testutil.JSONContext(t, http.MethodPut, "/api/v1/admin/suppliers/sup1/tags", `{"quality_standard":1}`)
	c.Params = tagParams("sup1")
	c.Set("user_id", "admin1")

	h.TagUpsert(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestSupplierHandler_TagDelete_Success(t *testing.T) {
	h := newSupplierHandler(&mockSupplierSvc{
		deleteTagFn: func(ctx context.Context, supplierID, category, operatorID string) ([]model.SupplierTag, error) {
			assert.Equal(t, "sup1", supplierID)
			assert.Equal(t, "quality_standard", category)
			assert.Equal(t, "admin1", operatorID)
			return []model.SupplierTag{}, nil
		},
	})
	c, w := testutil.QueryContext(t, http.MethodDelete, "/api/v1/admin/suppliers/sup1/tags/quality_standard")
	c.Params = tagParams("sup1", gin.Param{Key: "category", Value: "quality_standard"})
	c.Set("user_id", "admin1")

	h.TagDelete(c)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, `[]`, w.Body.String())
}

func TestSupplierHandler_TagDelete_NotFound(t *testing.T) {
	h := newSupplierHandler(&mockSupplierSvc{
		deleteTagFn: func(ctx context.Context, supplierID, category, operatorID string) ([]model.SupplierTag, error) {
			return nil, apperr.ErrNotFound.WithMessage("供应商不存在")
		},
	})
	c, w := testutil.QueryContext(t, http.MethodDelete, "/api/v1/admin/suppliers/ghost/tags/quality_standard")
	c.Params = tagParams("ghost", gin.Param{Key: "category", Value: "quality_standard"})
	c.Set("user_id", "admin1")

	h.TagDelete(c)

	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestSupplierHandler_List_Success(t *testing.T) {
	h := newSupplierHandler(&mockSupplierSvc{
		listFn: func(ctx context.Context, q store.SupplierQuery) (*service.SupplierListResponse, error) {
			assert.Equal(t, store.SupplierQuery{Search: "瓷", Status: "pending_review", TagCategory: "quality_standard", Page: 1, PageSize: 20}, q)
			return &service.SupplierListResponse{Items: []service.SupplierItem{}, Total: 0, Page: 1, PageSize: 20}, nil
		},
	})
	c, w := testutil.QueryContext(t, http.MethodGet, "/api/v1/admin/suppliers?page=1&page_size=20&q=瓷&tag=quality_standard&status=pending_review")
	c.Set("user_id", "admin1")

	h.List(c)

	assert.Equal(t, http.StatusOK, w.Code)
	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Contains(t, resp, "items")
	assert.Contains(t, resp, "total")
}

// TestSupplierHandler_List_PageSizeUpperBoundDelegatedToService 锁分页上界的
// 归属：binding 只拦负值，page_size>100 由 service 层 db.Paginate 判（映射 400），
// handler 须把越界值原样透传。
func TestSupplierHandler_List_PageSizeUpperBoundDelegatedToService(t *testing.T) {
	var got store.SupplierQuery
	h := newSupplierHandler(&mockSupplierSvc{
		listFn: func(ctx context.Context, q store.SupplierQuery) (*service.SupplierListResponse, error) {
			got = q
			return &service.SupplierListResponse{}, nil
		},
	})
	c, w := testutil.QueryContext(t, http.MethodGet, "/api/v1/admin/suppliers?page_size=101")

	h.List(c)

	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, 101, got.PageSize, "上界不由 binding 拦，须原样透传给 service")
}

func TestSupplierHandler_Detail_Success(t *testing.T) {
	h := newSupplierHandler(&mockSupplierSvc{
		getFn: func(ctx context.Context, supplierID string) (*service.SupplierItem, error) {
			assert.Equal(t, "sup1", supplierID)
			return &service.SupplierItem{ID: "sup1", Name: "景德镇瓷业", Status: "active", Tags: []model.SupplierTag{{Category: "quality_standard"}}}, nil
		},
	})
	c, w := testutil.QueryContext(t, http.MethodGet, "/api/v1/admin/suppliers/sup1")
	c.Params = tagParams("sup1")
	c.Set("user_id", "admin1")

	h.Detail(c)

	assert.Equal(t, http.StatusOK, w.Code)
	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "sup1", resp["id"])
	tags, ok := resp["tags"].([]any)
	assert.True(t, ok, "详情应含能力标签")
	assert.Len(t, tags, 1)
}

func TestSupplierHandler_Detail_NotFound(t *testing.T) {
	h := newSupplierHandler(&mockSupplierSvc{
		getFn: func(ctx context.Context, supplierID string) (*service.SupplierItem, error) {
			return nil, apperr.ErrNotFound.WithMessage("供应商不存在")
		},
	})
	c, w := testutil.QueryContext(t, http.MethodGet, "/api/v1/admin/suppliers/ghost")
	c.Params = tagParams("ghost")
	c.Set("user_id", "admin1")

	h.Detail(c)

	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestSupplierHandler_Review_Approve(t *testing.T) {
	h := newSupplierHandler(&mockSupplierSvc{
		reviewFn: func(ctx context.Context, supplierID, action, reason, operatorID string) error {
			assert.Equal(t, "sup1", supplierID)
			assert.Equal(t, "approve", action)
			assert.Equal(t, "admin1", operatorID)
			return nil
		},
	})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/suppliers/sup1/approve", `{}`)
	c.Params = tagParams("sup1", gin.Param{Key: "action", Value: "approve"})
	c.Set("user_id", "admin1")

	h.Review(c)
	c.Writer.WriteHeaderNow()

	assert.Equal(t, http.StatusNoContent, w.Code)
}

func TestSupplierHandler_Review_Reject(t *testing.T) {
	h := newSupplierHandler(&mockSupplierSvc{
		reviewFn: func(ctx context.Context, supplierID, action, reason, operatorID string) error {
			assert.Equal(t, "reject", action)
			assert.Equal(t, "资质不全", reason)
			return nil
		},
	})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/suppliers/sup1/reject", `{"reason":"资质不全"}`)
	c.Params = tagParams("sup1", gin.Param{Key: "action", Value: "reject"})
	c.Set("user_id", "admin1")

	h.Review(c)
	c.Writer.WriteHeaderNow()

	assert.Equal(t, http.StatusNoContent, w.Code)
}

func TestSupplierHandler_Review_RejectMissingReason(t *testing.T) {
	h := newSupplierHandler(&mockSupplierSvc{})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/suppliers/sup1/reject", `{}`)
	c.Params = tagParams("sup1", gin.Param{Key: "action", Value: "reject"})
	c.Set("user_id", "admin1")

	h.Review(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestSupplierHandler_Review_InvalidAction(t *testing.T) {
	h := newSupplierHandler(&mockSupplierSvc{})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/suppliers/sup1/ban", `{}`)
	c.Params = tagParams("sup1", gin.Param{Key: "action", Value: "ban"})
	c.Set("user_id", "admin1")

	h.Review(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestSupplierHandler_Review_NotPending(t *testing.T) {
	h := newSupplierHandler(&mockSupplierSvc{
		reviewFn: func(ctx context.Context, supplierID, action, reason, operatorID string) error {
			return apperr.ErrFailedPrecondition.WithMessage("仅待审核供应商可审核")
		},
	})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/suppliers/sup1/approve", `{}`)
	c.Params = tagParams("sup1", gin.Param{Key: "action", Value: "approve"})
	c.Set("user_id", "admin1")

	h.Review(c)

	assert.Equal(t, http.StatusConflict, w.Code)
	code, _ := errBody(t, w)
	assert.Equal(t, apperr.ErrFailedPrecondition.Code, code)
}
