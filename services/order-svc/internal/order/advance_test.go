package order

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/certreason"
	cav1 "github.com/cfac120/ganfanon/proto/gen/go/ca/v1"
	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	productv1 "github.com/cfac120/ganfanon/proto/gen/go/product/v1"
	"github.com/cfac120/ganfanon/services/order-svc/internal/event"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// signInput 合法签章入参（64 位小写 hex / 标准 base64 / 合法 IP）。
func signInput() SignatureInput {
	hash := strings.Repeat("ab", 32)
	return SignatureInput{
		CertID:       "cert-1",
		DocumentHash: hash,
		Signature:    base64.StdEncoding.EncodeToString([]byte("signature-bytes")),
		ClientIP:     "203.0.113.7",
	}
}

// setupAdvance 配置裁决测试的 store/事件记录。
func setupAdvance(t *testing.T, d *Deps, fs *fakeStore, o *model.Order, refs []model.PaymentRef) *[]string {
	t.Helper()
	fs.getOrder = func(_ context.Context, _ string) (*model.Order, error) { return o, nil }
	fs.getOrderTx = func(_ context.Context, _ *sql.Tx, _ string, _ bool) (*model.Order, error) { return o, nil }
	fs.getDetail = func(_ context.Context, _ string) (*model.OrderDetail, error) { return detailOf(o), nil }
	fs.listPayments = func(_ context.Context, _ string, _ model.PaymentType) ([]model.PaymentRef, error) { return refs, nil }
	var events []string
	d.InsertEvent = func(_ context.Context, _ *sql.Tx, _, pascalType string, _ any) error {
		events = append(events, pascalType)
		return nil
	}
	return &events
}

func successRef() model.PaymentRef {
	no := "PAY-1"
	return model.PaymentRef{OrderID: "o1", PaymentType: model.PaymentDeposit, Seq: 1, BizNo: "o1-DEPOSIT-1", PaymentNo: &no, Status: model.PaymentSuccess}
}

// TestSubmitSignature_FormatValidation — CR5 / CT3：hex 64 位小写 → 32 字节、
// 标准 base64 ≤4096 字节、XFF 首段 netip 校验；任一非法 400 且不调 CA。
func TestSubmitSignature_FormatValidation(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(in *SignatureInput)
	}{
		{"hex 63 位", func(in *SignatureInput) { in.DocumentHash = strings.Repeat("a", 63) }},
		{"hex 大写", func(in *SignatureInput) { in.DocumentHash = strings.Repeat("AB", 32) }},
		{"hex 非十六进制", func(in *SignatureInput) { in.DocumentHash = strings.Repeat("zz", 32) }},
		{"base64 非法", func(in *SignatureInput) { in.Signature = "!!!not-base64!!!" }},
		{"base64 URL 变体", func(in *SignatureInput) { in.Signature = base64.URLEncoding.EncodeToString([]byte{0xfb, 0xff}) }},
		{"签名超 4096 字节", func(in *SignatureInput) { in.Signature = base64.StdEncoding.EncodeToString(make([]byte, 4097)) }},
		{"IP 非法", func(in *SignatureInput) { in.ClientIP = "999.1.1.1" }},
		{"IP 空", func(in *SignatureInput) { in.ClientIP = "" }},
		{"cert_id 空", func(in *SignatureInput) { in.CertID = "" }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d, fs, _, _, _, fct, _, _, _ := testDeps(t)
			o := pendingOrder()
			setupAdvance(t, &d, fs, o, nil)
			in := signInput()
			c.mutate(&in)
			_, err := NewOrderService(d).SubmitSignature(context.Background(), "o1", o.CustomerID, in)
			require.ErrorIs(t, err, apperr.ErrInvalidParam)
			assert.Nil(t, fct.submitReq, "格式非法不得调 CA")
		})
	}
}

