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
	optionsFn   func(ctx context.Context, role string) ([]service.EmployeeOptionItem, error)
	createFn    func(ctx context.Context, req service.StaffCreateReq, operatorID string) (*service.StaffItem, error)
	updateFn    func(ctx context.Context, userID string, req service.StaffUpdateReq, operatorID string) (*service.StaffItem, error)
	setStatusFn func(ctx context.Context, userID, status, operatorID string) (*service.StaffItem, error)
	resetPwFn   func(ctx context.Context, userID, operatorID string) error
}

func (m *mockStaffSvc) ListStaff(ctx context.Context, q store.StaffQuery) (*service.StaffListResponse, error) {
	return m.listFn(ctx, q)
}
func (m *mockStaffSvc) GetStaff(ctx context.Context, userID string) (*service.StaffItem, error) {
	return m.getFn(ctx, userID)
}
func (m *mockStaffSvc) ListEmployeeOptions(ctx context.Context, role string) ([]service.EmployeeOptionItem, error) {
	return m.optionsFn(ctx, role)
}
func (m *mockStaffSvc) Create(ctx context.Context, req service.StaffCreateReq, operatorID string) (*service.StaffItem, error) {
	return m.createFn(ctx, req, operatorID)
}
func (m *mockStaffSvc) Update(ctx context.Context, userID string, req service.StaffUpdateReq, operatorID string) (*service.StaffItem, error) {
	return m.updateFn(ctx, userID, req, operatorID)
}
func (m *mockStaffSvc) SetStatus(ctx context.Context, userID, status, operatorID string) (*service.StaffItem, error) {
	return m.setStatusFn(ctx, userID, status, operatorID)
}
func (m *mockStaffSvc) ResetPassword(ctx context.Context, userID, operatorID string) error {
	return m.resetPwFn(ctx, userID, operatorID)
}

func newStaffHandler(m *mockStaffSvc) *handler.StaffHandler {
	return handler.NewStaffHandler(m)
}

// validStaffCreateBody 全合法创建体（U25：口令 min 10 含字母+数字）。
const validStaffCreateBody = `{"email":"staff@example.com","password":"Passw0rd123","name":"王五","employee_no":"E001","region_id":1,"country":"CN","language":"zh","role":"sales"}`

func TestStaffHandler_List_Success(t *testing.T) {
	h := newStaffHandler(&mockStaffSvc{
		listFn: func(ctx context.Context, q store.StaffQuery) (*service.StaffListResponse, error) {
			assert.Equal(t, store.StaffQuery{Search: "王", Page: 1, PageSize: 20}, q)
			return &service.StaffListResponse{Items: []service.StaffItem{}, Total: 0, Page: 1, PageSize: 20}, nil
		},
	})
	c, w := testutil.QueryContext(t, http.MethodGet, "/api/v1/admin/employees?q=王&page=1&page_size=20")
	c.Set("user_id", "admin1")

	h.List(c)

	assert.Equal(t, http.StatusOK, w.Code)
	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Contains(t, resp, "items")
	assert.Contains(t, resp, "total")
}

// TestStaffHandler_List_StatusFilter §9.1 L982：status 筛选透传。
func TestStaffHandler_List_StatusFilter(t *testing.T) {
	var got store.StaffQuery
	h := newStaffHandler(&mockStaffSvc{
		listFn: func(ctx context.Context, q store.StaffQuery) (*service.StaffListResponse, error) {
			got = q
			return &service.StaffListResponse{}, nil
		},
	})
	c, w := testutil.QueryContext(t, http.MethodGet, "/api/v1/admin/employees?status=disabled")
	c.Set("user_id", "admin1")

	h.List(c)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "disabled", got.Status)
}

func TestStaffHandler_Create_Success(t *testing.T) {
	h := newStaffHandler(&mockStaffSvc{
		createFn: func(ctx context.Context, req service.StaffCreateReq, operatorID string) (*service.StaffItem, error) {
			assert.Equal(t, "admin1", operatorID)
			assert.Equal(t, "staff@example.com", req.Email)
			assert.Equal(t, "sales", req.Role)
			assert.Equal(t, "E001", req.EmployeeNo)
			empNo := req.EmployeeNo
			return &service.StaffItem{UserID: "s1", Email: req.Email, Role: "sales", EmployeeNo: &empNo, MustChangePassword: true}, nil
		},
	})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/employees", validStaffCreateBody)
	c.Set("user_id", "admin1")

	h.Create(c)

	// AD1 / §9.1：创建成功 200 + 详情结构（must_change_password 必为 1）
	assert.Equal(t, http.StatusOK, w.Code)
	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "s1", resp["user_id"])
	assert.Equal(t, true, resp["must_change_password"])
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
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/employees", body)
	c.Set("user_id", "admin1")

	h.Create(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	code, _ := errBody(t, w)
	assert.Equal(t, apperr.ErrInvalidParam.Code, code)
	assert.False(t, called, "弱密码应在 binding 层拦截")
}

