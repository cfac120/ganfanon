package client

import (
	"context"
	"fmt"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/grpcx"
	userv1 "github.com/cfac120/ganfanon/proto/gen/go/user/v1"
)

// contactBatchSize 是 ListUsersByIDs 的单批上限（proto max_items 1000，U10 / N32）。
const contactBatchSize = 1000

// DirectoryUser 是握手所需的最小用户视图（N5）。
type DirectoryUser struct {
	ID      string
	Role    string
	SalesID string
}

// Contact 是邮件投递与 inbox 渲染所需的联系信息（N19 / N32 / N39）。
// Email 属 PII：入日志一律经 logger.MaskEmail（GC46）。
type Contact struct {
	UserID   string
	Email    string
	Name     string
	Language string
}

// UserDirectory 是本服务唯一的出站目录接口（service 只经此接口，不直调 gRPC）。
// 三方法均为只读、可重试 2 次、3s（§一 弹性表 L163）。
type UserDirectory interface {
	User(ctx context.Context, userID string) (DirectoryUser, error)
	RoleMembers(ctx context.Context, role string, regionID uint32) ([]string, error)
	Contacts(ctx context.Context, ids []string) ([]Contact, error)
}

// chainOpt 是 notify-svc→user-svc 的唯一弹性配置（G14 装配点）：
// 独立熔断实例（全项目三处之一）、3s、2 次重试。Downstream 是重试 / 熔断指标的
// service 标签，空值构造期 panic。
func chainOpt() grpcx.ClientChainOpt {
	return grpcx.ClientChainOpt{
		CallerService: "notify-svc",
		Downstream:    "user-svc",
		Timeout:       3 * time.Second,
		MaxRetries:    2,
		Breaker:       grpcx.NewCircuitBreaker("user-svc", 5, 30*time.Second),
	}
}

// Dial 创建到 user-svc 的独立长连接（组件⑨ main 装配一次，服务生命周期内复用）。
func Dial(addr string) (*grpc.ClientConn, error) {
	conn, err := grpc.NewClient(addr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithStatsHandler(otelgrpc.NewClientHandler()),
		grpc.WithChainUnaryInterceptor(grpcx.NewClientUnaryInterceptors(chainOpt())...),
	)
	if err != nil {
		return nil, fmt.Errorf("user client: dial: %w", err)
	}
	return conn, nil
}

type userDirectory struct {
	client userv1.UserServiceClient
}

// NewUserDirectory 由连接构造生产目录客户端。
func NewUserDirectory(conn *grpc.ClientConn) UserDirectory {
	return &userDirectory{client: userv1.NewUserServiceClient(conn)}
}

// User 按 ID 查用户（N5 握手取 sales_id）。NotFound 不属瞬态、不重试。
func (d *userDirectory) User(ctx context.Context, userID string) (DirectoryUser, error) {
	ctx = grpcx.WithRetryable(ctx)
	resp, err := call(ctx, func(ctx context.Context) (*userv1.GetUserResponse, error) {
		return d.client.GetUser(ctx, &userv1.GetUserRequest{UserId: userID})
	})
	if err != nil {
		return DirectoryUser{}, err
	}
	u := resp.GetUser()
	return DirectoryUser{ID: u.GetUserId(), Role: u.GetRole(), SalesID: u.GetSalesId()}, nil
}

// RoleMembers 解析 target_roles（N21）。#22 固定传 regionID=0（全部 active 成员）。
func (d *userDirectory) RoleMembers(ctx context.Context, role string, regionID uint32) ([]string, error) {
	ctx = grpcx.WithRetryable(ctx)
	resp, err := call(ctx, func(ctx context.Context) (*userv1.ListUserIDsByRoleResponse, error) {
		return d.client.ListUserIDsByRole(ctx, &userv1.ListUserIDsByRoleRequest{
			Role: role, RegionId: regionID,
		})
	})
	if err != nil {
		return nil, err
	}
	return resp.GetUserIds(), nil
}

// Contacts 批量取联系信息，超 1000 自动分批；按 UserContact.user_id 归并，
// 结果按请求顺序返回，未命中的 id 省略不报错（proto 契约，N32）。
func (d *userDirectory) Contacts(ctx context.Context, ids []string) ([]Contact, error) {
	if len(ids) == 0 {
		return nil, nil // proto min_items 1：空入参不得发起调用
	}
	ctx = grpcx.WithRetryable(ctx)
	byID := make(map[string]Contact, len(ids))
	for start := 0; start < len(ids); start += contactBatchSize {
		batch := ids[start:min(start+contactBatchSize, len(ids))]
		resp, err := call(ctx, func(ctx context.Context) (*userv1.ListUsersByIDsResponse, error) {
			return d.client.ListUsersByIDs(ctx, &userv1.ListUsersByIDsRequest{UserIds: batch})
		})
		if err != nil {
			return nil, err
		}
		for _, u := range resp.GetUsers() {
			byID[u.GetUserId()] = Contact{
				UserID: u.GetUserId(), Email: u.GetEmail(),
				Name: u.GetName(), Language: u.GetLanguage(),
			}
		}
	}
	out := make([]Contact, 0, len(ids))
	for _, id := range ids {
		if c, ok := byID[id]; ok {
			out = append(out, c)
		}
	}
	return out, nil
}

// HandshakeAppError 是 WS 握手的专用映射（N5，2026-11-24 登记）：只覆盖三码——
// NotFound → 401（身份无法建立，文案同验签失败 E10 ⑦）；
// Unavailable / DeadlineExceeded（含重试耗尽、熔断拒绝）→ 503；
// 其余取通用映射结果并透传 fellBack，供调用点落 user_directory_fallback 审计（N38 / E11）。
// 不自建映射表：三码之外一律走 apperr.FromGRPCErrorWithFallback。
func HandshakeAppError(err error) (*apperr.AppError, bool) {
	if err == nil {
		return nil, false
	}
	switch status.Code(err) {
	case codes.NotFound:
		return apperr.ErrUnauthorized.WithMessage("invalid or expired token"), false
	case codes.Unavailable, codes.DeadlineExceeded:
		// 取局部副本地址：不得返回指向包级哨兵的指针（改写即污染全进程）。
		e := apperr.ErrServiceUnavailable
		return &e, false
	case codes.Unimplemented:
		e := apperr.ErrInternal
		e.HTTPStatus = apperr.GRPCCodeToHTTP(codes.Unimplemented)
		return &e, false
	}
	if ae, fellBack := mappedAppError(err); ae != nil {
		return ae, fellBack
	}
	return apperr.FromGRPCErrorWithFallback(err)
}