// TestSubmitSignature_Matrix — CR5 签章矩阵：首签写 CA timestamp + #6 同事务；
// CA 已签本地 NULL 自愈取 resp.Timestamp（不得用 Clock）；本地已签不重写不重发；
// 本地已签 + DEPOSIT SUCCESS 补推进；verified=false 只经 certreason.Map。
func TestSubmitSignature_Matrix(t *testing.T) {
	caTime := time.Date(2026, 11, 21, 7, 0, 0, 0, time.UTC)
	t.Run("首签 → 写 CA timestamp + #6 同事务", func(t *testing.T) {
		d, fs, _, _, _, fct, _, _, log := testDeps(t)
		o := pendingOrder()
		events := setupAdvance(t, &d, fs, o, nil)
		fct.submit = &cav1.SubmitSignatureResponse{Verified: true, SignatureId: "sig-1", Timestamp: timestamppb.New(caTime)}
		var writtenAt time.Time
		fs.writeSigned = func(_ context.Context, _ *sql.Tx, _ string, _ int, at time.Time) (bool, error) {
			writtenAt = at
			return true, nil
		}
		res, err := NewOrderService(d).SubmitSignature(context.Background(), "o1", o.CustomerID, signInput())
		require.NoError(t, err)
		assert.True(t, res.Verified)
		assert.Equal(t, "sig-1", res.SignatureID)
		assert.True(t, writtenAt.Equal(caTime), "签章时间取 CA 响应 timestamp")
		assert.Equal(t, []string{event.TypeContractSigned}, *events, "只发一条 #6")
		// hex 解码为 32 字节二进制入参（不得透传 hex 文本）。
		require.Len(t, fct.submitReq.DocumentHash, 32)
		want, _ := hex.DecodeString(signInput().DocumentHash)
		assert.Equal(t, want, fct.submitReq.DocumentHash)
		assert.Equal(t, "203.0.113.7", fct.submitReq.ClientIp)
		assert.Contains(t, log.names(), "WriteContractSignedAtTx")
	})
	t.Run("CA 已签本地 NULL 自愈 → 时间严格等于 resp.Timestamp", func(t *testing.T) {
		d, fs, _, _, _, fct, _, _, _ := testDeps(t)
		o := pendingOrder()
		setupAdvance(t, &d, fs, o, nil)
		// Clock 当前值（08:00）与 CA timestamp（07:00）不同——自愈不得用本地当前时间。
		fct.status = &cav1.GetContractStatusResponse{Status: cav1.ContractStatus_CONTRACT_STATUS_SIGNED}
		fct.submit = &cav1.SubmitSignatureResponse{Verified: true, SignatureId: "sig-old", Timestamp: timestamppb.New(caTime)}
		var writtenAt time.Time
		fs.writeSigned = func(_ context.Context, _ *sql.Tx, _ string, _ int, at time.Time) (bool, error) {
			writtenAt = at
			return true, nil
		}
		_, err := NewOrderService(d).SubmitSignature(context.Background(), "o1", o.CustomerID, signInput())
		require.NoError(t, err)
		assert.True(t, writtenAt.Equal(caTime))
		assert.False(t, writtenAt.Equal(d.Clock.Now()))
	})
	t.Run("本地已签无待推进 → 不重写不重发 #6", func(t *testing.T) {
		d, fs, _, _, _, fct, _, _, log := testDeps(t)
		o := pendingOrder()
		signed := caTime
		o.ContractSignedAt = &signed
		events := setupAdvance(t, &d, fs, o, nil)
		fct.submit = &cav1.SubmitSignatureResponse{Verified: true, SignatureId: "sig-1", Timestamp: timestamppb.New(caTime)}
		res, err := NewOrderService(d).SubmitSignature(context.Background(), "o1", o.CustomerID, signInput())
		require.NoError(t, err)
		assert.True(t, res.Verified)
		assert.Empty(t, *events, "不得重复发布 #6")
		assert.NotContains(t, log.names(), "WriteContractSignedAtTx")
	})
	t.Run("本地已签 + DEPOSIT SUCCESS → 先补推进再返回", func(t *testing.T) {
		d, fs, _, _, fcp, fct, _, _, log := testDeps(t)
		o := pendingOrder()
		signed := caTime
		o.ContractSignedAt = &signed
		events := setupAdvance(t, &d, fs, o, []model.PaymentRef{successRef()})
		fct.submit = &cav1.SubmitSignatureResponse{Verified: true, SignatureId: "sig-1", Timestamp: timestamppb.New(caTime)}
		_, err := NewOrderService(d).SubmitSignature(context.Background(), "o1", o.CustomerID, signInput())
		require.NoError(t, err)
		assert.NotContains(t, log.names(), "WriteContractSignedAtTx", "不重写本地列")
		assert.Contains(t, log.names(), "AdvanceOrderTx:confirmed_at", "补推进 PENDING→CONFIRMED")
		assert.Contains(t, log.names(), "AdvanceOrderTx:sourcing_at", "补推进 CONFIRMED→SOURCING")
		assert.Contains(t, *events, event.TypeOrderDepositPaid)
		assert.Contains(t, *events, event.TypeOrderConfirmed)
		assert.NotContains(t, *events, event.TypeContractSigned, "不重发 #6")
		assert.Nil(t, fcp.valReq)
	})
	t.Run("verified=false → 200 + reason_code 只经 certreason.Map", func(t *testing.T) {
		d, fs, _, _, _, fct, _, _, log := testDeps(t)
		o := pendingOrder()
		events := setupAdvance(t, &d, fs, o, nil)
		fct.submit = &cav1.SubmitSignatureResponse{Verified: false, Reason: "certificate revoked by CA"}
		res, err := NewOrderService(d).SubmitSignature(context.Background(), "o1", o.CustomerID, signInput())
		require.NoError(t, err, "verified=false 是 200 业务分支")
		assert.False(t, res.Verified)
		assert.Equal(t, certreason.Map("certificate revoked by CA"), res.ReasonCode)
		assert.Equal(t, certreason.CodeCertificateRevoked, res.ReasonCode)
		assert.Empty(t, *events, "不写时间不发 #6")
		assert.NotContains(t, log.names(), "WriteContractSignedAtTx")
	})
	t.Run("取消声明存在 → 409", func(t *testing.T) {
		d, fs, _, _, _, fct, _, _, _ := testDeps(t)
		o := pendingOrder()
		cr := o.CreatedAt.Add(time.Minute)
		o.CancelRequestedAt = &cr
		setupAdvance(t, &d, fs, o, nil)
		fct.submit = &cav1.SubmitSignatureResponse{Verified: true, Timestamp: timestamppb.New(caTime)}
		fs.writeSigned = func(_ context.Context, _ *sql.Tx, _ string, _ int, _ time.Time) (bool, error) { return false, nil }
		_, err := NewOrderService(d).SubmitSignature(context.Background(), "o1", o.CustomerID, signInput())
		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		assert.Nil(t, fct.submitReq, "取消声明后不得再向 CA 提交签章")
	})
	t.Run("合同 voided → 409 且不调 SubmitSignature", func(t *testing.T) {
		d, fs, _, _, _, fct, _, _, _ := testDeps(t)
		o := pendingOrder()
		setupAdvance(t, &d, fs, o, nil)
		fct.status = &cav1.GetContractStatusResponse{Status: cav1.ContractStatus_CONTRACT_STATUS_VOIDED}
		_, err := NewOrderService(d).SubmitSignature(context.Background(), "o1", o.CustomerID, signInput())
		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		assert.Nil(t, fct.submitReq, "合同前置校验须在签章 RPC 之前")
	})
	t.Run("无合同记录 → 409", func(t *testing.T) {
		d, fs, _, _, _, fct, _, _, _ := testDeps(t)
		o := pendingOrder()
		setupAdvance(t, &d, fs, o, nil)
		fct.statusErr = status.Error(codes.NotFound, "no contract")
		_, err := NewOrderService(d).SubmitSignature(context.Background(), "o1", o.CustomerID, signInput())
		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	})
	t.Run("本地已签 + 合同 voided → 幂等重放优先于合同前置", func(t *testing.T) {
		d, fs, _, _, _, fct, _, _, _ := testDeps(t)
		o := pendingOrder()
		signed := caTime
		o.ContractSignedAt = &signed
		setupAdvance(t, &d, fs, o, nil)
		fct.status = &cav1.GetContractStatusResponse{Status: cav1.ContractStatus_CONTRACT_STATUS_VOIDED}
		fct.submit = &cav1.SubmitSignatureResponse{Verified: true, SignatureId: "sig-1", Timestamp: timestamppb.New(caTime)}
		res, err := NewOrderService(d).SubmitSignature(context.Background(), "o1", o.CustomerID, signInput())
		require.NoError(t, err)
		assert.True(t, res.Verified)
	})
}

