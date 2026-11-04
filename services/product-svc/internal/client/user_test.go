package client

import (
	"context"
	"testing"

	"github.com/cfac120/ganfanon/pkg/apperr"
	userv1 "github.com/cfac120/ganfanon/proto/gen/go/user/v1"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// fakeUserClient 是 userv1.UserServiceClient 的假实现（窄构造点注入）。
type fakeUserClient struct {
	userv1.UserServiceClient // 嵌入未实现方法，只覆盖被测三法
	user                     *userv1.User
	ids                      []string
	contacts                 []*userv1.UserContact
	err                      error
}

func (f *fakeUserClient) GetUser(ctx context.Context, in *userv1.GetUserRequest, opts ...grpc.CallOption) (*userv1.GetUserResponse, error) {
	if f.err != nil {
		return nil, f.err
	}
	return &userv1.GetUserResponse{User: f.user}, nil
}

func (f *fakeUserClient) ListUserIDsByRole(ctx context.Context, in *userv1.ListUserIDsByRoleRequest, opts ...grpc.CallOption) (*userv1.ListUserIDsByRoleResponse, error) {
	if f.err != nil {
		return nil, f.err
	}
	return &userv1.ListUserIDsByRoleResponse{UserIds: f.ids}, nil
}

func (f *fakeUserClient) ListUsersByIDs(ctx context.Context, in *userv1.ListUsersByIDsRequest, opts ...grpc.CallOption) (*userv1.ListUsersByIDsResponse, error) {
	if f.err != nil {
		return nil, f.err
	}
	return &userv1.ListUsersByIDsResponse{Users: f.contacts}, nil
}

// TestGetUser_OK 锁响应解包。
func TestGetUser_OK(t *testing.T) {
	c := newUserClient(&fakeUserClient{user: &userv1.User{UserId: "u-1", Role: "customer", SalesId: "s-1"}})
	u, err := c.GetUser(t.Context(), "u-1")
	require.NoError(t, err)
	require.Equal(t, "u-1", u.UserId)
	require.Equal(t, "s-1", u.SalesId)
}

// TestGetUser_NotFound 锁 E11 映射：NotFound → ErrNotFound 且 fellBack=false。
func TestGetUser_NotFound(t *testing.T) {
	c := newUserClient(&fakeUserClient{err: status.Error(codes.NotFound, "no such user")})
	_, err := c.GetUser(t.Context(), "u-x")
	require.ErrorIs(t, err, apperr.ErrNotFound)
}

// TestGetUser_Unavailable 锁 Unavailable → ErrServiceUnavailable（PR14/PR15 失败语义的数据源）。
func TestGetUser_Unavailable(t *testing.T) {
	c := newUserClient(&fakeUserClient{err: status.Error(codes.Unavailable, "down")})
	_, err := c.GetUser(t.Context(), "u-1")
	require.ErrorIs(t, err, apperr.ErrServiceUnavailable)
}

// TestGetUser_UnknownCodeFallsBack 锁未登记 code → ErrInternal，且兜底信号经 FellBack 可辨（E9 / E11）。
// client 层无业务 action / resource 上下文，故**不在本层落审计**（否则违 L18 / L20）；
// WARN 审计由 service 层调用点经 FellBack 判定后输出（coupon.auditCatalogFallback /
// product.ListCategories，照 user-svc register.go 同款分工）。
func TestGetUser_UnknownCodeFallsBack(t *testing.T) {
	c := newUserClient(&fakeUserClient{err: status.Error(codes.AlreadyExists, "weird")})
	_, err := c.GetUser(t.Context(), "u-1")
	require.ErrorIs(t, err, apperr.ErrInternal)
	require.True(t, FellBack(err), "未登记 code 兜底须保留 fellBack 信号")
	require.ErrorContains(t, err, "AlreadyExists")
	require.ErrorContains(t, err, "weird", "E11 审计所用 error 必须保留下游原始描述")

	// 已登记 code 不算兜底（不得误触发审计）
	c2 := newUserClient(&fakeUserClient{err: status.Error(codes.Unavailable, "down")})
	_, err = c2.GetUser(t.Context(), "u-1")
	require.ErrorIs(t, err, apperr.ErrServiceUnavailable)
	require.False(t, FellBack(err), "已登记 code 不是兜底")

	c3 := newUserClient(&fakeUserClient{err: status.Error(codes.NotFound, "gone")})
	_, err = c3.GetUser(t.Context(), "u-1")
	require.ErrorIs(t, err, apperr.ErrNotFound)
	require.False(t, FellBack(err))
}

// TestListUserIDsByRole_OK 锁目录解包（PR14 ① 定时发放接收人解析）。
func TestListUserIDsByRole_OK(t *testing.T) {
	c := newUserClient(&fakeUserClient{ids: []string{"c-1", "c-2"}})
	ids, err := c.ListUserIDsByRole(t.Context(), "customer", 1)
	require.NoError(t, err)
	require.Equal(t, []string{"c-1", "c-2"}, ids)
}

// TestListUsersByIDs_OK 锁批量联系人解包（PR3 语言取数 / SV104 定向清单校验）。
func TestListUsersByIDs_OK(t *testing.T) {
	c := newUserClient(&fakeUserClient{contacts: []*userv1.UserContact{
		{UserId: "c-1", Email: "a@x.com", Name: "A", Language: "en"},
	}})
	contacts, err := c.ListUsersByIDs(t.Context(), []string{"c-1"})
	require.NoError(t, err)
	require.Len(t, contacts, 1)
	require.Equal(t, "en", contacts[0].Language)
}
