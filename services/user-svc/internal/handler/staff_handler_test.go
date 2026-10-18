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

// mockStaffSvc 实现 handler 包 staffSvc 窄接口。
type mockStaffSvc struct {
	listFn      func(ctx context.Context, q store.StaffQuery) (*service.StaffListResponse, error)
	getFn       func(ctx context.Context, userID string) (*service.StaffItem, error)
	createFn    func(ctx context.Context, req service.StaffCreateReq, operatorID string) (*service.StaffItem, error)
	updateFn    func(ctx context.Context, userID string, req service.StaffUpdateReq, operatorID string) error
	setStatusFn func(ctx context.Context, userID, action, operatorID string) error
}

func (m *mockStaffSvc) ListStaff(ctx context.Context, q store.StaffQuery) (*service.StaffListResponse, error) {
	return m.listFn(ctx, q)
}
func (m *mockStaffSvc) GetStaff(ctx context.Context, userID string) (*service.StaffItem, error) {
	return m.getFn(ctx, userID)
}
func (m *mockStaffSvc) Create(ctx context.Context, req service.StaffCreateReq, operatorID string) (*service.StaffItem, error) {
	return m.createFn(ctx, req, operatorID)
}
func (m *mockStaffSvc) Update(ctx context.Context, userID string, req service.StaffUpdateReq, operatorID string) error {
	return m.updateFn(ctx, userID, req, operatorID)
}
func (m *mockStaffSvc) SetStatus(ctx context.Context, userID, action, operatorID string) error {
	return m.setStatusFn(ctx, userID, action, operatorID)
}

func newStaffHandler(m *mockStaffSvc) *handler.StaffHandler {
	return handler.NewStaffHandler(m)
}

const validStaffCreateBody = `{"email":"staff@example.com","password":"pass1234","name":"王五","employee_no":"E001","region_id":1,"country":"CN","language":"zh","role":"sales"}`

func TestStaffHandler_List_Success(t *testing.T) {
	h := newStaffHandler(&mockStaffSvc{
		listFn: func(ctx context.Context, q store.StaffQuery) (*service.StaffListResponse, error) {
			assert.Equal(t, store.StaffQuery{Search: "王", Page: 1, PageSize: 20}, q)
			return &service.StaffListResponse{Items: []service.StaffItem{}, Total: 0, Page: 1, PageSize: 20}, nil
		},
	})
	c, w := testutil.QueryContext(t, http.MethodGet, "/api/v1/admin/staff?q=王&page=1&page_size=20")
	c.Set("user_id", "admin1")

	h.List(c)

	assert.Equal(t, http.StatusOK, w.Code)
	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Contains(t, resp, "items")
	assert.Contains(t, resp, "total")
}

func TestStaffHandler_Create_Success(t *testing.T) {
	h := newStaffHandler(&mockStaffSvc{
		createFn: func(ctx context.Context, req service.StaffCreateReq, operatorID string) (*service.StaffItem, error) {
			assert.Equal(t, "admin1", operatorID)
			assert.Equal(t, "staff@example.com", req.Email)
			assert.Equal(t, "sales", req.Role)
			assert.Equal(t, "E001", req.EmployeeNo)
			return &service.StaffItem{ID: "s1", Email: req.Email, Role: "sales", EmployeeNo: &req.EmployeeNo}, nil
		},
	})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/staff", validStaffCreateBody)
	c.Set("user_id", "admin1")

	h.Create(c)

	assert.Equal(t, http.StatusCreated, w.Code)
	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "s1", resp["id"])
	assert.NotContains(t, resp, "password_hash")
}