// TestAdvanceDeposit_AdvancePaths — OR4 / OR6 / CR5 统一裁决（先签后付 / 先付后签）：
// 合同未签保持 PENDING / 双就绪同事务双段推进 + ClaimProcessed / sales_id 空 #4 跳过 /
// REST 查单路径免 Claim 仍双段推进。
func TestAdvanceDeposit_AdvancePaths(t *testing.T) {
	t.Run("合同未签 → 保持 PENDING 不推进", func(t *testing.T) {
		d, fs, _, _, fcp, _, _, _, log := testDeps(t)
		o := pendingOrder()
		events := setupAdvance(t, &d, fs, o, []model.PaymentRef{successRef()})
		require.NoError(t, advanceDeposit(context.Background(), d, "o1", "ev-1"))
		assert.Empty(t, *events)
		assert.NotContains(t, log.names(), "AdvanceOrderTx:confirmed_at")
		assert.Nil(t, fcp.valReq)
	})
	t.Run("双就绪无券 → 单事务双段推进 + #4 + order.confirmed + Claim", func(t *testing.T) {
		d, fs, _, _, fcp, _, _, _, log := testDeps(t)
		o := pendingOrder()
		signed := o.CreatedAt.Add(time.Minute)
		o.ContractSignedAt = &signed
		events := setupAdvance(t, &d, fs, o, []model.PaymentRef{successRef()})
		require.NoError(t, advanceDeposit(context.Background(), d, "o1", "ev-1"))
		ns := log.names()
		// OR6 原子性：两段推进 + 两事件 + Claim 在同一 TxBegin/TxEnd 内。
		begin, end := -1, -1
		for i, n := range ns {
			if n == "TxBegin" && begin == -1 {
				begin = i
			}
			if n == "TxEnd" {
				end = i
			}
		}
		require.Greater(t, end, begin)
		inside := ns[begin:end]
		assert.Contains(t, inside, "AdvanceOrderTx:confirmed_at")
		assert.Contains(t, inside, "AdvanceOrderTx:sourcing_at")
		assert.Contains(t, inside, "ClaimProcessed:payment.succeeded")
		assert.Equal(t, []string{event.TypeOrderDepositPaid, event.TypeOrderConfirmed}, *events)
		assert.Nil(t, fcp.valReq, "无券订单跳过 RedeemCoupon")
	})
	t.Run("sales_id 空 → 推进照常、#4 跳过 + WARN（O1 防御口径）", func(t *testing.T) {
		d, fs, _, _, _, _, _, _, log, obs := testDepsWithObs(t)
		o := pendingOrder()
		o.SalesID = nil // 防御分支：CR2 ① 无绑定销售阻断创建，正常运行不可达
		signed := o.CreatedAt.Add(time.Minute)
		o.ContractSignedAt = &signed
		events := setupAdvance(t, &d, fs, o, []model.PaymentRef{successRef()})
		require.NoError(t, advanceDeposit(context.Background(), d, "o1", "ev-1"))
		assert.Contains(t, log.names(), "AdvanceOrderTx:sourcing_at", "推进不受通知跳过影响")
		assert.Equal(t, []string{event.TypeOrderConfirmed}, *events, "#4 跳过（无路由目标，GC18 要求 target 二者之一），order.confirmed 照发")
		warned := false
		for _, e := range obs.All() {
			if e.Message == "order: sales notification skipped: sales_id is empty" {
				warned = true
			}
		}
		assert.True(t, warned, "跳过须记 WARN")
	})
	t.Run("REST 查单路径无 event_id → 免 Claim 仍双段推进", func(t *testing.T) {
		d, fs, _, _, _, _, _, _, log := testDeps(t)
		o := pendingOrder()
		signed := o.CreatedAt.Add(time.Minute)
		o.ContractSignedAt = &signed
		events := setupAdvance(t, &d, fs, o, []model.PaymentRef{successRef()})
		require.NoError(t, advanceDeposit(context.Background(), d, "o1", ""))
		assert.Contains(t, log.names(), "AdvanceOrderTx:sourcing_at")
		assert.NotContains(t, log.names(), "ClaimProcessed:payment.succeeded")
		assert.Len(t, *events, 2)
	})
}

