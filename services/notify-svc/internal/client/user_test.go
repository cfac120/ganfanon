package client

import (
	"context"
	"errors"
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

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/grpcx"
	"github.com/cfac120/ganfanon/pkg/testutil"
	userv1 "github.com/cfac120/ganfanon/proto/gen/go/user/v1"
)

// fakeUserSvc 是进程内假 user-svc：记录调用次数与分批，响应可注入。
type fakeUserSvc struct {
	userv1.UnimplementedUserServiceServer
	mu             sync.Mutex
	getUserCalls   int
	roleCalls      int
	contactBatches [][]string
	lastRegionID   uint32
	lastRole       string

	getUser     func(context.Context, *userv1.GetUserRequest) (*userv1.GetUserResponse, error)
	roleMembers func(context.Context, *userv1.ListUserIDsByRoleRequest) (*userv1.ListUserIDsByRoleResponse, error)
	contacts    map[string]*userv1.UserContact
	reverse     bool // 返回顺序与请求相反（归并不得依赖顺序）
}

func (f *fakeUserSvc) GetUser(ctx context.Context, req *userv1.GetUserRequest) (*userv1.GetUserResponse, error) {
	f.mu.Lock()
	f.getUserCalls++
	f.mu.Unlock()
	if f.getUser != nil {
		return f.getUser(ctx, req)
	}
	return nil, status.Error(codes.NotFound, "no such user")
}

func (f *fakeUserSvc) ListUserIDsByRole(ctx context.Context, req *userv1.ListUserIDsByRoleRequest) (*userv1.ListUserIDsByRoleResponse, error) {
	f.mu.Lock()
	f.roleCalls++
	f.lastRegionID = req.GetRegionId()
	f.lastRole = req.GetRole()
	f.mu.Unlock()
	if f.roleMembers != nil {
		return f.roleMembers(ctx, req)
	}
	return &userv1.ListUserIDsByRoleResponse{}, nil
}

func (f *fakeUserSvc) ListUsersByIDs(_ context.Context, req *userv1.ListUsersByIDsRequest) (*userv1.ListUsersByIDsResponse, error) {
	ids := req.GetUserIds()
	f.mu.Lock()
	f.contactBatches = append(f.contactBatches, append([]string(nil), ids...))
	f.mu.Unlock()

	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if _, ok := f.contacts[id]; ok {
			out = append(out, id)
		}
	}
	if f.reverse {
		for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
			out[i], out[j] = out[j], out[i]
		}
	}
	resp := &userv1.ListUsersByIDsResponse{}
	for _, id := range out {
		resp.Users = append(resp.Users, f.contacts[id])
	}
	return resp, nil
}

func (f *fakeUserSvc) counts() (getUser, role int, batches [][]string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.getUserCalls, f.roleCalls, append([][]string(nil), f.contactBatches...)
}

// newBufconn 起进程内 gRPC 服务端，服务端侧用真实的 grpcx 调用方白名单拦截器
// （校验 x-caller-service == notify-svc）+ protovalidate；客户端侧用生产同款链参数。
func newBufconn(t *testing.T, srv userv1.UserServiceServer) *grpc.ClientConn {
	t.Helper()
	return newBufconnWithCaller(t, srv, "notify-svc")
}

func newBufconnWithCaller(t *testing.T, srv userv1.UserServiceServer, caller string) *grpc.ClientConn {
	t.Helper()
	// grpcx.RetryInterceptor 在重试耗尽时经 LFromContext 落 WARN，
	// pkg/logger 未初始化即 panic（L13）——测试侧须先装 observer logger。
	testutil.ObserverLogger(t)
	lis := bufconn.Listen(1 << 20)
	validator, err := grpcx.NewValidator()
	require.NoError(t, err, "protovalidate 构造失败即 fail-fast")
	s := grpc.NewServer(grpc.ChainUnaryInterceptor(
		grpcx.NewServerUnaryInterceptors([]string{"notify-svc"}, validator)...))
	userv1.RegisterUserServiceServer(s, srv)
	go func() { _ = s.Serve(lis) }()
	t.Cleanup(func() { s.Stop(); _ = lis.Close() })

	opt := chainOpt()
	opt.CallerService = caller
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithChainUnaryInterceptor(grpcx.NewClientUnaryInterceptors(opt)...))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// TestChainOpt — §2.5 / 弹性表 L163：调用方标识、下游标签、3s、2 次重试、独立熔断实例。
func TestChainOpt(t *testing.T) {
	opt := chainOpt()
	require.Equal(t, "notify-svc", opt.CallerService)
	require.Equal(t, "user-svc", opt.Downstream, "Downstream 是重试/熔断指标的 service 标签，不得为空或简称")
	require.Equal(t, 3*time.Second, opt.Timeout)
	require.Equal(t, 2, opt.MaxRetries)
	require.NotNil(t, opt.Breaker, "notify-svc→user-svc 是唯一独立熔断实例")
}