// TestStaffHandler_Create_ShortPassword 8 位旧口径可过、10 位新口径拒（U25 min 10）。
func TestStaffHandler_Create_ShortPassword(t *testing.T) {
	called := false
	h := newStaffHandler(&mockStaffSvc{
		createFn: func(ctx context.Context, req service.StaffCreateReq, operatorID string) (*service.StaffItem, error) {
			called = true
			return &service.StaffItem{}, nil
		},
	})
	body := `{"email":"staff@example.com","password":"pass12345","name":"王五","employee_no":"E001","region_id":1,"country":"CN","language":"zh","role":"sales"}`
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/employees", body)
	c.Set("user_id", "admin1")

	h.Create(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.False(t, called, "min 10 未达标的 8 位口令不得进入 service")
}

func TestStaffHandler_Create_DuplicateEmail(t *testing.T) {
	h := newStaffHandler(&mockStaffSvc{
		createFn: func(ctx context.Context, req service.StaffCreateReq, operatorID string) (*service.StaffItem, error) {
			return nil, apperr.ErrFailedPrecondition.WithMessage("邮箱已存在")
		},
	})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/employees", validStaffCreateBody)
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
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/employees", validStaffCreateBody)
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
		body := `{"email":"staff@example.com","password":"Passw0rd123","name":"王五","employee_no":"E001","region_id":1,"country":"CN","language":"zh","role":"` + role + `"}`
		c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/employees", body)
		c.Set("user_id", "admin1")

		h.Create(c)

		assert.Equalf(t, http.StatusBadRequest, w.Code, "创建 %s 角色应 400（提权防线）", role)
		assert.False(t, called)
	}
}

func TestStaffHandler_Create_MissingFields(t *testing.T) {
	h := newStaffHandler(&mockStaffSvc{})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/employees", `{"email":"staff@example.com"}`)
	c.Set("user_id", "admin1")

	h.Create(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestStaffHandler_Get_Success(t *testing.T) {
	h := newStaffHandler(&mockStaffSvc{
		getFn: func(ctx context.Context, userID string) (*service.StaffItem, error) {
			assert.Equal(t, "s1", userID)
			return &service.StaffItem{UserID: "s1", Email: "a@b.com", Role: "admin"}, nil
		},
	})
	c, w := testutil.QueryContext(t, http.MethodGet, "/api/v1/admin/employees/s1")
	c.Params = gin.Params{{Key: "id", Value: "s1"}}
	c.Set("user_id", "admin1")

	h.Get(c)

	assert.Equal(t, http.StatusOK, w.Code)
	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "s1", resp["user_id"])
	assert.NotContains(t, resp, "password_hash")
}

func TestStaffHandler_Get_NotFound(t *testing.T) {
	h := newStaffHandler(&mockStaffSvc{
		getFn: func(ctx context.Context, userID string) (*service.StaffItem, error) {
			return nil, apperr.ErrNotFound.WithMessage("员工不存在")
		},
	})
	c, w := testutil.QueryContext(t, http.MethodGet, "/api/v1/admin/employees/ghost")
	c.Params = gin.Params{{Key: "id", Value: "ghost"}}
	c.Set("user_id", "admin1")

	h.Get(c)

	assert.Equal(t, http.StatusNotFound, w.Code)
}

// TestStaffHandler_Options options 端点（§9.1 L985）：role 必填仅 inspector。
func TestStaffHandler_Options(t *testing.T) {
	t.Run("合法", func(t *testing.T) {
		empNo := "E100"
		h := newStaffHandler(&mockStaffSvc{
			optionsFn: func(ctx context.Context, role string) ([]service.EmployeeOptionItem, error) {
				assert.Equal(t, "inspector", role)
				return []service.EmployeeOptionItem{{UserID: "i1", Name: "Ada", EmployeeNo: &empNo}}, nil
			},
		})
		c, w := testutil.QueryContext(t, http.MethodGet, "/api/v1/admin/employees/options?role=inspector")
		c.Set("user_id", "admin1")

		h.Options(c)

		assert.Equal(t, http.StatusOK, w.Code)
		var resp []map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		require.Len(t, resp, 1)
		assert.Equal(t, "i1", resp[0]["user_id"])
	})

	t.Run("role 缺失或非 inspector → 400", func(t *testing.T) {
		h := newStaffHandler(&mockStaffSvc{})
		for _, q := range []string{"", "?role=sales"} {
			c, w := testutil.QueryContext(t, http.MethodGet, "/api/v1/admin/employees/options"+q)
			c.Set("user_id", "admin1")
			h.Options(c)
			assert.Equal(t, http.StatusBadRequest, w.Code, "query=%q 应 400", q)
		}
	})
}

func TestStaffHandler_Update_RoleChange(t *testing.T) {
	h := newStaffHandler(&mockStaffSvc{
		updateFn: func(ctx context.Context, userID string, req service.StaffUpdateReq, operatorID string) (*service.StaffItem, error) {
			assert.Equal(t, "s1", userID)
			assert.Equal(t, "admin1", operatorID)
			// 无独立 role 端点的回归防护：role 变更经编辑端点承载（AD65）
			assert.Equal(t, "admin", req.Role)
			require.NotNil(t, req.Name)
			assert.Equal(t, "赵六", *req.Name)
			return &service.StaffItem{UserID: "s1", Role: "admin"}, nil
		},
	})
	c, w := testutil.JSONContext(t, http.MethodPut, "/api/v1/admin/employees/s1", `{"name":"赵六","language":"zh","role":"admin"}`)
	c.Params = gin.Params{{Key: "id", Value: "s1"}}
	c.Set("user_id", "admin1")

	h.Update(c)

	// U18：成功 200 + 变更后详情结构
	assert.Equal(t, http.StatusOK, w.Code)
	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "s1", resp["user_id"])
	assert.Equal(t, "admin", resp["role"])
}