// TestAdvanceDeposit_CouponRedeem — OR4：有券核销成功推进 / 取消声明存在不核销不推进 /
// 核销瞬态错误先 QueryCouponOperation 裁决（已核销推进、未核销交 OB7）。
func TestAdvanceDeposit_CouponRedeem(t *testing.T) {
	t.Run("有券核销成功 → 推进", func(t *testing.T) {
		d, fs, _, _, fcp, _, _, _, _ := testDeps(t)
		o := pendingOrder()
		signed := o.CreatedAt.Add(time.Minute)
		o.ContractSignedAt = &signed
		coup := testCoup
		o.CouponID = &coup
		o.CouponAmount = "10.00"
		setupAdvance(t, &d, fs, o, []model.PaymentRef{successRef()})
		fcp.redeem = &productv1.RedeemCouponResponse{Result: productv1.RedeemResult_REDEEM_RESULT_SUCCESS}
		require.NoError(t, advanceDeposit(context.Background(), d, "o1", "ev-1"))
		require.NotNil(t, fcp.redeemReq, "有券必须调 RedeemCoupon")
		assert.Equal(t, testCoup, fcp.redeemReq.CouponId)
		assert.Equal(t, "o1", fcp.redeemReq.OrderId)
		assert.Equal(t, "u1", fcp.redeemReq.CustomerId)
		assert.Equal(t, "10.00", fcp.redeemReq.CouponAmount.Amount)
	})
	t.Run("取消声明存在 → 不核销不推进", func(t *testing.T) {
		d, fs, _, _, fcp, _, _, _, log := testDeps(t)
		o := pendingOrder()
		signed := o.CreatedAt.Add(time.Minute)
		o.ContractSignedAt = &signed
		o.CancelRequestedAt = &signed
		coup := testCoup
		o.CouponID = &coup
		events := setupAdvance(t, &d, fs, o, []model.PaymentRef{successRef()})
		err := advanceDeposit(context.Background(), d, "o1", "ev-cancel")
		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		assert.Nil(t, fcp.redeemReq, "取消声明后不得再核销优惠券")
		assert.Empty(t, *events)
		assert.NotContains(t, log.names(), "AdvanceOrderTx:confirmed_at")
	})
	t.Run("核销瞬态错误 → QueryCouponOperation 已核销则推进", func(t *testing.T) {
		d, fs, _, _, fcp, _, _, _, log := testDeps(t)
		o := pendingOrder()
		signed := o.CreatedAt.Add(time.Minute)
		o.ContractSignedAt = &signed
		coup := testCoup
		o.CouponID = &coup
		setupAdvance(t, &d, fs, o, []model.PaymentRef{successRef()})
		fcp.redeemErr = status.Error(codes.Aborted, "redeem in flight")
		fcp.queryOp = &productv1.QueryCouponOperationResponse{Result: productv1.RedeemResult_REDEEM_RESULT_SUCCESS}
		require.NoError(t, advanceDeposit(context.Background(), d, "o1", "ev-1"))
		assert.Contains(t, log.names(), "QueryCouponOperation")
		assert.Contains(t, log.names(), "AdvanceOrderTx:sourcing_at")
	})
	t.Run("核销瞬态错误 → 查询未核销则返回瞬态错误交 OB7", func(t *testing.T) {
		d, fs, _, _, fcp, _, _, _, log := testDeps(t)
		o := pendingOrder()
		signed := o.CreatedAt.Add(time.Minute)
		o.ContractSignedAt = &signed
		coup := testCoup
		o.CouponID = &coup
		setupAdvance(t, &d, fs, o, []model.PaymentRef{successRef()})
		fcp.redeemErr = status.Error(codes.Unavailable, "timeout")
		fcp.queryOp = &productv1.QueryCouponOperationResponse{Result: productv1.RedeemResult_REDEEM_RESULT_UNSPECIFIED}
		err := advanceDeposit(context.Background(), d, "o1", "ev-1")
		require.Error(t, err, "未核销返回瞬态错误交 OB7 重试")
		assert.NotContains(t, log.names(), "AdvanceOrderTx:confirmed_at")
	})
}