// TestDial — 构造成功且不复用第二条物理连接（grpc.NewClient 惰性连接）。
func TestDial(t *testing.T) {
	conn, err := Dial("dns:///user-svc-headless.ceramic-trade.svc.cluster.local:8081")
	require.NoError(t, err)
	require.NotNil(t, conn)
	require.NoError(t, conn.Close())
}

// TestUserDirectory_User — N5：GetUser 结果与各类错误的映射、重试计数。
// NotFound 不重试（计数 1）；Unavailable 属瞬态，两次失败后成功计数 3（首调 + 2 重试）。
func TestUserDirectory_User(t *testing.T) {
	const uid = "0f1e2d3c-4b5a-6978-8796-a5b4c3d2e1f0"
	cases := []struct {
		name      string
		fn        func(*int) func(context.Context, *userv1.GetUserRequest) (*userv1.GetUserResponse, error)
		wantErr   error
		wantFall  bool
		wantCalls int
		wantSales string
		wantRole  string
	}{
		{
			name: "ok",
			fn: func(*int) func(context.Context, *userv1.GetUserRequest) (*userv1.GetUserResponse, error) {
				return func(context.Context, *userv1.GetUserRequest) (*userv1.GetUserResponse, error) {
					return &userv1.GetUserResponse{User: &userv1.User{
						UserId: uid, Role: "customer", SalesId: "sales-1",
					}}, nil
				}
			},
			wantCalls: 1, wantSales: "sales-1", wantRole: "customer",
		},
		{
			name: "not_found_no_retry",
			fn: func(*int) func(context.Context, *userv1.GetUserRequest) (*userv1.GetUserResponse, error) {
				return func(context.Context, *userv1.GetUserRequest) (*userv1.GetUserResponse, error) {
					return nil, status.Error(codes.NotFound, "no such user")
				}
			},
			wantErr: apperr.ErrNotFound, wantCalls: 1,
		},
		{
			name: "unavailable_then_ok_retries_twice",
			fn: func(n *int) func(context.Context, *userv1.GetUserRequest) (*userv1.GetUserResponse, error) {
				return func(context.Context, *userv1.GetUserRequest) (*userv1.GetUserResponse, error) {
					*n++
					if *n < 3 {
						return nil, status.Error(codes.Unavailable, "down")
					}
					return &userv1.GetUserResponse{User: &userv1.User{UserId: uid, Role: "customer", SalesId: "s"}}, nil
				}
			},
			wantCalls: 3, wantSales: "s", wantRole: "customer",
		},
		{
			name: "unavailable_exhausted",
			fn: func(*int) func(context.Context, *userv1.GetUserRequest) (*userv1.GetUserResponse, error) {
				return func(context.Context, *userv1.GetUserRequest) (*userv1.GetUserResponse, error) {
					return nil, status.Error(codes.Unavailable, "down")
				}
			},
			wantErr: apperr.ErrServiceUnavailable, wantCalls: 3,
		},
		{
			name: "permission_denied_registered",
			fn: func(*int) func(context.Context, *userv1.GetUserRequest) (*userv1.GetUserResponse, error) {
				return func(context.Context, *userv1.GetUserRequest) (*userv1.GetUserResponse, error) {
					return nil, status.Error(codes.PermissionDenied, "caller not allowed")
				}
			},
			wantErr: apperr.ErrForbidden, wantCalls: 1,
		},
		{
			name: "unknown_falls_back",
			fn: func(*int) func(context.Context, *userv1.GetUserRequest) (*userv1.GetUserResponse, error) {
				return func(context.Context, *userv1.GetUserRequest) (*userv1.GetUserResponse, error) {
					return nil, status.Error(codes.Unknown, "weird")
				}
			},
			wantErr: apperr.ErrInternal, wantFall: true, wantCalls: 1,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			n := 0
			fake := &fakeUserSvc{getUser: c.fn(&n)}
			dir := NewUserDirectory(newBufconn(t, fake))
			got, err := dir.User(context.Background(), uid)
			calls, _, _ := fake.counts()
			require.Equal(t, c.wantCalls, calls, "服务端调用次数（重试计数）")
			if c.wantErr != nil {
				require.Error(t, err)
				require.ErrorIs(t, err, c.wantErr)
				require.Equal(t, c.wantFall, FellBack(err), "FellBack 信号")
				// 适配器须保留真实 gRPC code（不得提前吞成普通错误）。
				require.Equal(t, codes.Code(grpcCodeOf(c.wantErr)), status.Code(err))
				return
			}
			require.NoError(t, err)
			require.Equal(t, uid, got.ID)
			require.Equal(t, c.wantRole, got.Role)
			require.Equal(t, c.wantSales, got.SalesID)
		})
	}
}

