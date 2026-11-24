package client

import (
	"context"
	"errors"
	"testing"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/grpcx"
	"github.com/cfac120/ganfanon/pkg/testutil"
	cav1 "github.com/cfac120/ganfanon/proto/gen/go/ca/v1"
	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	productv1 "github.com/cfac120/ganfanon/proto/gen/go/product/v1"
	userv1 "github.com/cfac120/ganfanon/proto/gen/go/user/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// callRecorder 记录每次调用的 ctx retryable 标记与调用次数（适配器层只发一次，
// 重试是拦截器职责；写方法永不标记 = 拦截器不会重试）。
type callRecorder struct {
	calls     int
	retryable []bool
	err       error
}

func (r *callRecorder) record(ctx context.Context) error {
	r.calls++
	r.retryable = append(r.retryable, grpcx.IsRetryable(ctx))
	return r.err
}

// —— 假 proto 客户端（嵌入接口只覆盖被测方法，窄构造点注入）——

type fakePayment struct {
	paymentv1.PaymentServiceClient
	rec callRecorder
}

func (f *fakePayment) CreatePayment(ctx context.Context, _ *paymentv1.CreatePaymentRequest, _ ...grpc.CallOption) (*paymentv1.CreatePaymentResponse, error) {
	return &paymentv1.CreatePaymentResponse{}, f.rec.record(ctx)
}
func (f *fakePayment) ConfirmPay(ctx context.Context, _ *paymentv1.ConfirmPayRequest, _ ...grpc.CallOption) (*paymentv1.ConfirmPayResponse, error) {
	return &paymentv1.ConfirmPayResponse{}, f.rec.record(ctx)
}
func (f *fakePayment) Refund(ctx context.Context, _ *paymentv1.RefundRequest, _ ...grpc.CallOption) (*paymentv1.RefundResponse, error) {
	return &paymentv1.RefundResponse{}, f.rec.record(ctx)
}
func (f *fakePayment) ClosePayment(ctx context.Context, _ *paymentv1.ClosePaymentRequest, _ ...grpc.CallOption) (*paymentv1.ClosePaymentResponse, error) {
	return &paymentv1.ClosePaymentResponse{}, f.rec.record(ctx)
}
func (f *fakePayment) QueryPayment(ctx context.Context, _ *paymentv1.QueryPaymentRequest, _ ...grpc.CallOption) (*paymentv1.QueryPaymentResponse, error) {
	return &paymentv1.QueryPaymentResponse{}, f.rec.record(ctx)
}

type fakeProduct struct {
	productv1.ProductServiceClient
	rec callRecorder
}

func (f *fakeProduct) GetSku(ctx context.Context, _ *productv1.GetSkuRequest, _ ...grpc.CallOption) (*productv1.GetSkuResponse, error) {
	return &productv1.GetSkuResponse{}, f.rec.record(ctx)
}
func (f *fakeProduct) GetProductPrice(ctx context.Context, _ *productv1.GetProductPriceRequest, _ ...grpc.CallOption) (*productv1.GetProductPriceResponse, error) {
	return &productv1.GetProductPriceResponse{}, f.rec.record(ctx)
}

type fakeCoupon struct {
	productv1.CouponServiceClient
	rec callRecorder
}

func (f *fakeCoupon) ValidateCoupon(ctx context.Context, _ *productv1.ValidateCouponRequest, _ ...grpc.CallOption) (*productv1.ValidateCouponResponse, error) {
	return &productv1.ValidateCouponResponse{}, f.rec.record(ctx)
}
func (f *fakeCoupon) RedeemCoupon(ctx context.Context, _ *productv1.RedeemCouponRequest, _ ...grpc.CallOption) (*productv1.RedeemCouponResponse, error) {
	return &productv1.RedeemCouponResponse{}, f.rec.record(ctx)
}
func (f *fakeCoupon) RollbackCoupon(ctx context.Context, _ *productv1.RollbackCouponRequest, _ ...grpc.CallOption) (*productv1.RollbackCouponResponse, error) {
	return &productv1.RollbackCouponResponse{}, f.rec.record(ctx)
}
func (f *fakeCoupon) QueryCouponOperation(ctx context.Context, _ *productv1.QueryCouponOperationRequest, _ ...grpc.CallOption) (*productv1.QueryCouponOperationResponse, error) {
	return &productv1.QueryCouponOperationResponse{}, f.rec.record(ctx)
}

type fakeContract struct {
	cav1.ContractServiceClient
	rec callRecorder
}

func (f *fakeContract) ContractRender(ctx context.Context, _ *cav1.ContractRenderRequest, _ ...grpc.CallOption) (*cav1.ContractRenderResponse, error) {
	return &cav1.ContractRenderResponse{}, f.rec.record(ctx)
}
func (f *fakeContract) SubmitSignature(ctx context.Context, _ *cav1.SubmitSignatureRequest, _ ...grpc.CallOption) (*cav1.SubmitSignatureResponse, error) {
	return &cav1.SubmitSignatureResponse{}, f.rec.record(ctx)
}
func (f *fakeContract) VoidContract(ctx context.Context, _ *cav1.VoidContractRequest, _ ...grpc.CallOption) (*cav1.VoidContractResponse, error) {
	return &cav1.VoidContractResponse{}, f.rec.record(ctx)
}
func (f *fakeContract) GetContractStatus(ctx context.Context, _ *cav1.GetContractStatusRequest, _ ...grpc.CallOption) (*cav1.GetContractStatusResponse, error) {
	return &cav1.GetContractStatusResponse{}, f.rec.record(ctx)
}

type fakeUser struct {
	userv1.UserServiceClient
	rec callRecorder
}

func (f *fakeUser) GetUser(ctx context.Context, _ *userv1.GetUserRequest, _ ...grpc.CallOption) (*userv1.GetUserResponse, error) {
	return &userv1.GetUserResponse{}, f.rec.record(ctx)
}

// TestClient_RetryableMarkers — §一弹性表：仅幂等读方法标记 WithRetryable；
// CreatePayment / ConfirmPay / Refund / ClosePayment / RedeemCoupon / RollbackCoupon
// 永不标记（超时改走幂等查询）；适配器层每方法只发一次调用。
func TestClient_RetryableMarkers(t *testing.T) {
	t.Run("payment 五方法", func(t *testing.T) {
		f := &fakePayment{}
		c := newPaymentClient(f)
		ctx := context.Background()
		_, _ = c.CreatePayment(ctx, &paymentv1.CreatePaymentRequest{})
		_, _ = c.ConfirmPay(ctx, &paymentv1.ConfirmPayRequest{})
		_, _ = c.Refund(ctx, &paymentv1.RefundRequest{})
		_, _ = c.ClosePayment(ctx, &paymentv1.ClosePaymentRequest{})
		_, _ = c.QueryPayment(ctx, &paymentv1.QueryPaymentRequest{})
		require.Equal(t, 5, f.rec.calls)
		assert.Equal(t, []bool{false, false, false, false, true}, f.rec.retryable,
			"仅 QueryPayment 可重试；四个写方法永不标记")
	})
	t.Run("product 价格路径两方法", func(t *testing.T) {
		f := &fakeProduct{}
		c := newProductCatalogClient(f)
		ctx := context.Background()
		_, _ = c.GetSku(ctx, &productv1.GetSkuRequest{})
		_, _ = c.GetProductPrice(ctx, &productv1.GetProductPriceRequest{})
		assert.Equal(t, []bool{true, true}, f.rec.retryable)
	})
	t.Run("coupon 四方法", func(t *testing.T) {
		f := &fakeCoupon{}
		c := newCouponClient(f)
		ctx := context.Background()
		_, _ = c.ValidateCoupon(ctx, &productv1.ValidateCouponRequest{})
		_, _ = c.RedeemCoupon(ctx, &productv1.RedeemCouponRequest{})
		_, _ = c.RollbackCoupon(ctx, &productv1.RollbackCouponRequest{})
		_, _ = c.QueryCouponOperation(ctx, &productv1.QueryCouponOperationRequest{})
		assert.Equal(t, []bool{true, false, false, true}, f.rec.retryable,
			"Redeem/Rollback 永不标记；Validate/QueryCouponOperation 可重试")
	})
	t.Run("contract 四方法全可重试", func(t *testing.T) {
		f := &fakeContract{}
		c := newContractClient(f)
		ctx := context.Background()
		_, _ = c.ContractRender(ctx, &cav1.ContractRenderRequest{})
		_, _ = c.SubmitSignature(ctx, &cav1.SubmitSignatureRequest{})
		_, _ = c.VoidContract(ctx, &cav1.VoidContractRequest{})
		_, _ = c.GetContractStatus(ctx, &cav1.GetContractStatusRequest{})
		assert.Equal(t, []bool{true, true, true, true}, f.rec.retryable)
	})
	t.Run("user GetUser 可重试", func(t *testing.T) {
		f := &fakeUser{}
		c := newUserClient(f)
		_, _ = c.GetUser(context.Background(), &userv1.GetUserRequest{})
		assert.Equal(t, []bool{true}, f.rec.retryable)
	})
}

// TestClient_WriteTimeoutSingleCall — 写方法超时后适配器只发起一次（不盲重试；
// 结果未知由 service 改走幂等查询裁决）。
func TestClient_WriteTimeoutSingleCall(t *testing.T) {
	f := &fakePayment{rec: callRecorder{err: status.Error(codes.DeadlineExceeded, "upstream timeout")}}
	c := newPaymentClient(f)
	_, err := c.CreatePayment(context.Background(), &paymentv1.CreatePaymentRequest{})
	require.Error(t, err)
	assert.Equal(t, 1, f.rec.calls, "写方法超时只发一次")
	assert.False(t, f.rec.retryable[0])
	assert.ErrorIs(t, err, apperr.ErrStatusGatewayTimeout, "DeadlineExceeded 映射保留")
}

// TestClient_ErrorClassification — 保留真实 gRPC code 经 apperr 映射（E7/E13）；
// 未登记 code 兜底 ErrInternal 且 FellBack=true、原始错误可追溯（service 据此 WARN 审计）。
func TestClient_ErrorClassification(t *testing.T) {
	t.Run("NotFound → ErrNotFound 不兜底", func(t *testing.T) {
		f := &fakeUser{rec: callRecorder{err: status.Error(codes.NotFound, "user not found")}}
		_, err := newUserClient(f).GetUser(context.Background(), &userv1.GetUserRequest{})
		require.ErrorIs(t, err, apperr.ErrNotFound)
		assert.False(t, FellBack(err))
	})
	t.Run("FailedPrecondition → ErrFailedPrecondition", func(t *testing.T) {
		f := &fakeProduct{rec: callRecorder{err: status.Error(codes.FailedPrecondition, "product is not on sale")}}
		_, err := newProductCatalogClient(f).GetSku(context.Background(), &productv1.GetSkuRequest{})
		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		assert.False(t, FellBack(err))
	})
	t.Run("Aborted → ErrFailedPrecondition（瞬态裁决交 service）", func(t *testing.T) {
		f := &fakeCoupon{rec: callRecorder{err: status.Error(codes.Aborted, "redeem in flight")}}
		_, err := newCouponClient(f).RedeemCoupon(context.Background(), &productv1.RedeemCouponRequest{})
		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		assert.False(t, FellBack(err))
	})
	t.Run("Unknown → 兜底 ErrInternal + FellBack + 原始错误保留", func(t *testing.T) {
		orig := status.Error(codes.Unknown, "weird upstream failure")
		f := &fakeContract{rec: callRecorder{err: orig}}
		_, err := newContractClient(f).ContractRender(context.Background(), &cav1.ContractRenderRequest{})
		require.ErrorIs(t, err, apperr.ErrInternal)
		require.True(t, FellBack(err), "未登记 code 必须携带兜底信号")
		assert.ErrorIs(t, err, orig, "原始 gRPC 错误必须可经 errors.Is 追溯")
	})
	t.Run("非 gRPC 错误 → 兜底", func(t *testing.T) {
		f := &fakePayment{rec: callRecorder{err: errors.New("connection reset")}}
		_, err := newPaymentClient(f).QueryPayment(context.Background(), &paymentv1.QueryPaymentRequest{})
		require.ErrorIs(t, err, apperr.ErrInternal)
		assert.True(t, FellBack(err))
	})
	t.Run("成功路径不映射", func(t *testing.T) {
		f := &fakePayment{}
		resp, err := newPaymentClient(f).QueryPayment(context.Background(), &paymentv1.QueryPaymentRequest{})
		require.NoError(t, err)
		require.NotNil(t, resp)
		assert.False(t, FellBack(nil))
	})
}

func TestAuditFallback(t *testing.T) {
	recorded := testutil.ObserverLogger(t)
	f := &fakeContract{rec: callRecorder{err: status.Error(codes.Unknown, "weird upstream failure")}}
	_, err := newContractClient(f).ContractRender(context.Background(), &cav1.ContractRenderRequest{})
	require.True(t, FellBack(err))
	AuditFallback(context.Background(), err, "u1", "create_order", "order:o1", "failed")
	logs := recorded.FilterMessage("audit_failure").All()
	require.Len(t, logs, 1)
	fields := logs[0].ContextMap()
	assert.Equal(t, "u1", fields["user_id"])
	assert.Equal(t, "create_order", fields["action"])
	assert.Equal(t, "order:o1", fields["resource"])
	assert.Equal(t, "failed", fields["result"])
	assert.Contains(t, fields["error"], "weird upstream failure")
	AuditFallback(context.Background(), errors.New("ordinary local error"), "u1", "create_order", "order:o1", "failed")
	assert.Len(t, recorded.FilterMessage("audit_failure").All(), 1, "非兜底错误不得重复审计")
}