// TestAdvanceDeposit_CancelAndLateEvent — OR4 / OR13：核销业务失败走完整取消编排 /
// 迟到定金事件幂等 / CANCELLED + SUCCESS 确定性退款与回写失败写 Saga。
func TestAdvanceDeposit_CancelAndLateEvent(t *testing.T) {
	t.Run("核销业务失败 → 退定金 + Void + 取消 + 取消事件", func(t *testing.T) {
		d, fs, _, _, fcp, fct, fp, _, log := testDeps(t)
		o := pendingOrder()
		signed := o.CreatedAt.Add(time.Minute)
		o.ContractSignedAt = &signed
		coup := testCoup
		o.CouponID = &coup
		events := setupAdvance(t, &d, fs, o, []model.PaymentRef{successRef()})
		fp.query = &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS, PaymentNo: "PAY-1"}
		fcp.redeem = &productv1.RedeemCouponResponse{Result: productv1.RedeemResult_REDEEM_RESULT_ALREADY_USED}
		fs.declareCancel = func(_ context.Context, _ *sql.Tx, _ string, _ int, _ model.SagaAction) (bool, error) {
			cr := o.CreatedAt.Add(time.Minute)
			o.CancelRequestedAt = &cr
			o.Version++
			return true, nil
		}
		fs.finalizeCancel = func(_ context.Context, _ *sql.Tx, _ string, _ int) (bool, error) {
			o.Status = model.StatusCancelled
			return true, nil
		}
		err := advanceDeposit(context.Background(), d, "o1", "ev-1")
		require.NoError(t, err, "业务失败走取消编排后消费成功")
		require.Len(t, fp.refundReq, 1, "退定金")
		assert.Equal(t, "o1-DEPOSIT-1-REFUND-CANCEL", fp.refundReq[0].RefundNo)
		assert.Equal(t, 1, fct.voidCalls, "VoidContract")
		assert.Contains(t, log.names(), "RollbackCoupon", "券回滚")
		assert.Contains(t, log.names(), "FinalizeCancellationTx", "终态 CAS")
		assert.Contains(t, *events, event.TypeOrderCancelled)
		assert.Contains(t, *events, event.TypeOrderCancelledNotified)
		assert.NotContains(t, *events, event.TypeOrderConfirmed, "不得推进")
	})
	t.Run("迟到定金事件（已 CONFIRMED+）→ 幂等成功不核销不推进", func(t *testing.T) {
		d, fs, _, _, fcp, _, _, _, log := testDeps(t)
		o := pendingOrder()
		o.Status = model.StatusSourcing
		events := setupAdvance(t, &d, fs, o, []model.PaymentRef{successRef()})
		require.NoError(t, advanceDeposit(context.Background(), d, "o1", "ev-late"))
		assert.Empty(t, *events)
		assert.Nil(t, fcp.valReq)
		assert.NotContains(t, log.names(), "AdvanceOrderTx:confirmed_at")
	})
	t.Run("CANCELLED + SUCCESS → 确定性退款 + 指标一次", func(t *testing.T) {
		d, fs, _, _, _, _, fp, _, _ := testDeps(t)
		o := pendingOrder()
		o.Status = model.StatusCancelled
		setupAdvance(t, &d, fs, o, []model.PaymentRef{successRef()})
		fp.query = &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS, PaymentNo: "PAY-1"}
		require.NoError(t, advanceDeposit(context.Background(), d, "o1", "ev-1"))
		require.Len(t, fp.refundReq, 1)
		assert.Equal(t, "o1-DEPOSIT-1-REFUND-CANCEL", fp.refundReq[0].RefundNo)
		assert.Equal(t, "o1-DEPOSIT-1", fp.refundReq[0].BizNo)
		assert.Equal(t, 1, d.Metrics.(*fakeMetrics).get("after_cancel"))
	})
	t.Run("取消后退款回写失败 → 写 Saga 且不计指标", func(t *testing.T) {
		d, fs, _, _, _, _, fp, _, _ := testDeps(t)
		o := pendingOrder()
		o.Status = model.StatusCancelled
		setupAdvance(t, &d, fs, o, []model.PaymentRef{successRef()})
		fp.query = &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS, PaymentNo: "PAY-1"}
		fs.updatePayment = func(_ context.Context, _ *sql.Tx, row model.PaymentRef) error {
			if row.Status == model.PaymentRefunded {
				return errors.New("ledger write failed")
			}
			return nil
		}
		var saga model.SagaCompensation
		fs.upsertSaga = func(_ context.Context, _ *sql.Tx, row model.SagaCompensation) error { saga = row; return nil }
		err := advanceDeposit(context.Background(), d, "o1", "ev-1")
		require.Error(t, err)
		assert.Equal(t, model.SagaRefundAfterCancel, saga.Action)
		assert.Equal(t, "o1-DEPOSIT-1", saga.PaymentBizNo)
		assert.Zero(t, d.Metrics.(*fakeMetrics).get("after_cancel"))
	})
}

