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
	upsertTagFn func(ctx context.Context, supplierID, category string, qualityStandard int, operatorID string) ([]model.SupplierTag, error)
	deleteTagFn func(ctx context.Context, supplierID, category, operatorID string) ([]model.SupplierTag, error)
	listFn      func(ctx context.Context, q store.SupplierQuery) (*service.SupplierListResponse, error)
	getFn       func(ctx context.Context, supplierID string) (*service.SupplierItem, error)
	editFn      func(ctx context.Context, supplierID string, req service.SupplierUpdateReq, operatorID string) (*service.SupplierItem, error)
	setStatusFn func(ctx context.Context, supplierID, status, operatorID string) error
	reviewFn    func(ctx context.Context, supplierID, action, reason, operatorID string) error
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
func (m *mockSupplierSvc) Edit(ctx context.Context, supplierID string, req service.SupplierUpdateReq, operatorID string) (*service.SupplierItem, error) {
	return m.editFn(ctx, supplierID, req, operatorID)
}
func (m *mockSupplierSvc) SetStatus(ctx context.Context, supplierID, status, operatorID string) error {
	return m.setStatusFn(ctx, supplierID, status, operatorID)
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

func TestSupplierHandler_TagUpsert_Success(t *testing.T) {
	h := newSupplierHandler(&mockSupplierSvc{
		upsertTagFn: func(ctx context.Context, supplierID, category string, qualityStandard int, operatorID string) ([]model.SupplierTag, error) {
			assert.Equal(t, "sup1", supplierID)
			assert.Equal(t, "porcelain", category)
			assert.Equal(t, model.QualityStandardLFGB, qualityStandard)
			assert.Equal(t, "admin1", operatorID)
			return []model.SupplierTag{{Category: category, QualityStandard: qualityStandard}}, nil
		},
	})
	c, w := testutil.JSONContext(t, http.MethodPut, "/api/v1/admin/suppliers/sup1/tags", `{"category":"porcelain","quality_standard":5}`)
	c.Params = tagParams("sup1")
	c.Set("user_id", "admin1")

	h.TagUpsert(c)

	assert.Equal(t, http.StatusOK, w.Code)
	var resp struct {
		Tags []map[string]any `json:"tags"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Len(t, resp.Tags, 1)
	assert.Equal(t, "porcelain", resp.Tags[0]["category"])
}

// TestSupplierHandler_TagUpsert_NoneValid quality_standard=0（NONE）是合法值：
// 指针 binding required 不得把 0 误判为缺失（U9）。
func TestSupplierHandler_TagUpsert_NoneValid(t *testing.T) {
	h := newSupplierHandler(&mockSupplierSvc{
		upsertTagFn: func(ctx context.Context, supplierID, category string, qualityStandard int, operatorID string) ([]model.SupplierTag, error) {
			assert.Equal(t, model.QualityStandardNone, qualityStandard)
			return []model.SupplierTag{}, nil
		},
	})
	c, w := testutil.JSONContext(t, http.MethodPut, "/api/v1/admin/suppliers/sup1/tags", `{"category":"porcelain","quality_standard":0}`)
	c.Params = tagParams("sup1")
	c.Set("user_id", "admin1")

	h.TagUpsert(c)

	assert.Equal(t, http.StatusOK, w.Code)
}

func TestSupplierHandler_TagUpsert_InvalidQuality(t *testing.T) {
	h := newSupplierHandler(&mockSupplierSvc{})
	c, w := testutil.JSONContext(t, http.MethodPut, "/api/v1/admin/suppliers/sup1/tags", `{"category":"porcelain","quality_standard":6}`)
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
			assert.Equal(t, "porcelain", category)
			assert.Equal(t, "admin1", operatorID)
			return []model.SupplierTag{}, nil
		},
	})
	c, w := testutil.QueryContext(t, http.MethodDelete, "/api/v1/admin/suppliers/sup1/tags/porcelain")
	c.Params = tagParams("sup1", gin.Param{Key: "category", Value: "porcelain"})
	c.Set("user_id", "admin1")

	h.TagDelete(c)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, `{"tags":[]}`, w.Body.String())
}

func TestSupplierHandler_TagDelete_NotFound(t *testing.T) {
	h := newSupplierHandler(&mockSupplierSvc{
		deleteTagFn: func(ctx context.Context, supplierID, category, operatorID string) ([]model.SupplierTag, error) {
			return nil, apperr.ErrNotFound.WithMessage("供应商不存在")
		},
	})
	c, w := testutil.QueryContext(t, http.MethodDelete, "/api/v1/admin/suppliers/ghost/tags/porcelain")
	c.Params = tagParams("ghost", gin.Param{Key: "category", Value: "porcelain"})
	c.Set("user_id", "admin1")

	h.TagDelete(c)

	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestSupplierHandler_List_Success(t *testing.T) {
	h := newSupplierHandler(&mockSupplierSvc{
		listFn: func(ctx context.Context, q store.SupplierQuery) (*service.SupplierListResponse, error) {
			assert.Equal(t, store.SupplierQuery{Search: "瓷", Status: "pending_review", RegionID: 2, TagCategory: "porcelain", Page: 1, PageSize: 20}, q)
			return &service.SupplierListResponse{Items: []service.SupplierItem{}, Total: 0, Page: 1, PageSize: 20}, nil
		},
	})
	// §9.1 L989：q / status / region_id / category（原 tag 参数名收敛为 category）
	c, w := testutil.QueryContext(t, http.MethodGet, "/api/v1/admin/suppliers?page=1&page_size=20&q=瓷&category=porcelain&status=pending_review&region_id=2")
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
			return &service.SupplierItem{UserID: "sup1", Name: "景德镇瓷业", Status: "active", Tags: []model.SupplierTag{{Category: "porcelain"}}}, nil
		},
	})
	c, w := testutil.QueryContext(t, http.MethodGet, "/api/v1/admin/suppliers/sup1")
	c.Params = tagParams("sup1")
	c.Set("user_id", "admin1")

	h.Detail(c)

	assert.Equal(t, http.StatusOK, w.Code)
	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "sup1", resp["user_id"])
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

// --- U19 编辑 / 状态 ---

// TestSupplierHandler_Edit_Success PUT /:id 局部更新（指针字段透传，nil=不变更），
// 成功 200 + 编辑后详情结构。
func TestSupplierHandler_Edit_Success(t *testing.T) {
	h := newSupplierHandler(&mockSupplierSvc{
		editFn: func(ctx context.Context, supplierID string, req service.SupplierUpdateReq, operatorID string) (*service.SupplierItem, error) {
			assert.Equal(t, "sup1", supplierID)
			assert.Equal(t, "admin1", operatorID)
			require.NotNil(t, req.Name)
			assert.Equal(t, "新名字", *req.Name)
			require.NotNil(t, req.RegionID)
			assert.Equal(t, 3, *req.RegionID)
			assert.Nil(t, req.Country, "未携字段必须为 nil")
			return &service.SupplierItem{UserID: "sup1", Name: "新名字"}, nil
		},
	})
	c, w := testutil.JSONContext(t, http.MethodPut, "/api/v1/admin/suppliers/sup1", `{"name":"新名字","region_id":3}`)
	c.Params = tagParams("sup1")
	c.Set("user_id", "admin1")

	h.Edit(c)

	assert.Equal(t, http.StatusOK, w.Code)
	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "新名字", resp["name"])
}

func TestSupplierHandler_Edit_NotFound(t *testing.T) {
	h := newSupplierHandler(&mockSupplierSvc{
		editFn: func(ctx context.Context, supplierID string, req service.SupplierUpdateReq, operatorID string) (*service.SupplierItem, error) {
			return nil, apperr.ErrNotFound.WithMessage("供应商不存在")
		},
	})
	c, w := testutil.JSONContext(t, http.MethodPut, "/api/v1/admin/suppliers/ghost", `{"name":"x"}`)
	c.Params = tagParams("ghost")
	c.Set("user_id", "admin1")

	h.Edit(c)

	assert.Equal(t, http.StatusNotFound, w.Code)
}

// TestSupplierHandler_SetStatus POST /:id/status + {status} 二值；pending_review
// 不在枚举内（binding 拦 400，E10 ⑫ 的 409 走 service 层复查）。
func TestSupplierHandler_SetStatus(t *testing.T) {
	t.Run("禁用", func(t *testing.T) {
		h := newSupplierHandler(&mockSupplierSvc{
			setStatusFn: func(ctx context.Context, supplierID, status, operatorID string) error {
				assert.Equal(t, "sup1", supplierID)
				assert.Equal(t, "disabled", status)
				return nil
			},
		})
		c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/suppliers/sup1/status", `{"status":"disabled"}`)
		c.Params = tagParams("sup1")
		c.Set("user_id", "admin1")

		h.SetStatus(c)
		c.Writer.WriteHeaderNow()

		assert.Equal(t, http.StatusNoContent, w.Code)
	})

	t.Run("启用", func(t *testing.T) {
		h := newSupplierHandler(&mockSupplierSvc{
			setStatusFn: func(ctx context.Context, supplierID, status, operatorID string) error {
				assert.Equal(t, "active", status)
				return nil
			},
		})
		c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/suppliers/sup1/status", `{"status":"active"}`)
		c.Params = tagParams("sup1")
		c.Set("user_id", "admin1")

		h.SetStatus(c)
		c.Writer.WriteHeaderNow()

		assert.Equal(t, http.StatusNoContent, w.Code)
	})

	t.Run("pending_review 拒绝", func(t *testing.T) {
		h := newSupplierHandler(&mockSupplierSvc{})
		c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/suppliers/sup1/status", `{"status":"pending_review"}`)
		c.Params = tagParams("sup1")
		c.Set("user_id", "admin1")

		h.SetStatus(c)

		assert.Equal(t, http.StatusBadRequest, w.Code)
	})

	t.Run("状态缺失", func(t *testing.T) {
		h := newSupplierHandler(&mockSupplierSvc{})
		c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/suppliers/sup1/status", `{}`)
		c.Params = tagParams("sup1")
		c.Set("user_id", "admin1")

		h.SetStatus(c)

		assert.Equal(t, http.StatusBadRequest, w.Code)
	})
}

// --- U20 审核 ---

func TestSupplierHandler_Approve(t *testing.T) {
	h := newSupplierHandler(&mockSupplierSvc{
		reviewFn: func(ctx context.Context, supplierID, action, reason, operatorID string) error {
			assert.Equal(t, "sup1", supplierID)
			assert.Equal(t, "approve", action)
			assert.Empty(t, reason, "approve 不携原因")
			assert.Equal(t, "admin1", operatorID)
			return nil
		},
	})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/suppliers/sup1/approve", `{}`)
	c.Params = tagParams("sup1")
	c.Set("user_id", "admin1")

	h.Approve(c)
	c.Writer.WriteHeaderNow()

	assert.Equal(t, http.StatusNoContent, w.Code)
}

func TestSupplierHandler_Reject(t *testing.T) {
	h := newSupplierHandler(&mockSupplierSvc{
		reviewFn: func(ctx context.Context, supplierID, action, reason, operatorID string) error {
			assert.Equal(t, "reject", action)
			assert.Equal(t, "资质不全", reason)
			return nil
		},
	})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/suppliers/sup1/reject", `{"reason":"资质不全"}`)
	c.Params = tagParams("sup1")
	c.Set("user_id", "admin1")

	h.Reject(c)
	c.Writer.WriteHeaderNow()

	assert.Equal(t, http.StatusNoContent, w.Code)
}

func TestSupplierHandler_Reject_MissingReason(t *testing.T) {
	h := newSupplierHandler(&mockSupplierSvc{})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/suppliers/sup1/reject", `{}`)
	c.Params = tagParams("sup1")
	c.Set("user_id", "admin1")

	h.Reject(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	code, _ := errBody(t, w)
	assert.Equal(t, apperr.ErrInvalidParam.Code, code)
}

func TestSupplierHandler_Review_NotPending(t *testing.T) {
	h := newSupplierHandler(&mockSupplierSvc{
		reviewFn: func(ctx context.Context, supplierID, action, reason, operatorID string) error {
			return apperr.ErrFailedPrecondition.WithMessage("仅待审核供应商可审核")
		},
	})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/suppliers/sup1/approve", `{}`)
	c.Params = tagParams("sup1")
	c.Set("user_id", "admin1")

	h.Approve(c)

	assert.Equal(t, http.StatusConflict, w.Code)
	code, _ := errBody(t, w)
	assert.Equal(t, apperr.ErrFailedPrecondition.Code, code)
}