// TestStaffHandler_Update_RegionIDPointer region_id 指针字段透传（nil = 不变更）。
func TestStaffHandler_Update_RegionIDPointer(t *testing.T) {
	h := newStaffHandler(&mockStaffSvc{
		updateFn: func(ctx context.Context, userID string, req service.StaffUpdateReq, operatorID string) (*service.StaffItem, error) {
			require.NotNil(t, req.RegionID, "region_id 应以指针透传")
			assert.Equal(t, 3, *req.RegionID)
			assert.Nil(t, req.Name, "未携字段必须为 nil（局部更新）")
			return &service.StaffItem{UserID: "s1"}, nil
		},
	})
	c, w := testutil.JSONContext(t, http.MethodPut, "/api/v1/admin/employees/s1", `{"region_id":3}`)
	c.Params = gin.Params{{Key: "id", Value: "s1"}}
	c.Set("user_id", "admin1")

	h.Update(c)

	assert.Equal(t, http.StatusOK, w.Code)
}

func TestStaffHandler_Update_InvalidRole(t *testing.T) {
	called := false
	h := newStaffHandler(&mockStaffSvc{
		updateFn: func(ctx context.Context, userID string, req service.StaffUpdateReq, operatorID string) (*service.StaffItem, error) {
			called = true
			return &service.StaffItem{}, nil
		},
	})
	c, w := testutil.JSONContext(t, http.MethodPut, "/api/v1/admin/employees/s1", `{"name":"赵六","language":"zh","role":"customer"}`)
	c.Params = gin.Params{{Key: "id", Value: "s1"}}
	c.Set("user_id", "admin1")

	h.Update(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.False(t, called, "改 customer/supplier 应在 binding 层拦截")
}

// TestStaffHandler_SetStatus 状态端点（§9.1 L987）：POST /:id/status + 请求体
// {status} 二值必填；成功 200 + 详情结构。
func TestStaffHandler_SetStatus(t *testing.T) {
	t.Run("启用", func(t *testing.T) {
		h := newStaffHandler(&mockStaffSvc{
			setStatusFn: func(ctx context.Context, userID, status, operatorID string) (*service.StaffItem, error) {
				assert.Equal(t, "s1", userID)
				assert.Equal(t, "active", status)
				assert.Equal(t, "admin1", operatorID)
				return &service.StaffItem{UserID: "s1", Status: "active"}, nil
			},
		})
		c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/employees/s1/status", `{"status":"active"}`)
		c.Params = gin.Params{{Key: "id", Value: "s1"}}
		c.Set("user_id", "admin1")

		h.SetStatus(c)

		assert.Equal(t, http.StatusOK, w.Code)
		var resp map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		assert.Equal(t, "active", resp["status"])
	})

	t.Run("禁用", func(t *testing.T) {
		h := newStaffHandler(&mockStaffSvc{
			setStatusFn: func(ctx context.Context, userID, status, operatorID string) (*service.StaffItem, error) {
				assert.Equal(t, "disabled", status)
				return &service.StaffItem{UserID: "s1", Status: "disabled"}, nil
			},
		})
		c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/employees/s1/status", `{"status":"disabled"}`)
		c.Params = gin.Params{{Key: "id", Value: "s1"}}
		c.Set("user_id", "admin1")

		h.SetStatus(c)

		assert.Equal(t, http.StatusOK, w.Code)
	})

	t.Run("非法状态值", func(t *testing.T) {
		h := newStaffHandler(&mockStaffSvc{})
		// pending_review 不由本端点设置（§9.1 L987 二值枚举）
		c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/employees/s1/status", `{"status":"pending_review"}`)
		c.Params = gin.Params{{Key: "id", Value: "s1"}}
		c.Set("user_id", "admin1")

		h.SetStatus(c)

		assert.Equal(t, http.StatusBadRequest, w.Code)
	})

	t.Run("状态缺失", func(t *testing.T) {
		h := newStaffHandler(&mockStaffSvc{})
		c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/employees/s1/status", `{}`)
		c.Params = gin.Params{{Key: "id", Value: "s1"}}
		c.Set("user_id", "admin1")

		h.SetStatus(c)

		assert.Equal(t, http.StatusBadRequest, w.Code)
	})

	t.Run("目标不存在", func(t *testing.T) {
		h := newStaffHandler(&mockStaffSvc{
			setStatusFn: func(ctx context.Context, userID, status, operatorID string) (*service.StaffItem, error) {
				return nil, apperr.ErrNotFound.WithMessage("员工不存在")
			},
		})
		c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/employees/ghost/status", `{"status":"disabled"}`)
		c.Params = gin.Params{{Key: "id", Value: "ghost"}}
		c.Set("user_id", "admin1")

		h.SetStatus(c)

		assert.Equal(t, http.StatusNotFound, w.Code)
	})
}

// TestStaffHandler_ResetPassword U18b：成功 204 无响应体（一次性口令不落响应体）。
func TestStaffHandler_ResetPassword(t *testing.T) {
	t.Run("成功", func(t *testing.T) {
		h := newStaffHandler(&mockStaffSvc{
			resetPwFn: func(ctx context.Context, userID, operatorID string) error {
				assert.Equal(t, "s1", userID)
				assert.Equal(t, "admin1", operatorID)
				return nil
			},
		})
		c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/employees/s1/reset-password", "")
		c.Params = gin.Params{{Key: "id", Value: "s1"}}
		c.Set("user_id", "admin1")

		h.ResetPassword(c)
		c.Writer.WriteHeaderNow()

		assert.Equal(t, http.StatusNoContent, w.Code)
		assert.Empty(t, w.Body.String(), "一次性口令不得落响应体")
	})

	t.Run("目标不存在", func(t *testing.T) {
		h := newStaffHandler(&mockStaffSvc{
			resetPwFn: func(ctx context.Context, userID, operatorID string) error {
				return apperr.ErrNotFound.WithMessage("员工不存在")
			},
		})
		c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/employees/ghost/reset-password", "")
		c.Params = gin.Params{{Key: "id", Value: "ghost"}}
		c.Set("user_id", "admin1")

		h.ResetPassword(c)

		assert.Equal(t, http.StatusNotFound, w.Code)
	})

	t.Run("邮件投递失败", func(t *testing.T) {
		h := newStaffHandler(&mockStaffSvc{
			resetPwFn: func(ctx context.Context, userID, operatorID string) error {
				return apperr.ErrServiceUnavailable.WithMessage("邮件发送失败")
			},
		})
		c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/employees/s1/reset-password", "")
		c.Params = gin.Params{{Key: "id", Value: "s1"}}
		c.Set("user_id", "admin1")

		h.ResetPassword(c)

		assert.Equal(t, http.StatusServiceUnavailable, w.Code)
	})
}