func TestStaffHandler_Create_WeakPassword(t *testing.T) {
	called := false
	h := newStaffHandler(&mockStaffSvc{
		createFn: func(ctx context.Context, req service.StaffCreateReq, operatorID string) (*service.StaffItem, error) {
			called = true
			return &service.StaffItem{}, nil
		},
	})
	body := `{"email":"staff@example.com","password":"12345678","name":"王五","employee_no":"E001","region_id":1,"country":"CN","language":"zh","role":"sales"}`
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/staff", body)
	c.Set("user_id", "admin1")

	h.Create(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	code, _ := errBody(t, w)
	assert.Equal(t, apperr.ErrInvalidParam.Code, code)
	assert.False(t, called, "弱密码应在 binding 层拦截")
}

func TestStaffHandler_Create_DuplicateEmail(t *testing.T) {
	h := newStaffHandler(&mockStaffSvc{
		createFn: func(ctx context.Context, req service.StaffCreateReq, operatorID string) (*service.StaffItem, error) {
			return nil, apperr.ErrFailedPrecondition.WithMessage("邮箱已存在")
		},
	})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/staff", validStaffCreateBody)
	c.Set("user_id", "admin1")

	h.Create(c)

	assert.Equal(t, http.StatusConflict, w.Code)
	code, _ := errBody(t, w)
	assert.Equal(t, apperr.ErrFailedPrecondition.Code, code)
}

func TestStaffHandler_Create_DuplicateEmployeeNo(t *testing.T) {
	h := newStaffHandler(&mockStaffSvc{
		createFn: func(ctx context.Context, req service.StaffCreateReq, operatorID string) (*service.StaffItem, error) {
			return nil, apperr.ErrFailedPrecondition.WithMessage("工号已存在")
		},
	})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/staff", validStaffCreateBody)
	c.Set("user_id", "admin1")

	h.Create(c)

	assert.Equal(t, http.StatusConflict, w.Code)
}

func TestStaffHandler_Create_InvalidRole(t *testing.T) {
	for _, role := range []string{"customer", "supplier"} {
		called := false
		h := newStaffHandler(&mockStaffSvc{
			createFn: func(ctx context.Context, req service.StaffCreateReq, operatorID string) (*service.StaffItem, error) {
				called = true
				return &service.StaffItem{}, nil
			},
		})
		body := `{"email":"staff@example.com","password":"pass1234","name":"王五","employee_no":"E001","region_id":1,"country":"CN","language":"zh","role":"` + role + `"}`
		c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/staff", body)
		c.Set("user_id", "admin1")

		h.Create(c)

		assert.Equalf(t, http.StatusBadRequest, w.Code, "创建 %s 角色应 400（提权防线）", role)
		assert.False(t, called)
	}
}

func TestStaffHandler_Create_MissingFields(t *testing.T) {
	h := newStaffHandler(&mockStaffSvc{})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/staff", `{"email":"staff@example.com"}`)
	c.Set("user_id", "admin1")

	h.Create(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestStaffHandler_Get_Success(t *testing.T) {
	h := newStaffHandler(&mockStaffSvc{
		getFn: func(ctx context.Context, userID string) (*service.StaffItem, error) {
			assert.Equal(t, "s1", userID)
			return &service.StaffItem{ID: "s1", Email: "a@b.com", Role: "admin"}, nil
		},
	})
	c, w := testutil.QueryContext(t, http.MethodGet, "/api/v1/admin/staff/s1")
	c.Params = gin.Params{{Key: "id", Value: "s1"}}
	c.Set("user_id", "admin1")

	h.Get(c)

	assert.Equal(t, http.StatusOK, w.Code)
	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "s1", resp["id"])
	assert.NotContains(t, resp, "password_hash")
}

func TestStaffHandler_Get_NotFound(t *testing.T) {
	h := newStaffHandler(&mockStaffSvc{
		getFn: func(ctx context.Context, userID string) (*service.StaffItem, error) {
			return nil, apperr.ErrNotFound.WithMessage("员工不存在")
		},
	})
	c, w := testutil.QueryContext(t, http.MethodGet, "/api/v1/admin/staff/ghost")
	c.Params = gin.Params{{Key: "id", Value: "ghost"}}
	c.Set("user_id", "admin1")

	h.Get(c)

	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestStaffHandler_Update_RoleChange(t *testing.T) {
	h := newStaffHandler(&mockStaffSvc{
		updateFn: func(ctx context.Context, userID string, req service.StaffUpdateReq, operatorID string) error {
			assert.Equal(t, "s1", userID)
			assert.Equal(t, "admin1", operatorID)
			// 无独立 role 端点的回归防护：role 变更经编辑端点承载（AD65）
			assert.Equal(t, "admin", req.Role)
			assert.Equal(t, "赵六", req.Name)
			return nil
		},
	})
	c, w := testutil.JSONContext(t, http.MethodPut, "/api/v1/admin/staff/s1", `{"name":"赵六","language":"zh","role":"admin"}`)
	c.Params = gin.Params{{Key: "id", Value: "s1"}}
	c.Set("user_id", "admin1")

	h.Update(c)
	c.Writer.WriteHeaderNow()

	assert.Equal(t, http.StatusNoContent, w.Code)
}

func TestStaffHandler_Update_InvalidRole(t *testing.T) {
	called := false
	h := newStaffHandler(&mockStaffSvc{
		updateFn: func(ctx context.Context, userID string, req service.StaffUpdateReq, operatorID string) error {
			called = true
			return nil
		},
	})
	c, w := testutil.JSONContext(t, http.MethodPut, "/api/v1/admin/staff/s1", `{"name":"赵六","language":"zh","role":"customer"}`)
	c.Params = gin.Params{{Key: "id", Value: "s1"}}
	c.Set("user_id", "admin1")

	h.Update(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.False(t, called, "改 customer/supplier 应在 binding 层拦截")
}

func TestStaffHandler_Update_MissingName(t *testing.T) {
	h := newStaffHandler(&mockStaffSvc{})
	c, w := testutil.JSONContext(t, http.MethodPut, "/api/v1/admin/staff/s1", `{"language":"zh"}`)
	c.Params = gin.Params{{Key: "id", Value: "s1"}}
	c.Set("user_id", "admin1")

	h.Update(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestStaffHandler_SetStatus_Enable(t *testing.T) {
	h := newStaffHandler(&mockStaffSvc{
		setStatusFn: func(ctx context.Context, userID, action, operatorID string) error {
			assert.Equal(t, "s1", userID)
			assert.Equal(t, "enable", action)
			assert.Equal(t, "admin1", operatorID)
			return nil
		},
	})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/staff/s1/enable", "")
	c.Params = gin.Params{{Key: "id", Value: "s1"}, {Key: "action", Value: "enable"}}
	c.Set("user_id", "admin1")

	h.SetStatus(c)
	c.Writer.WriteHeaderNow()

	assert.Equal(t, http.StatusNoContent, w.Code)
}

func TestStaffHandler_SetStatus_Disable(t *testing.T) {
	h := newStaffHandler(&mockStaffSvc{
		setStatusFn: func(ctx context.Context, userID, action, operatorID string) error {
			assert.Equal(t, "disable", action)
			return nil
		},
	})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/staff/s1/disable", "")
	c.Params = gin.Params{{Key: "id", Value: "s1"}, {Key: "action", Value: "disable"}}
	c.Set("user_id", "admin1")

	h.SetStatus(c)
	c.Writer.WriteHeaderNow()

	assert.Equal(t, http.StatusNoContent, w.Code)
}

func TestStaffHandler_SetStatus_InvalidAction(t *testing.T) {
	h := newStaffHandler(&mockStaffSvc{})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/staff/s1/delete", "")
	c.Params = gin.Params{{Key: "id", Value: "s1"}, {Key: "action", Value: "delete"}}
	c.Set("user_id", "admin1")

	h.SetStatus(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestStaffHandler_SetStatus_NotFound(t *testing.T) {
	h := newStaffHandler(&mockStaffSvc{
		setStatusFn: func(ctx context.Context, userID, action, operatorID string) error {
			return apperr.ErrNotFound.WithMessage("员工不存在")
		},
	})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/staff/ghost/disable", "")
	c.Params = gin.Params{{Key: "id", Value: "ghost"}, {Key: "action", Value: "disable"}}
	c.Set("user_id", "admin1")

	h.SetStatus(c)

	assert.Equal(t, http.StatusNotFound, w.Code)
}