// TestAdvanceDeposit_CASRetryAndEarlyReturn — CAS 落败重读已推进幂等成功 /
// SC124 合同未签早退仍只回写事件行 SUCCESS。
func TestAdvanceDeposit_CASRetryAndEarlyReturn(t *testing.T) {
	t.Run("CAS 落败重读已推进 → 幂等成功", func(t *testing.T) {
		d, fs, _, _, _, _, _, _, _ := testDeps(t)
		o := pendingOrder()
		signed := o.CreatedAt.Add(time.Minute)
		o.ContractSignedAt = &signed
		setupAdvance(t, &d, fs, o, []model.PaymentRef{successRef()})
		calls := 0
		fs.advance = func(_ context.Context, _ *sql.Tx, _ string, from model.Status, _ int, _ string) (bool, error) {
			calls++
			if calls == 1 {
				o.Status = model.StatusSourcing // 另一消费者已推进
				return false, nil
			}
			return true, nil
		}
		require.NoError(t, advanceDeposit(context.Background(), d, "o1", "ev-1"))
	})
	t.Run("SC124 合同未签早退仍只回写事件行 SUCCESS", func(t *testing.T) {
		d, fs, _, _, _, _, _, _, _ := testDeps(t)
		o := pendingOrder()
		other := successRef()
		other.BizNo = "o1-DEPOSIT-0"
		setupAdvance(t, &d, fs, o, []model.PaymentRef{other, successRef()})
		var updates []model.PaymentRef
		fs.updatePayment = func(_ context.Context, _ *sql.Tx, row model.PaymentRef) error {
			updates = append(updates, row)
			return nil
		}
		ev := model.PaymentEvent{EventID: "ev-unsigned", OrderID: "o1", BizNo: "o1-DEPOSIT-1", PaymentNo: "PAY-1", PaymentType: model.PaymentDeposit}
		require.NoError(t, NewPaymentCoordinator(d).HandlePaymentEvent(context.Background(), ev, "payment.succeeded"))
		require.Len(t, updates, 1)
		assert.Equal(t, ev.BizNo, updates[0].BizNo)
		assert.Equal(t, model.PaymentSuccess, updates[0].Status)
	})
}

