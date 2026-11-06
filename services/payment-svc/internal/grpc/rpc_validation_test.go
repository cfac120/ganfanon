package grpc

import (
	"context"
	"testing"

	commonv1 "github.com/cfac120/ganfanon/proto/gen/go/common/v1"
	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// TestRPC_Validation — protovalidate 拦截契约违约为 InvalidArgument（业务不被调用：
// 断言码为 InvalidArgument 即证明未越过校验层）；合法请求越过白名单与校验层、
// 到达业务层（以各 RPC 的业务返回码为证：Create 成功，其余无记录 → NotFound）。
func TestRPC_Validation(t *testing.T) {
	conn := startTestServer(t, nil)
	client := paymentv1.NewPaymentServiceClient(conn)

	valid := validCreateRequest()
	cases := []struct {
		name string
		call func(ctx context.Context) error
	}{
		{
			name: "Create 缺 Money（required）",
			call: func(ctx context.Context) error {
				req := validCreateRequest()
				req.Amount = nil
				_, err := client.CreatePayment(ctx, req)
				return err
			},
		},
		{
			name: "Create 零枚举 payment_type（not_in:0）",
			call: func(ctx context.Context) error {
				req := validCreateRequest()
				req.PaymentType = paymentv1.PaymentType_PAYMENT_TYPE_UNSPECIFIED
				_, err := client.CreatePayment(ctx, req)
				return err
			},
		},
		{
			name: "Create 零枚举 payment_method（not_in:0）",
			call: func(ctx context.Context) error {
				req := validCreateRequest()
				req.PaymentMethod = paymentv1.PaymentMethod_PAYMENT_METHOD_UNSPECIFIED
				_, err := client.CreatePayment(ctx, req)
				return err
			},
		},
		{
			name: "Create seq=0（gte:1；上限 5 留服务层，PAY17）",
			call: func(ctx context.Context) error {
				req := validCreateRequest()
				req.Seq = 0
				_, err := client.CreatePayment(ctx, req)
				return err
			},
		},
		{
			name: "Query 两键均缺（CEL）",
			call: func(ctx context.Context) error {
				_, err := client.QueryPayment(ctx, &paymentv1.QueryPaymentRequest{})
				return err
			},
		},
		{
			name: "Refund refund_no 不以 biz_no-REFUND- 开头（CEL，PAY7）",
			call: func(ctx context.Context) error {
				_, err := client.Refund(ctx, &paymentv1.RefundRequest{
					RefundNo: "WRONG-REFUND-1",
					BizNo:    "o1-DEPOSIT-1",
				})
				return err
			},
		},
		{
			name: "Stats top_n=-1（gte:0，PAY15）",
			call: func(ctx context.Context) error {
				_, err := client.GetPaymentStats(ctx, &paymentv1.GetPaymentStatsRequest{
					Options: &commonv1.StatsOptions{TopN: -1},
				})
				return err
			},
		},
		{
			name: "Confirm 空 pay_token（min_len:1）",
			call: func(ctx context.Context) error {
				_, err := client.ConfirmPay(ctx, &paymentv1.ConfirmPayRequest{
					PaymentNo: "PAY2026110400000000001",
				})
				return err
			},
		},
	}
	ctx := t.Context()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.call(callerCtx(ctx, "order-svc"))
			require.Error(t, err)
			assert.Equal(t, codes.InvalidArgument, status.Code(err), "应被校验层拦截、不得到达业务")
		})
	}

	t.Run("合法请求越过校验层到达业务层（Create 成功，其余业务返回 NotFound）", func(t *testing.T) {
		calls := []struct {
			name     string
			wantCode codes.Code // codes.OK = 期望成功
			call     func(ctx context.Context) error
		}{
			{
				name:     "Create",
				wantCode: codes.OK,
				call: func(ctx context.Context) error {
					_, err := client.CreatePayment(ctx, valid)
					return err
				},
			},
			{
				name:     "Confirm（业务已实现：无记录 → NotFound）",
				wantCode: codes.NotFound,
				call: func(ctx context.Context) error {
					_, err := client.ConfirmPay(ctx, &paymentv1.ConfirmPayRequest{
						PaymentNo: "PAY2026110400000000001",
						PayToken:  "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
					})
					return err
				},
			},
			{
				name:     "Query 按 payment_no（业务已实现：无记录 → NotFound）",
				wantCode: codes.NotFound,
				call: func(ctx context.Context) error {
					paymentNo := "PAY2026110400000000001"
					_, err := client.QueryPayment(ctx, &paymentv1.QueryPaymentRequest{
						PaymentNo: &paymentNo,
					})
					return err
				},
			},
			{
				name:     "Close（业务已实现：无记录 → NotFound）",
				wantCode: codes.NotFound,
				call: func(ctx context.Context) error {
					_, err := client.ClosePayment(ctx, &paymentv1.ClosePaymentRequest{
						PaymentNo: "PAY2026110400000000001",
					})
					return err
				},
			},
			{
				name:     "Refund（业务已实现：biz_no 无原支付单 → NotFound）",
				wantCode: codes.NotFound,
				call: func(ctx context.Context) error {
					_, err := client.Refund(ctx, &paymentv1.RefundRequest{
						RefundNo: "o9-DEPOSIT-1-REFUND-CANCEL",
						BizNo:    "o9-DEPOSIT-1",
					})
					return err
				},
			},
		}
		for _, tc := range calls {
			t.Run(tc.name, func(t *testing.T) {
				err := tc.call(callerCtx(ctx, "order-svc"))
				if tc.wantCode == codes.OK {
					require.NoError(t, err)
					return
				}
				require.Error(t, err)
				assert.Equal(t, tc.wantCode, status.Code(err), "合法请求应越过校验层到达业务层")
			})
		}
	})

	t.Run("防御分支：直接调用（绕开拦截器）未知枚举 → InvalidArgument，不得静默落 DEPOSIT/ALIPAY", func(t *testing.T) {
		srv := &PaymentServer{}
		req := validCreateRequest()
		req.PaymentType = paymentv1.PaymentType(99)
		_, err := srv.CreatePayment(t.Context(), req)
		require.Error(t, err)
		assert.Equal(t, codes.InvalidArgument, status.Code(err), "未知 payment_type 应被防御分支拦截，而非内嵌默认 Unimplemented")

		req2 := validCreateRequest()
		req2.PaymentMethod = paymentv1.PaymentMethod(99)
		_, err = srv.CreatePayment(t.Context(), req2)
		require.Error(t, err)
		assert.Equal(t, codes.InvalidArgument, status.Code(err), "未知 payment_method 应被防御分支拦截，而非内嵌默认 Unimplemented")
	})

	t.Run("防御分支：QueryPayment 两键皆空（绕开 CEL）→ InvalidArgument，不得 nil 解引用", func(t *testing.T) {
		srv := &PaymentServer{}
		_, err := srv.QueryPayment(t.Context(), &paymentv1.QueryPaymentRequest{})
		require.Error(t, err)
		assert.Equal(t, codes.InvalidArgument, status.Code(err), "两键皆空须由 handler 防御分支拦为 InvalidArgument")
	})
}