// grpcCodeOf 反查断言用的真实 code（与 apperr 映射表同源，仅测试用）。
func grpcCodeOf(want error) codes.Code {
	switch {
	case errors.Is(want, apperr.ErrNotFound):
		return codes.NotFound
	case errors.Is(want, apperr.ErrServiceUnavailable):
		return codes.Unavailable
	case errors.Is(want, apperr.ErrForbidden):
		return codes.PermissionDenied
	default:
		return codes.Unknown
	}
}

// TestUserDirectory_CallerHeader — §2.5：x-caller-service 必须是 notify-svc，
// 白名单外的调用方一律 PermissionDenied（服务端侧用真实 grpcx 拦截器校验）。
func TestUserDirectory_CallerHeader(t *testing.T) {
	fake := &fakeUserSvc{getUser: func(context.Context, *userv1.GetUserRequest) (*userv1.GetUserResponse, error) {
		return &userv1.GetUserResponse{User: &userv1.User{UserId: "u", Role: "sales"}}, nil
	}}
	t.Run("allowed", func(t *testing.T) {
		dir := NewUserDirectory(newBufconn(t, fake))
		_, err := dir.User(context.Background(), "u")
		require.NoError(t, err)
	})
	t.Run("rejected", func(t *testing.T) {
		dir := NewUserDirectory(newBufconnWithCaller(t, fake, "other-svc"))
		_, err := dir.User(context.Background(), "u")
		require.Error(t, err)
		require.Equal(t, codes.PermissionDenied, status.Code(err))
	})
}

// TestUserDirectory_RoleMembers — N21：region_id 原样下传（#22 固定 0）。
func TestUserDirectory_RoleMembers(t *testing.T) {
	fake := &fakeUserSvc{roleMembers: func(_ context.Context, req *userv1.ListUserIDsByRoleRequest) (*userv1.ListUserIDsByRoleResponse, error) {
		return &userv1.ListUserIDsByRoleResponse{UserIds: []string{"sa1", "sa2"}}, nil
	}}
	dir := NewUserDirectory(newBufconn(t, fake))
	got, err := dir.RoleMembers(context.Background(), "senior_admin", 0)
	require.NoError(t, err)
	require.Equal(t, []string{"sa1", "sa2"}, got)
	_, role, _ := fake.counts()
	require.Equal(t, 1, role)
	require.Equal(t, uint32(0), fake.lastRegionID)
	require.Equal(t, "senior_admin", fake.lastRole)
}