// TestGetContract — CR5 取数机制：先 GetContractStatus；NotFound 404；voided 空 HTML
// 且原样返回 signed_at/voided_at/document_hash；generated/signed 经幂等 ContractRender。
func TestGetContract(t *testing.T) {
	t.Run("无合同 → 404", func(t *testing.T) {
		d, fs, _, _, _, fct, _, _, _ := testDeps(t)
		o := pendingOrder()
		setupAdvance(t, &d, fs, o, nil)
		fct.statusErr = status.Error(codes.NotFound, "no contract")
		_, err := NewOrderService(d).GetContract(context.Background(), "o1", o.CustomerID)
		require.ErrorIs(t, err, apperr.ErrNotFound)
	})
	t.Run("voided → 空 HTML 不调 Render", func(t *testing.T) {
		d, fs, _, _, _, fct, _, _, log := testDeps(t)
		o := pendingOrder()
		setupAdvance(t, &d, fs, o, nil)
		vt := timestamppb.New(o.CreatedAt.Add(time.Hour))
		fct.status = &cav1.GetContractStatusResponse{
			Status: cav1.ContractStatus_CONTRACT_STATUS_VOIDED, DocumentHash: "hash-x", VoidedAt: vt,
		}
		view, err := NewOrderService(d).GetContract(context.Background(), "o1", o.CustomerID)
		require.NoError(t, err)
		assert.Equal(t, "voided", view.Status)
		assert.Empty(t, view.HTML)
		assert.Equal(t, "hash-x", view.DocumentHash)
		require.NotNil(t, view.VoidedAt)
		assert.NotContains(t, log.names(), "ContractRender")
	})
	t.Run("generated → 幂等 Render 回放", func(t *testing.T) {
		d, fs, _, _, _, fct, _, _, _ := testDeps(t)
		o := pendingOrder()
		setupAdvance(t, &d, fs, o, nil)
		fct.status = &cav1.GetContractStatusResponse{Status: cav1.ContractStatus_CONTRACT_STATUS_GENERATED, DocumentHash: "hash-g"}
		view, err := NewOrderService(d).GetContract(context.Background(), "o1", o.CustomerID)
		require.NoError(t, err)
		assert.Equal(t, "generated", view.Status)
		assert.Equal(t, "<html>contract</html>", view.HTML)
		assert.Equal(t, "hash-g", view.DocumentHash, "document_hash 恒取 GetContractStatus，不被 ContractRender 覆盖")
		assert.NotNil(t, fct.renderReq)
	})
}

// TestSubmitSignature_MissingTimestamp — GR102：CA 返回 verified=true 但缺 timestamp
// 时不得把 Unix epoch 写进 orders.contract_signed_at。
func TestSubmitSignature_MissingTimestamp(t *testing.T) {
	d, fs, _, _, _, fct, _, _, log := testDeps(t)
	o := pendingOrder()
	setupAdvance(t, &d, fs, o, nil)
	fct.submit = &cav1.SubmitSignatureResponse{Verified: true}
	_, err := NewOrderService(d).SubmitSignature(context.Background(), "o1", o.CustomerID, signInput())
	require.ErrorIs(t, err, apperr.ErrInternal)
	assert.NotContains(t, log.names(), "WriteContractSignedAtTx")
}
