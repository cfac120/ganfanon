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
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// mockDeadLetterSvc 实现 handler 包 deadLetterSvc 窄接口。
type mockDeadLetterSvc struct {
	listFn   func(ctx context.Context, page, pageSize int) (*service.DeadLetterListResponse, error)
	replayFn func(ctx context.Context, id, operatorID string) error
}

func (m *mockDeadLetterSvc) List(ctx context.Context, page, pageSize int) (*service.DeadLetterListResponse, error) {
	return m.listFn(ctx, page, pageSize)
}
func (m *mockDeadLetterSvc) Replay(ctx context.Context, id, operatorID string) error {
	return m.replayFn(ctx, id, operatorID)
}

func newOpsHandler(m *mockDeadLetterSvc) *handler.OpsHandler {
	return handler.NewOpsHandler(m)
}

func TestOpsHandler_DeadLetterList_Success(t *testing.T) {
	h := newOpsHandler(&mockDeadLetterSvc{
		listFn: func(ctx context.Context, page, pageSize int) (*service.DeadLetterListResponse, error) {
			assert.Equal(t, 2, page)
			assert.Equal(t, 50, pageSize)
			return &service.DeadLetterListResponse{
				Items:    []service.DeadLetterItem{{ID: "dl-1", Source: "publish", EventID: "evt-1"}},
				Total:    1,
				Page:     2,
				PageSize: 50,
			}, nil
		},
	})
	c, w := testutil.QueryContext(t, http.MethodGet, "/api/v1/admin/ops/user-svc/dead-letters?page=2&page_size=50")
	c.Params = gin.Params{{Key: "service", Value: "user-svc"}}
	c.Set("user_id", "sa1")

	h.DeadLetterList(c)

	assert.Equal(t, http.StatusOK, w.Code)
	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Contains(t, resp, "items")
	assert.Equal(t, float64(1), resp["total"])
}

// TestOpsHandler_DeadLetterList_ServiceWhitelist {service} 白名单消歧（§九 ⑥）：
// 非 user-svc → 400，不查库。
func TestOpsHandler_DeadLetterList_ServiceWhitelist(t *testing.T) {
	called := false
	h := newOpsHandler(&mockDeadLetterSvc{
		listFn: func(ctx context.Context, page, pageSize int) (*service.DeadLetterListResponse, error) {
			called = true
			return &service.DeadLetterListResponse{}, nil
		},
	})
	c, w := testutil.QueryContext(t, http.MethodGet, "/api/v1/admin/ops/order-svc/dead-letters")
	c.Params = gin.Params{{Key: "service", Value: "order-svc"}}
	c.Set("user_id", "sa1")

	h.DeadLetterList(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.False(t, called, "非 user-svc 不得查询")
}

func TestOpsHandler_DeadLetterList_NegativePage(t *testing.T) {
	h := newOpsHandler(&mockDeadLetterSvc{})
	c, w := testutil.QueryContext(t, http.MethodGet, "/api/v1/admin/ops/user-svc/dead-letters?page=-1")
	c.Params = gin.Params{{Key: "service", Value: "user-svc"}}
	c.Set("user_id", "sa1")

	h.DeadLetterList(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

// TestOpsHandler_DeadLetterReplay_Success 重放成功 200 {replayed, id, source}
// （OR20 ④：复用原 event_id 保证幂等）。
func TestOpsHandler_DeadLetterReplay_Success(t *testing.T) {
	h := newOpsHandler(&mockDeadLetterSvc{
		replayFn: func(ctx context.Context, id, operatorID string) error {
			assert.Equal(t, "dl-1", id)
			assert.Equal(t, "sa1", operatorID)
			return nil
		},
	})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/ops/user-svc/dead-letters/dl-1/replay", "")
	c.Params = gin.Params{{Key: "service", Value: "user-svc"}, {Key: "id", Value: "dl-1"}}
	c.Set("user_id", "sa1")

	h.DeadLetterReplay(c)

	assert.Equal(t, http.StatusOK, w.Code)
	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, true, resp["replayed"])
	assert.Equal(t, "dl-1", resp["id"])
	assert.Equal(t, "publish", resp["source"])
}

// TestOpsHandler_DeadLetterReplay_NotFound 目标不存在 → 404。
func TestOpsHandler_DeadLetterReplay_NotFound(t *testing.T) {
	h := newOpsHandler(&mockDeadLetterSvc{
		replayFn: func(ctx context.Context, id, operatorID string) error {
			return apperr.ErrNotFound.WithMessage("dead letter not found")
		},
	})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/ops/user-svc/dead-letters/dl-404/replay", "")
	c.Params = gin.Params{{Key: "service", Value: "user-svc"}, {Key: "id", Value: "dl-404"}}
	c.Set("user_id", "sa1")

	h.DeadLetterReplay(c)

	assert.Equal(t, http.StatusNotFound, w.Code)
	code, _ := errBody(t, w)
	assert.Equal(t, apperr.ErrNotFound.Code, code)
}

// TestOpsHandler_DeadLetterReplay_ServiceWhitelist 非 user-svc → 400，不调 service。
func TestOpsHandler_DeadLetterReplay_ServiceWhitelist(t *testing.T) {
	called := false
	h := newOpsHandler(&mockDeadLetterSvc{
		replayFn: func(ctx context.Context, id, operatorID string) error {
			called = true
			return nil
		},
	})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/ops/order-svc/dead-letters/dl-1/replay", "")
	c.Params = gin.Params{{Key: "service", Value: "order-svc"}, {Key: "id", Value: "dl-1"}}
	c.Set("user_id", "sa1")

	h.DeadLetterReplay(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.False(t, called)
}