// TestUserDirectory_Contacts_Batching — N32 / U10：1200 个 ID → 两批（1000 + 200），
// 服务端返回乱序时按 user_id 归并、结果按请求顺序；未命中的 id 省略不报错。
func TestUserDirectory_Contacts_Batching(t *testing.T) {
	ids := make([]string, 0, 1200)
	contacts := map[string]*userv1.UserContact{}
	for i := range 1200 {
		id := uuidLike(i)
		ids = append(ids, id)
		if i%7 == 0 { // 部分未命中
			continue
		}
		contacts[id] = &userv1.UserContact{
			UserId: id, Email: "u@example.com", Name: "n", Language: "en",
		}
	}
	fake := &fakeUserSvc{contacts: contacts, reverse: true}
	dir := NewUserDirectory(newBufconn(t, fake))
	got, err := dir.Contacts(context.Background(), ids)
	require.NoError(t, err)

	_, _, batches := fake.counts()
	require.Len(t, batches, 2, "超 1000 须自动分批")
	require.Len(t, batches[0], 1000)
	require.Len(t, batches[1], 200)

	want := 0
	for i := range ids {
		if i%7 != 0 {
			want++
		}
	}
	require.Len(t, got, want, "未命中省略")
	// 结果须按请求顺序（乱序返回不得影响归并）。
	var wantOrder []string
	for _, id := range ids {
		if _, ok := contacts[id]; ok {
			wantOrder = append(wantOrder, id)
		}
	}
	require.Len(t, got, len(wantOrder))
	for i := range got {
		require.Equal(t, wantOrder[i], got[i].UserID, "第 %d 条须与请求顺序一致", i)
		require.Equal(t, "u@example.com", got[i].Email)
		require.Equal(t, "en", got[i].Language)
	}
}

// uuidLike 生成合法 36 字符 UUID 形态（proto max_len 36）。
func uuidLike(i int) string {
	const hex = "0123456789abcdef"
	b := []byte("00000000-0000-4000-8000-000000000000")
	// 把序号写进最后 12 位十六进制，保持 UUID 形态与唯一性。
	for p := range 12 {
		idx := len(b) - 1 - p
		if b[idx] == '-' {
			idx--
		}
		b[idx] = hex[(i>>(4*p))&0xf]
	}
	return string(b)
}

// TestUserDirectory_Contacts_Empty — 空入参不得发起调用（proto min_items 1）。
func TestUserDirectory_Contacts_Empty(t *testing.T) {
	fake := &fakeUserSvc{}
	dir := NewUserDirectory(newBufconn(t, fake))
	got, err := dir.Contacts(context.Background(), nil)
	require.NoError(t, err)
	require.Empty(t, got)
	_, _, batches := fake.counts()
	require.Empty(t, batches, "空入参不应打 gRPC")
}

// TestHandshakeAppError — N5 专用映射只覆盖三码，其余走通用映射并透传 fellBack。
func TestHandshakeAppError(t *testing.T) {
	cases := []struct {
		name     string
		in       error
		wantCode int
		wantHTTP int
		wantMsg  string
		wantFall bool
	}{
		{"not_found_to_401", status.Error(codes.NotFound, "x"), 40100, 401, "invalid or expired token", false},
		{"unavailable_to_503", status.Error(codes.Unavailable, "x"), 50300, 503, "", false},
		{"deadline_to_503", status.Error(codes.DeadlineExceeded, "x"), 50300, 503, "", false},
		{"permission_denied", status.Error(codes.PermissionDenied, "x"), 40300, 403, "", false},
		{"unknown_falls_back", status.Error(codes.Unknown, "x"), 50000, 500, "", true},
		{"unimplemented_to_501", status.Error(codes.Unimplemented, "x"), 50000, 501, "", false},
		{"invalid_argument", status.Error(codes.InvalidArgument, "x"), 40001, 400, "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// 输入须是适配器产出的包裹错误（保留真实 code + fellBack）。
			wrapped := wrapCallError(c.in)
			got, fellBack := HandshakeAppError(wrapped)
			require.NotNil(t, got)
			require.Equal(t, c.wantCode, got.Code)
			require.Equal(t, c.wantHTTP, got.HTTPStatus)
			require.Equal(t, c.wantFall, fellBack)
			if c.wantMsg != "" {
				require.Equal(t, c.wantMsg, got.Message, "E10 ⑦ 同文案")
			}
		})
	}
}

// TestHandshakeAppError_Nil — nil 输入返回 nil（成功路径不得造错误）。
func TestHandshakeAppError_Nil(t *testing.T) {
	got, fellBack := HandshakeAppError(nil)
	require.Nil(t, got)
	require.False(t, fellBack)
}
