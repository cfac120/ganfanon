package service

import (
	"context"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/client"
)

func claimsFor(userID, role string) *jwtx.CustomClaims {
	return &jwtx.CustomClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   userID,
			ExpiresAt: jwt.NewNumericDate(time.UnixMilli(1764115200000).UTC()),
		},
		Role: role, TokenType: "access",
	}
}

func authSvc(t *testing.T, st *fakeStore, dir UserDirectory) *service {
	t.Helper()
	return New(Deps{
		Store: st, Dir: dir, Mailer: &fakeMailer{}, Pusher: &fakePusher{},
		Metrics: NewMetrics(prometheus.NewRegistry()), Now: time.Now,
	}).(*service)
}

// TestAuthorizeConn — N5：仅 role=customer 执行目录查询与「NULL 即拒」；
// 其余五角色跳过查询直接注册（对其执行本逻辑会误拒全部连接，#22 的 WS 接收端是 senior_admin）。
func TestAuthorizeConn(t *testing.T) {
	t.Run("non_customer_roles_skip_directory", func(t *testing.T) {
		for _, role := range []string{jwtx.RoleSales, jwtx.RoleSupplier, jwtx.RoleAdmin, jwtx.RoleSeniorAdmin, jwtx.RoleInspector} {
			t.Run(role, func(t *testing.T) {
				testutil.ObserverLogger(t)
				st := &fakeStore{}
				dir := &fakeDir{}
				s := authSvc(t, st, dir)
				id, err := s.AuthorizeConn(context.Background(), claimsFor("u-1", role))
				require.NoError(t, err)
				require.Equal(t, "u-1", id.UserID)
				require.Equal(t, role, id.Role)
				require.Empty(t, id.SalesID)
				require.True(t, id.Exp.Equal(time.UnixMilli(1764115200000).UTC()), "须记录 token exp（N2 到期 4401）")
				require.Zero(t, dir.userCalls, "不得调目录")
				require.Empty(t, st.rebindCalls, "不得换绑")
			})
		}
	})

	t.Run("customer_with_sales_rebinds_once", func(t *testing.T) {
		testutil.ObserverLogger(t)
		st := &fakeStore{}
		dir := &fakeDir{userFn: func(context.Context, string) (client.DirectoryUser, error) {
			return client.DirectoryUser{ID: testCustomer, Role: jwtx.RoleCustomer, SalesID: testSales}, nil
		}}
		s := authSvc(t, st, dir)
		id, err := s.AuthorizeConn(context.Background(), claimsFor(testCustomer, jwtx.RoleCustomer))
		require.NoError(t, err)
		require.Equal(t, testSales, id.SalesID)
		require.Equal(t, 1, dir.userCalls, "仅连接时查询一次")
		require.Equal(t, [][2]string{{testCustomer, testSales}}, st.rebindCalls, "换绑恰一次（N42）")
	})

	t.Run("customer_without_sales_forbidden", func(t *testing.T) {
		testutil.ObserverLogger(t)
		st := &fakeStore{}
		dir := &fakeDir{userFn: func(context.Context, string) (client.DirectoryUser, error) {
			return client.DirectoryUser{ID: testCustomer, Role: jwtx.RoleCustomer, SalesID: ""}, nil
		}}
		s := authSvc(t, st, dir)
		_, err := s.AuthorizeConn(context.Background(), claimsFor(testCustomer, jwtx.RoleCustomer))
		require.ErrorIs(t, err, apperr.ErrForbidden)
		require.Empty(t, st.rebindCalls, "不得创建 sales_id=NULL 的会话行")
	})

	t.Run("directory_error_mapping", func(t *testing.T) {
		cases := []struct {
			name     string
			code     codes.Code
			wantCode int
			wantMsg  string
			wantFall bool
		}{
			{"not_found_401", codes.NotFound, 40100, "invalid or expired token", false},
			{"unavailable_503", codes.Unavailable, 50300, "", false},
			{"deadline_503", codes.DeadlineExceeded, 50300, "", false},
			{"permission_denied_403", codes.PermissionDenied, 40300, "", false},
			{"unknown_500_fallback", codes.Unknown, 50000, "", true},
		}
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				obs := testutil.ObserverLogger(t)
				st := &fakeStore{}
				s := authSvc(t, st, newDirWithCode(t, c.code))
				_, err := s.AuthorizeConn(context.Background(), claimsFor(testCustomer, jwtx.RoleCustomer))
				require.Error(t, err)
				var ae *apperr.AppError
				require.ErrorAs(t, err, &ae)
				require.Equal(t, c.wantCode, ae.Code)
				if c.wantMsg != "" {
					require.Equal(t, c.wantMsg, ae.Message, "E10 ⑦ 同文案")
				}
				require.Empty(t, st.rebindCalls)
				audits := auditBy(obs, "user_directory_fallback")
				if c.wantFall {
					require.Len(t, audits, 1)
					require.Equal(t, testCustomer, fieldOf(audits[0], "user_id"), "握手兜底审计取握手用户")
					require.Equal(t, "-", fieldOf(audits[0], "resource"))
				} else {
					require.Empty(t, audits, "已登记码不落兜底审计")
				}
			})
		}
	})

	t.Run("rebind_error_propagates", func(t *testing.T) {
		testutil.ObserverLogger(t)
		st := &fakeStore{rebindSalesFn: func(context.Context, string, string) (bool, error) { return false, errBoom }}
		dir := &fakeDir{userFn: func(context.Context, string) (client.DirectoryUser, error) {
			return client.DirectoryUser{ID: testCustomer, SalesID: testSales}, nil
		}}
		s := authSvc(t, st, dir)
		_, err := s.AuthorizeConn(context.Background(), claimsFor(testCustomer, jwtx.RoleCustomer))
		require.ErrorIs(t, err, errBoom, "换绑报错则握手失败")
	})
}
