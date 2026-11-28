//go:build integration

// 假 user-svc：bufconn 上的进程内 gRPC 服务端，经真实 grpcx 调用方白名单拦截器
// 校验 x-caller-service == notify-svc（§2.5）。响应可注入以覆盖 NotFound /
// Unavailable / 无绑定销售 / 目录故障等分支。

package integration

import (
	"context"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"github.com/cfac120/ganfanon/pkg/grpcx"
	userv1 "github.com/cfac120/ganfanon/proto/gen/go/user/v1"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/client"
)

// fakeUserSvc 是可注入的假目录服务，并记录调用次数（N5「仅连接时查询一次」的判据）。
type fakeUserSvc struct {
	userv1.UnimplementedUserServiceServer
	mu sync.Mutex

	getUserCalls int
	roleCalls    int
	contactCalls int

	// users 是 GetUser 的数据源；缺失 → NotFound。
	users map[string]*userv1.User
	// getUserErr 非 nil 时优先返回该 code（覆盖 Unavailable 等分支）。
	getUserErr codes.Code
	hasGetErr  bool
	// contacts 是 ListUsersByIDs 的数据源；缺失的 id 省略不报错。
	contacts map[string]*userv1.UserContact
	// contactsErr 非 nil 时 ListUsersByIDs 一律返回该 code。
	contactsErr    codes.Code
	hasContactsErr bool
	// roleMembers 是 ListUserIDsByRole 的数据源。
	roleMembers []string
	roleErr     codes.Code
	hasRoleErr  bool
}

func (f *fakeUserSvc) GetUser(_ context.Context, req *userv1.GetUserRequest) (*userv1.GetUserResponse, error) {
	f.mu.Lock()
	f.getUserCalls++
	code, has := f.getUserErr, f.hasGetErr
	u := f.users[req.GetUserId()]
	f.mu.Unlock()
	if has {
		return nil, status.Error(code, "injected")
	}
	if u == nil {
		return nil, status.Error(codes.NotFound, "no such user")
	}
	return &userv1.GetUserResponse{User: u}, nil
}

func (f *fakeUserSvc) ListUserIDsByRole(context.Context, *userv1.ListUserIDsByRoleRequest) (*userv1.ListUserIDsByRoleResponse, error) {
	f.mu.Lock()
	f.roleCalls++
	code, has, ids := f.roleErr, f.hasRoleErr, f.roleMembers
	f.mu.Unlock()
	if has {
		return nil, status.Error(code, "injected")
	}
	return &userv1.ListUserIDsByRoleResponse{UserIds: ids}, nil
}

func (f *fakeUserSvc) ListUsersByIDs(_ context.Context, req *userv1.ListUsersByIDsRequest) (*userv1.ListUsersByIDsResponse, error) {
	f.mu.Lock()
	f.contactCalls++
	code, has := f.contactsErr, f.hasContactsErr
	resp := &userv1.ListUsersByIDsResponse{}
	for _, id := range req.GetUserIds() {
		if c := f.contacts[id]; c != nil {
			resp.Users = append(resp.Users, c)
		}
	}
	f.mu.Unlock()
	if has {
		return nil, status.Error(code, "injected")
	}
	return resp, nil
}

func (f *fakeUserSvc) counts() (getUser, role, contacts int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.getUserCalls, f.roleCalls, f.contactCalls
}

func (f *fakeUserSvc) setUser(u *userv1.User) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.users == nil {
		f.users = map[string]*userv1.User{}
	}
	f.users[u.GetUserId()] = u
}

func (f *fakeUserSvc) setContact(c *userv1.UserContact) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.contacts == nil {
		f.contacts = map[string]*userv1.UserContact{}
	}
	f.contacts[c.GetUserId()] = c
}

// dialFakeUserSvc 起 bufconn 服务端并返回**生产同款拦截器链**的目录客户端。
func dialFakeUserSvc(t *testing.T, f *fakeUserSvc) client.UserDirectory {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	validator, err := grpcx.NewValidator()
	require.NoError(t, err, "protovalidate 构造失败即 fail-fast")
	srv := grpc.NewServer(grpc.ChainUnaryInterceptor(
		grpcx.NewServerUnaryInterceptors([]string{"notify-svc"}, validator)...))
	userv1.RegisterUserServiceServer(srv, f)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(func() { srv.Stop(); _ = lis.Close() })

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithChainUnaryInterceptor(grpcx.NewClientUnaryInterceptors(grpcx.ClientChainOpt{
			CallerService: "notify-svc", Downstream: "user-svc",
			Timeout: 3 * time.Second, MaxRetries: 2,
			Breaker: grpcx.NewCircuitBreaker("user-svc", 5, 30*time.Second),
		})...))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return client.NewUserDirectory(conn)
}
