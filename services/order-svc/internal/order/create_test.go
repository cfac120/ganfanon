package order

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	productv1 "github.com/cfac120/ganfanon/proto/gen/go/product/v1"
	userv1 "github.com/cfac120/ganfanon/proto/gen/go/user/v1"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/cfac120/ganfanon/services/order-svc/internal/store"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	testKey  = "11111111-1111-4111-8111-111111111111"
	testSku  = "22222222-2222-4222-8222-222222222222"
	testSku2 = "33333333-3333-4333-8333-333333333333"
	testCoup = "44444444-4444-4444-8444-444444444444"
)

func validInput() CreateOrderInput {
	return CreateOrderInput{
		Actor:           model.Actor{UserID: "u1", Role: "customer"},
		IdempotencyKey:  testKey,
		Items:           []CreateOrderItem{{SkuID: testSku, Qty: 10, SnapshotPrice: "10.00"}},
		DeliveryAddress: "收货地址",
	}
}

// pendingOrder 落库后的 PENDING 订单（编排复核用）。
func pendingOrder() *model.Order {
	salesID := "s1" // CR2 ①：无绑定销售阻断创建——真实订单 sales_id 恒非空（#4/#6/#12/#13 的路由目标）
	return &model.Order{
		ID: "o1", OrderNo: "ORD-20261121-1", Status: model.StatusPending, Version: 0,
		CustomerID: "u1", CustomerName: "客户", SalesName: "销售", DeliveryAddress: "收货地址",
		SalesID:        &salesID,
		IdempotencyKey: testKey, RegionID: 1, CurrencyCode: "USD",
		TotalAmount: "100.00", CouponAmount: "0.00", QualityStandard: 1,
		CreatedAt: time.Date(2026, 11, 21, 8, 0, 0, 0, time.UTC),
	}
}

func detailOf(o *model.Order) *model.OrderDetail {
	return &model.OrderDetail{Order: *o, Items: []model.OrderItem{{
		ID: "i1", OrderID: o.ID, SkuID: testSku, ProductID: "p1", ProductName: "产品",
		Spec: "规格", Category: "porcelain", Pattern: "花色", Qty: 10, OriginalPrice: "10.00",
	}}}
}

// setupHappy 配置 happy path 的 store 预设。
func setupHappy(fs *fakeStore) {
	o := pendingOrder()
	fs.getOrder = func(_ context.Context, _ string) (*model.Order, error) { return o, nil }
	fs.getDetail = func(_ context.Context, _ string) (*model.OrderDetail, error) { return detailOf(o), nil }
}

// TestCreateOrder_Validation — CR2 入参边界：行数 1–100 / qty 1..2147483647 /
// quality 0–5（指针保留显式 0）/ 地址字符数 ≤255 / UUID 形态；越界 400 且
// 不调任何下游、不落库、不消耗幂等键。
func TestCreateOrder_Validation(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(in *CreateOrderInput)
	}{
		{"空 items", func(in *CreateOrderInput) { in.Items = nil }},
		{"101 行", func(in *CreateOrderInput) {
			in.Items = make([]CreateOrderItem, 101)
			for i := range in.Items {
				in.Items[i] = CreateOrderItem{SkuID: testSku, Qty: 1, SnapshotPrice: "10.00"}
			}
		}},
		{"qty=0", func(in *CreateOrderInput) { in.Items[0].Qty = 0 }},
		{"qty 超上界", func(in *CreateOrderInput) { in.Items[0].Qty = 2147483648 }},
		{"quality=-1", func(in *CreateOrderInput) { q := -1; in.QualityStandard = &q }},
		{"quality=6", func(in *CreateOrderInput) { q := 6; in.QualityStandard = &q }},
		{"地址空", func(in *CreateOrderInput) { in.DeliveryAddress = "" }},
		{"地址 256 字符", func(in *CreateOrderInput) { in.DeliveryAddress = strings.Repeat("地", 256) }},
		{"sku 非 UUID", func(in *CreateOrderInput) { in.Items[0].SkuID = "not-a-uuid" }},
		{"幂等键非 UUID", func(in *CreateOrderInput) { in.IdempotencyKey = "bad-key" }},
		{"coupon 非 UUID", func(in *CreateOrderInput) { c := "bad"; in.CouponID = &c }},
		{"snapshot_price 非法", func(in *CreateOrderInput) { in.Items[0].SnapshotPrice = "1/2" }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d, fs, fu, fc, _, _, _, fseq, log := testDeps(t)
			setupHappy(fs)
			in := validInput()
			c.mutate(&in)
			_, err := NewOrderService(d).CreateOrder(context.Background(), in)
			require.ErrorIs(t, err, apperr.ErrInvalidParam)
			assert.Empty(t, fu.calls, "入参越界不得调下游")
			assert.Empty(t, fc.priceReq)
			assert.Zero(t, fseq.redisCnt, "不消耗取号")
			assert.NotContains(t, log.names(), "InsertOrderWithItemsTx", "不落库")
		})
	}
	t.Run("100 行合法上界", func(t *testing.T) {
		d, fs, _, _, _, _, _, _, _ := testDeps(t)
		setupHappy(fs)
		in := validInput()
		in.Items = make([]CreateOrderItem, 100)
		for i := range in.Items {
			in.Items[i] = CreateOrderItem{SkuID: testSku, Qty: 1, SnapshotPrice: "10.00"}
		}
		_, err := NewOrderService(d).CreateOrder(context.Background(), in)
		require.NoError(t, err)
	})
	t.Run("地址 255 字符合法上界", func(t *testing.T) {
		d, fs, _, _, _, _, _, _, _ := testDeps(t)
		setupHappy(fs)
		in := validInput()
		in.DeliveryAddress = strings.Repeat("地", 255)
		_, err := NewOrderService(d).CreateOrder(context.Background(), in)
		require.NoError(t, err)
	})
}

// TestCreateOrder_ReadonlyChecks — CR2 只读校验前置于落库：无绑定销售 409、
// 价格差异 409 回带差异行、MOQ 400 回带不满足行、券无效 400 无明细、
// 四项金额溢出 400；全部不落库不消耗键。
func TestCreateOrder_ReadonlyChecks(t *testing.T) {
	t.Run("无绑定销售 → 409 sales_unbound", func(t *testing.T) {
		d, fs, fu, fc, _, _, _, _, log := testDeps(t)
		setupHappy(fs)
		fu.resp["u1"] = &userv1.GetUserResponse{User: &userv1.User{UserId: "u1", Name: "客户", Role: "customer", RegionId: 1, SalesId: ""}}
		_, err := NewOrderService(d).CreateOrder(context.Background(), validInput())
		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		assert.Empty(t, fc.priceReq, "① 失败时 ② 尚未执行")
		assert.NotContains(t, log.names(), "InsertOrderWithItemsTx")
	})
	t.Run("价格差异 → 409 + 差异行明细", func(t *testing.T) {
		d, fs, _, fc, _, _, _, _, _ := testDeps(t)
		setupHappy(fs)
		fc.price[testSku] = &productv1.GetProductPriceResponse{Price: money("12.00")}
		_, err := NewOrderService(d).CreateOrder(context.Background(), validInput())
		require.ErrorIs(t, err, apperr.ErrPriceMismatch)
		var re *ReadonlyRejectError
		require.ErrorAs(t, err, &re)
		require.Len(t, re.Details, 1, "价格差异必须回带差异行")
		assert.Equal(t, testSku, re.Details[0].SkuID)
		assert.Equal(t, "12.00", re.Details[0].ServerPrice)
	})
	t.Run("MOQ 不满足 → 400 + 不满足行明细", func(t *testing.T) {
		d, fs, _, fc, _, _, _, _, _ := testDeps(t)
		setupHappy(fs)
		fc.sku[testSku] = &productv1.GetSkuResponse{SkuId: testSku, ProductId: "p1", ProductName: "产品", Spec: "规格", Category: "porcelain", Pattern: "花色", Moq: 20}
		_, err := NewOrderService(d).CreateOrder(context.Background(), validInput())
		require.ErrorIs(t, err, apperr.ErrMoqNotMet)
	})
	t.Run("券无效 → 400 无明细", func(t *testing.T) {
		d, fs, _, _, fcp, _, _, _, _ := testDeps(t)
		setupHappy(fs)
		fcp.validate = &productv1.ValidateCouponResponse{Valid: false, CouponAmount: money("0")}
		in := validInput()
		c := testCoup
		in.CouponID = &c
		_, err := NewOrderService(d).CreateOrder(context.Background(), in)
		require.ErrorIs(t, err, apperr.ErrCouponInvalid)
		var re *ReadonlyRejectError
		assert.NotErrorAs(t, err, &re, "券核验失败不带明细")
	})
	t.Run("券额 ≥ Σ原价 → 400", func(t *testing.T) {
		d, fs, _, _, fcp, _, _, _, _ := testDeps(t)
		setupHappy(fs)
		fcp.validate = &productv1.ValidateCouponResponse{Valid: true, CouponAmount: money("100.00")}
		in := validInput()
		c := testCoup
		in.CouponID = &c
		_, err := NewOrderService(d).CreateOrder(context.Background(), in)
		require.ErrorIs(t, err, apperr.ErrCouponInvalid)
	})
	t.Run("行小计溢出 → 400", func(t *testing.T) {
		d, fs, _, fc, _, _, _, _, _ := testDeps(t)
		setupHappy(fs)
		fc.price[testSku] = &productv1.GetProductPriceResponse{Price: money("9999999999.99")}
		in := validInput()
		in.Items[0].Qty = 2
		in.Items[0].SnapshotPrice = "9999999999.99"
		_, err := NewOrderService(d).CreateOrder(context.Background(), in)
		require.ErrorIs(t, err, apperr.ErrInvalidParam)
	})
	t.Run("券额单独溢出（净额小）→ 400", func(t *testing.T) {
		d, fs, _, _, fcp, _, _, _, _ := testDeps(t)
		setupHappy(fs)
		fcp.validate = &productv1.ValidateCouponResponse{Valid: true, CouponAmount: money("10000000000.00")}
		in := validInput()
		c := testCoup
		in.CouponID = &c
		_, err := NewOrderService(d).CreateOrder(context.Background(), in)
		require.ErrorIs(t, err, apperr.ErrInvalidParam, "超 DECIMAL(12,2) 上界的券额必须被溢出守卫拦截")
	})
	t.Run("质量切换旧价不落单（显式 0 传下游）", func(t *testing.T) {
		d, fs, _, fc, _, _, _, _, _ := testDeps(t)
		setupHappy(fs)
		fc.price[testSku] = &productv1.GetProductPriceResponse{Price: money("9.50")}
		in := validInput()
		q := 0
		in.QualityStandard = &q
		_, err := NewOrderService(d).CreateOrder(context.Background(), in)
		require.ErrorIs(t, err, apperr.ErrPriceMismatch, "服务端实时价与旧快照不一致必须阻断")
		require.Len(t, fc.priceReq, 1)
		require.NotNil(t, fc.priceReq[0].QualityStandard)
		assert.Equal(t, uint32(0), *fc.priceReq[0].QualityStandard, "显式 0 不得缺省成 1")
	})
	t.Run("缺省 quality=1 传下游", func(t *testing.T) {
		d, fs, _, fc, _, _, _, _, _ := testDeps(t)
		setupHappy(fs)
		_, err := NewOrderService(d).CreateOrder(context.Background(), validInput())
		require.NoError(t, err)
		require.Len(t, fc.priceReq, 1)
		require.NotNil(t, fc.priceReq[0].QualityStandard)
		assert.Equal(t, uint32(1), *fc.priceReq[0].QualityStandard)
	})
}

// TestCreateOrder_HappyPath — CR1–CR4 编排顺序与契约：GetUser 客户→销售 →
// GetSku/GetProductPrice → NextRedisOrderNo（事务外）→ CR3 落库 → ContractRender
// （CT2 逐字段）→ 预插 DEPOSIT seq=1 → CreatePayment（30% / ALIPAY / 30min / seq 独立）
// → MarkPrepared CAS → 200 {order, payment_no, pay_token, expire_at}。
func TestCreateOrder_HappyPath(t *testing.T) {
	d, fs, fu, _, fcp, fct, fp, fseq, log := testDeps(t)
	setupHappy(fs)
	fu.resp["u1"] = &userv1.GetUserResponse{User: &userv1.User{UserId: "u1", Name: "客户甲", Role: "customer", RegionId: 2, SalesId: "s1"}}
	fu.resp["s1"] = &userv1.GetUserResponse{User: &userv1.User{UserId: "s1", Name: "销售乙", Role: "sales"}}
	expire := time.Date(2026, 11, 21, 8, 30, 0, 0, time.UTC)
	fp.create = &paymentv1.CreatePaymentResponse{
		PaymentNo: "PAY-9", PayToken: "tok-9", ExpireAt: timestamppb.New(expire),
		Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_INIT, BizNo: "o1-DEPOSIT-1", Seq: 1,
	}
	var inserted *model.Order
	var ledger []model.PaymentRef
	fs.insertOrder = func(_ context.Context, _ *sql.Tx, o *model.Order, items []model.OrderItem) error {
		inserted = o
		return nil
	}
	// 编排复读返回已落库对象（快照一致性）。
	fs.getOrder = func(_ context.Context, _ string) (*model.Order, error) {
		if inserted != nil {
			return inserted, nil
		}
		return pendingOrder(), nil
	}
	fs.getDetail = func(_ context.Context, _ string) (*model.OrderDetail, error) {
		if inserted != nil {
			return detailOf(inserted), nil
		}
		return detailOf(pendingOrder()), nil
	}
	fs.insertPayment = func(_ context.Context, _ *sql.Tx, row model.PaymentRef) error {
		ledger = append(ledger, row)
		return nil
	}
	res, err := NewOrderService(d).CreateOrder(context.Background(), validInput())
	require.NoError(t, err)
	assert.Equal(t, "PAY-9", res.PaymentNo)
	assert.Equal(t, "tok-9", res.PayToken)
	assert.True(t, res.ExpireAt.Equal(expire))

	// 顺序断言（CR2 前置 / 取号在事务外 / ④⑤⑥ 不可颠倒）。
	ns := log.names()
	idx := func(name string) int {
		for i, n := range ns {
			if n == name {
				return i
			}
		}
		return -1
	}
	require.Less(t, idx("GetUser:u1"), idx("GetUser:s1"))
	require.Less(t, idx("GetUser:s1"), idx("GetSku:"+testSku))
	require.Less(t, idx("GetProductPrice:"+testSku), idx("NextRedisOrderNo"))
	require.Less(t, idx("NextRedisOrderNo"), idx("TxBegin"))
	require.Less(t, idx("InsertOrderWithItemsTx"), idx("ContractRender"))
	require.Less(t, idx("ContractRender"), idx("InsertPaymentTx"))
	require.Less(t, idx("InsertPaymentTx"), idx("CreatePayment"))
	require.Less(t, idx("CreatePayment"), idx("MarkPreparedTx"))
	assert.Equal(t, 1, fseq.redisCnt, "取号只调一次")
	assert.Zero(t, fseq.dbCalls)
	assert.Empty(t, fcp.valReq, "无券订单跳过 ValidateCoupon")

	// CR3 落库字段。
	require.NotNil(t, inserted)
	assert.Equal(t, model.StatusPending, inserted.Status)
	assert.Equal(t, "客户甲", inserted.CustomerName)
	assert.Equal(t, "销售乙", inserted.SalesName)
	assert.Equal(t, 2, inserted.RegionID)
	assert.Equal(t, "100.00", inserted.TotalAmount)
	assert.Equal(t, "0.00", inserted.CouponAmount)
	require.NotNil(t, inserted.SalesID)
	assert.Equal(t, "s1", *inserted.SalesID)
	assert.Nil(t, inserted.PreparedAt)
	_, err = uuid.Parse(inserted.ID)
	require.NoError(t, err, "订单 ID 应用层 UUID（GC27）")

	// CT2 合同渲染逐字段。
	cr := fct.renderReq
	require.NotNil(t, cr)
	assert.Equal(t, inserted.ID, cr.OrderId)
	assert.Equal(t, "u1", cr.CustomerId)
	assert.Equal(t, "客户甲", cr.Buyer.GetName())
	assert.Equal(t, "收货地址", cr.Buyer.GetAddress())
	assert.Equal(t, "销售乙", cr.SalesName)
	require.Len(t, cr.Items, 1)
	assert.Equal(t, "产品", cr.Items[0].ProductName)
	assert.Equal(t, "规格", cr.Items[0].Specification)
	assert.Equal(t, int32(10), cr.Items[0].Quantity)
	assert.Equal(t, "10.00", cr.Items[0].UnitPrice.Amount)
	assert.Equal(t, "100.00", cr.Items[0].Subtotal.Amount)
	assert.Equal(t, "100.00", cr.TotalAmount.Amount)
	assert.Equal(t, uint32(1), cr.QualityStandard)
	// created_at 08:00 UTC → Shanghai 16:00 同日 → 该日 UTC 零点。
	assert.True(t, cr.ContractDate.AsTime().Equal(time.Date(2026, 11, 21, 0, 0, 0, 0, time.UTC)))

	// 台账预插 + CreatePayment 入参（PAY18 定金 30% / PAY4 ALIPAY / 30min / seq 独立）。
	require.Len(t, ledger, 1)
	assert.Equal(t, model.PaymentDeposit, ledger[0].PaymentType)
	assert.Equal(t, 1, ledger[0].Seq)
	assert.Equal(t, inserted.ID+"-DEPOSIT-1", ledger[0].BizNo)
	assert.Equal(t, model.PaymentInit, ledger[0].Status)
	cp := fp.createReq
	require.NotNil(t, cp)
	assert.Equal(t, "30.00", cp.Amount.Amount)
	assert.Equal(t, "USD", cp.Amount.CurrencyCode)
	assert.Equal(t, paymentv1.PaymentMethod_PAYMENT_METHOD_ALIPAY, cp.PaymentMethod)
	assert.Equal(t, paymentv1.PaymentType_PAYMENT_TYPE_DEPOSIT, cp.PaymentType)
	assert.Equal(t, uint32(30), cp.TimeoutMinutes)
	assert.Equal(t, uint32(1), cp.Seq)
	assert.Equal(t, inserted.ID+"-DEPOSIT-1", cp.BizNo)
}

// TestCreateOrder_ContractDateShanghai — CT2 / GC28 ④：created_at 17:00 UTC →
// Shanghai 次日 01:00 → contract_date 取次日 UTC 零点（不得直接传原始 created_at）。
func TestCreateOrder_ContractDateShanghai(t *testing.T) {
	d, fs, _, _, _, fct, _, _, _ := testDeps(t)
	o := pendingOrder()
	o.CreatedAt = time.Date(2026, 11, 21, 17, 0, 0, 0, time.UTC)
	fs.getOrder = func(_ context.Context, _ string) (*model.Order, error) { return o, nil }
	fs.getDetail = func(_ context.Context, _ string) (*model.OrderDetail, error) { return detailOf(o), nil }
	_, err := NewOrderService(d).CreateOrder(context.Background(), validInput())
	require.NoError(t, err)
	assert.True(t, fct.renderReq.ContractDate.AsTime().Equal(time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)))
}

// TestCreateOrder_Idempotency — OR16：同键同体就绪命中经 QueryPayment 重取凭据
// （不回显台账、不取号、不落库）；同键异体 400；跨客户 404；非 PENDING / 取消声明 409；
// prepared_at NULL 续跑④⑤⑥（不重复 CR2）；UNIQUE 冲突转读。
func TestCreateOrder_Idempotency(t *testing.T) {
	t.Run("就绪命中 → QueryPayment 重取凭据", func(t *testing.T) {
		d, fs, _, fc, _, _, fp, fseq, log := testDeps(t)
		o := pendingOrder()
		prep := o.CreatedAt.Add(time.Minute)
		o.PreparedAt = &prep
		fs.getByKey = func(_ context.Context, _ string) (*model.Order, error) { return o, nil }
		fs.getDetail = func(_ context.Context, _ string) (*model.OrderDetail, error) { return detailOf(o), nil }
		no := "PAY-OLD"
		fs.listPayments = func(_ context.Context, _ string, _ model.PaymentType) ([]model.PaymentRef, error) {
			return []model.PaymentRef{{OrderID: "o1", PaymentType: model.PaymentDeposit, Seq: 1, BizNo: "o1-DEPOSIT-1", PaymentNo: &no, Status: model.PaymentInit}}, nil
		}
		fp.query = &paymentv1.QueryPaymentResponse{
			PaymentNo: "PAY-OLD", PayToken: "tok-fresh", ExpireAt: timestamppb.New(prep.Add(30 * time.Minute)),
			Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_INIT,
		}
		res, err := NewOrderService(d).CreateOrder(context.Background(), validInput())
		require.NoError(t, err)
		assert.Equal(t, "tok-fresh", res.PayToken, "凭据必须经 QueryPayment 重取")
		assert.Equal(t, 1, fp.queryCalls)
		assert.Zero(t, fseq.redisCnt, "幂等命中不得取号")
		assert.Empty(t, fc.priceReq, "命中不重复 CR2")
		assert.NotContains(t, log.names(), "InsertOrderWithItemsTx")
		assert.NotContains(t, log.names(), "CreatePayment")
	})
	t.Run("GR101 幂等命中遇权威 IN_PROGRESS → 200 不回写台账", func(t *testing.T) {
		d, fs, _, _, _, _, fp, _, log := testDeps(t)
		o := pendingOrder()
		prep := o.CreatedAt.Add(time.Minute)
		o.PreparedAt = &prep
		fs.getByKey = func(_ context.Context, _ string) (*model.Order, error) { return o, nil }
		fs.getDetail = func(_ context.Context, _ string) (*model.OrderDetail, error) { return detailOf(o), nil }
		no := "PAY-OLD"
		fs.listPayments = func(_ context.Context, _ string, _ model.PaymentType) ([]model.PaymentRef, error) {
			return []model.PaymentRef{{OrderID: "o1", PaymentType: model.PaymentDeposit, Seq: 1, BizNo: "o1-DEPOSIT-1", PaymentNo: &no, Status: model.PaymentInit}}, nil
		}
		fp.query = &paymentv1.QueryPaymentResponse{PaymentNo: "PAY-OLD", PayToken: "tok", Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_IN_PROGRESS}
		res, err := NewOrderService(d).CreateOrder(context.Background(), validInput())
		require.NoError(t, err, "IN_PROGRESS 不得把幂等重试变成 500")
		assert.Equal(t, "IN_PROGRESS", res.PaymentStatus)
		assert.NotContains(t, log.names(), "UpdatePaymentByBizNoTx", "IN_PROGRESS 不得回写台账")
	})
	t.Run("同键异体 → 400", func(t *testing.T) {
		d, fs, _, _, _, _, _, _, _ := testDeps(t)
		o := pendingOrder()
		fs.getByKey = func(_ context.Context, _ string) (*model.Order, error) { return o, nil }
		fs.getDetail = func(_ context.Context, _ string) (*model.OrderDetail, error) { return detailOf(o), nil }
		in := validInput()
		in.Items[0].Qty = 99
		_, err := NewOrderService(d).CreateOrder(context.Background(), in)
		require.ErrorIs(t, err, apperr.ErrInvalidParam)
		require.Contains(t, err.Error(), "submission differs from the previous one, please resubmit")
	})
	t.Run("snapshot_price 不参与指纹", func(t *testing.T) {
		d, fs, _, _, _, _, fp, _, _ := testDeps(t)
		o := pendingOrder()
		prep := o.CreatedAt.Add(time.Minute)
		o.PreparedAt = &prep
		fs.getByKey = func(_ context.Context, _ string) (*model.Order, error) { return o, nil }
		fs.getDetail = func(_ context.Context, _ string) (*model.OrderDetail, error) { return detailOf(o), nil }
		no := "PAY-OLD"
		fs.listPayments = func(_ context.Context, _ string, _ model.PaymentType) ([]model.PaymentRef, error) {
			return []model.PaymentRef{{OrderID: "o1", PaymentType: model.PaymentDeposit, Seq: 1, BizNo: "o1-DEPOSIT-1", PaymentNo: &no, Status: model.PaymentInit}}, nil
		}
		fp.query = &paymentv1.QueryPaymentResponse{PaymentNo: "PAY-OLD", PayToken: "tok", Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_INIT}
		in := validInput()
		in.Items[0].SnapshotPrice = "99.00"
		_, err := NewOrderService(d).CreateOrder(context.Background(), in)
		require.NoError(t, err, "指纹不含 snapshot_price")
	})
	t.Run("跨客户命中 → 404", func(t *testing.T) {
		d, fs, _, _, _, _, _, _, _ := testDeps(t)
		o := pendingOrder()
		o.CustomerID = "other"
		fs.getByKey = func(_ context.Context, _ string) (*model.Order, error) { return o, nil }
		_, err := NewOrderService(d).CreateOrder(context.Background(), validInput())
		require.ErrorIs(t, err, apperr.ErrNotFound)
	})
	t.Run("非 PENDING → 409", func(t *testing.T) {
		d, fs, _, _, _, _, _, _, _ := testDeps(t)
		o := pendingOrder()
		o.Status = model.StatusConfirmed
		fs.getByKey = func(_ context.Context, _ string) (*model.Order, error) { return o, nil }
		_, err := NewOrderService(d).CreateOrder(context.Background(), validInput())
		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	})
	t.Run("取消声明存在 → 409", func(t *testing.T) {
		d, fs, _, _, _, _, _, _, _ := testDeps(t)
		o := pendingOrder()
		cr := o.CreatedAt.Add(time.Minute)
		o.CancelRequestedAt = &cr
		fs.getByKey = func(_ context.Context, _ string) (*model.Order, error) { return o, nil }
		_, err := NewOrderService(d).CreateOrder(context.Background(), validInput())
		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	})
	t.Run("prepared_at NULL → 续跑④⑤⑥不重复 CR2", func(t *testing.T) {
		d, fs, _, fc, _, _, _, fseq, log := testDeps(t)
		o := pendingOrder()
		fs.getByKey = func(_ context.Context, _ string) (*model.Order, error) { return o, nil }
		fs.getOrder = func(_ context.Context, _ string) (*model.Order, error) { return o, nil }
		fs.getDetail = func(_ context.Context, _ string) (*model.OrderDetail, error) { return detailOf(o), nil }
		_, err := NewOrderService(d).CreateOrder(context.Background(), validInput())
		require.NoError(t, err)
		assert.Empty(t, fc.priceReq, "续跑不重复只读校验")
		assert.Zero(t, fseq.redisCnt, "续跑不取号")
		assert.Contains(t, log.names(), "ContractRender")
		assert.Contains(t, log.names(), "CreatePayment")
		assert.Contains(t, log.names(), "MarkPreparedTx")
		assert.NotContains(t, log.names(), "InsertOrderWithItemsTx")
	})
	t.Run("UNIQUE 冲突转读（并发双写先提交者为准）", func(t *testing.T) {
		d, fs, _, _, _, _, fp, _, _ := testDeps(t)
		o := pendingOrder()
		prep := o.CreatedAt.Add(time.Minute)
		o.PreparedAt = &prep
		call := 0
		fs.getByKey = func(_ context.Context, _ string) (*model.Order, error) {
			call++
			if call == 1 {
				return nil, nil
			}
			return o, nil
		}
		fs.insertOrder = func(_ context.Context, _ *sql.Tx, _ *model.Order, _ []model.OrderItem) error {
			return store.ErrDuplicateIdempotencyKey
		}
		fs.getDetail = func(_ context.Context, _ string) (*model.OrderDetail, error) { return detailOf(o), nil }
		no := "PAY-OLD"
		fs.listPayments = func(_ context.Context, _ string, _ model.PaymentType) ([]model.PaymentRef, error) {
			return []model.PaymentRef{{OrderID: "o1", PaymentType: model.PaymentDeposit, Seq: 1, BizNo: "o1-DEPOSIT-1", PaymentNo: &no, Status: model.PaymentInit}}, nil
		}
		fp.query = &paymentv1.QueryPaymentResponse{PaymentNo: "PAY-OLD", PayToken: "tok", Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_INIT}
		res, err := NewOrderService(d).CreateOrder(context.Background(), validInput())
		require.NoError(t, err)
		assert.Equal(t, "PAY-OLD", res.PaymentNo)
	})
}

// TestCreateOrder_Sequence — OR18：Redis 取号在事务外只一次；Redis 故障 →
// NextDBOrderNo 在 CR3 事务内（tx 非 nil）；撞 order_no UNIQUE → 同 tx 续取重插。
func TestCreateOrder_Sequence(t *testing.T) {
	t.Run("Redis 故障 → DB 降级在事务内", func(t *testing.T) {
		d, fs, _, _, _, _, _, fseq, _ := testDeps(t)
		setupHappy(fs)
		fseq.redisErr = errors.New("redis connection refused")
		_, err := NewOrderService(d).CreateOrder(context.Background(), validInput())
		require.NoError(t, err)
		assert.Equal(t, 1, fseq.redisCnt)
		require.Equal(t, 1, fseq.dbCalls)
		assert.False(t, fseq.dbTxNil[0], "NextDBOrderNo 必须复用调用方 tx")
	})
	t.Run("撞 order_no UNIQUE → 同 tx 续取重插", func(t *testing.T) {
		d, fs, _, _, _, _, _, fseq, _ := testDeps(t)
		setupHappy(fs)
		calls := 0
		fs.insertOrder = func(_ context.Context, tx *sql.Tx, o *model.Order, _ []model.OrderItem) error {
			calls++
			if calls == 1 {
				return store.ErrDuplicateOrderNo
			}
			return nil
		}
		_, err := NewOrderService(d).CreateOrder(context.Background(), validInput())
		require.NoError(t, err)
		assert.Equal(t, 2, calls)
		require.Equal(t, 1, fseq.dbCalls, "撞号后同连接续取一次")
		assert.False(t, fseq.dbTxNil[0])
	})
}

// TestCreateOrder_OrchestrationFailures — CR4：④⑤⑥ 任一失败非 200、不返回部分
// 订单或空凭据；ContractRender 返回后订单已取消 → Void 新合同且不建支付单；
// CreatePayment 确定性拒绝删预插行、结果未知保留空号行；⑥ CAS 落败 → 调和 + 409。
func TestCreateOrder_OrchestrationFailures(t *testing.T) {
	t.Run("ContractRender 失败 → 非 200 无凭据", func(t *testing.T) {
		d, fs, _, _, _, fct, fp, _, _ := testDeps(t)
		setupHappy(fs)
		fct.renderErr = status.Error(codes.Unavailable, "ca down")
		res, err := NewOrderService(d).CreateOrder(context.Background(), validInput())
		require.Error(t, err)
		assert.Nil(t, res)
		assert.Zero(t, fp.queryCalls)
	})
	t.Run("ContractRender 返回后已取消 → Void 新合同不建支付单", func(t *testing.T) {
		d, fs, _, _, _, fct, fp, _, _ := testDeps(t)
		o := pendingOrder()
		call := 0
		fs.getOrder = func(_ context.Context, _ string) (*model.Order, error) {
			call++
			if call >= 2 {
				cr := o.CreatedAt.Add(time.Minute)
				o.CancelRequestedAt = &cr
			}
			return o, nil
		}
		fs.getDetail = func(_ context.Context, _ string) (*model.OrderDetail, error) { return detailOf(o), nil }
		_, err := NewOrderService(d).CreateOrder(context.Background(), validInput())
		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		assert.Equal(t, 1, fct.voidCalls, "新合同必须幂等作废")
		assert.Nil(t, fp.createReq, "不得创建支付单")
	})
	t.Run("CreatePayment 确定性拒绝 → 删预插行", func(t *testing.T) {
		d, fs, _, _, _, _, fp, _, log := testDeps(t)
		setupHappy(fs)
		fp.createErr = status.Error(codes.FailedPrecondition, "payment reopen exhausted")
		_, err := NewOrderService(d).CreateOrder(context.Background(), validInput())
		require.Error(t, err)
		assert.Contains(t, log.names(), "DeletePendingPaymentTx")
	})
	t.Run("CreatePayment 结果未知 → 保留空号行供续跑", func(t *testing.T) {
		d, fs, _, _, _, _, fp, _, log := testDeps(t)
		setupHappy(fs)
		fp.createErr = status.Error(codes.Unavailable, "timeout")
		_, err := NewOrderService(d).CreateOrder(context.Background(), validInput())
		require.Error(t, err)
		assert.NotContains(t, log.names(), "DeletePendingPaymentTx")
	})
	t.Run("reopen_rejected → 删预插回写原单", func(t *testing.T) {
		d, fs, _, _, _, _, fp, _, log := testDeps(t)
		setupHappy(fs)
		fp.create = &paymentv1.CreatePaymentResponse{
			PaymentNo: "PAY-ORIG", PayToken: "tok", Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_INIT,
			ReopenRejected: true, BizNo: "o1-DEPOSIT-1", Seq: 1,
		}
		_, err := NewOrderService(d).CreateOrder(context.Background(), validInput())
		require.NoError(t, err)
		assert.Contains(t, log.names(), "UpdatePaymentByBizNoTx")
	})
	t.Run("⑥ CAS 落败（取消获胜）→ 调和 + 409 无凭据", func(t *testing.T) {
		d, fs, _, _, _, _, fp, _, _ := testDeps(t)
		o := pendingOrder()
		fs.getOrder = func(_ context.Context, _ string) (*model.Order, error) { return o, nil }
		fs.getDetail = func(_ context.Context, _ string) (*model.OrderDetail, error) { return detailOf(o), nil }
		fs.markPrepared = func(_ context.Context, _ *sql.Tx, _ string, _ int) (bool, error) {
			o.Status = model.StatusCancelled
			return false, nil
		}
		fp.query = &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_INIT}
		res, err := NewOrderService(d).CreateOrder(context.Background(), validInput())
		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		assert.Nil(t, res, "不得下发凭据")
		assert.Contains(t, logNames(fp), "ClosePayment", "INIT 迟受理单须关单调和")
	})
	t.Run("SC117 台账回写失败上抛不返凭据", func(t *testing.T) {
		d, fs, _, _, _, _, _, _, _ := testDeps(t)
		setupHappy(fs)
		fs.updatePayment = func(_ context.Context, _ *sql.Tx, _ model.PaymentRef) error { return errors.New("ledger write failed") }
		res, err := NewOrderService(d).CreateOrder(context.Background(), validInput())
		require.Error(t, err)
		assert.Nil(t, res)
	})

	t.Run("SC107 并发 prepared 胜者返回权威状态", func(t *testing.T) {
		d, fs, _, _, _, _, fp, _, _ := testDeps(t)
		o := pendingOrder()
		fs.getOrder = func(_ context.Context, _ string) (*model.Order, error) { return o, nil }
		fs.getDetail = func(_ context.Context, _ string) (*model.OrderDetail, error) { return detailOf(o), nil }
		fs.markPrepared = func(_ context.Context, _ *sql.Tx, _ string, _ int) (bool, error) {
			prep := o.CreatedAt.Add(time.Minute)
			o.PreparedAt = &prep
			return false, nil
		}
		fp.create = &paymentv1.CreatePaymentResponse{PaymentNo: "PAY-WIN", PayToken: "tok", BizNo: "o1-DEPOSIT-1", Seq: 1, Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS}
		res, err := NewOrderService(d).CreateOrder(context.Background(), validInput())
		require.NoError(t, err)
		assert.Equal(t, "SUCCESS", res.PaymentStatus)
		assert.Equal(t, "PAY-WIN", res.PaymentNo)
		assert.Zero(t, fp.queryCalls)
	})

	t.Run("SC118 迟受理退款失败写 refund_after_cancel", func(t *testing.T) {
		d, fs, _, _, _, _, fp, _, _ := testDeps(t)
		fp.query = &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS, PaymentNo: "PAY-LATE"}
		fp.refundErr = status.Error(codes.Unavailable, "refund unavailable")
		var saga model.SagaCompensation
		fs.upsertSaga = func(_ context.Context, _ *sql.Tx, row model.SagaCompensation) error { saga = row; return nil }
		NewOrderService(d).reconcileLatePayment(context.Background(), "o1", "o1-DEPOSIT-1", "ORD-20261121-1")
		assert.Equal(t, model.SagaRefundAfterCancel, saga.Action)
		assert.Equal(t, "o1-DEPOSIT-1", saga.PaymentBizNo)
	})
	t.Run("迟受理退款回写失败 → 写 Saga 且不计指标审计", func(t *testing.T) {
		d, fs, _, _, _, _, fp, _, _, obs := testDepsWithObs(t)
		fp.query = &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS, PaymentNo: "PAY-LATE"}
		fs.updatePayment = func(_ context.Context, _ *sql.Tx, row model.PaymentRef) error {
			if row.Status == model.PaymentRefunded {
				return errors.New("ledger write failed")
			}
			return nil
		}
		var saga model.SagaCompensation
		fs.upsertSaga = func(_ context.Context, _ *sql.Tx, row model.SagaCompensation) error { saga = row; return nil }
		NewOrderService(d).reconcileLatePayment(context.Background(), "o1", "o1-DEPOSIT-1", "ORD-20261121-1")
		assert.Equal(t, model.SagaRefundAfterCancel, saga.Action)
		assert.Zero(t, d.Metrics.(*fakeMetrics).get("after_cancel"))
		assert.Empty(t, auditsOf(obs, "auto_refund_after_cancel"))
	})
	t.Run("SC105 迟受理退款成功 → 回写 + 指标 + 审计（OR13③）", func(t *testing.T) {
		d, fs, _, _, _, _, fp, _, _, obs := testDepsWithObs(t)
		fp.query = &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS, PaymentNo: "PAY-LATE"}
		var updated model.PaymentRef
		fs.updatePayment = func(_ context.Context, _ *sql.Tx, row model.PaymentRef) error { updated = row; return nil }
		NewOrderService(d).reconcileLatePayment(context.Background(), "o1", "o1-DEPOSIT-1", "ORD-20261121-1")
		assert.Equal(t, model.PaymentRefunded, updated.Status, "退款成功回写 REFUNDED")
		assert.Equal(t, 1, d.Metrics.(*fakeMetrics).get("after_cancel"))
		require.Len(t, auditsOf(obs, "auto_refund_after_cancel"), 1)
	})
}

func TestParseAmountRejectsLeadingZeros(t *testing.T) {
	for _, value := range []string{"00", "01.00", "00.10", "00000000001"} {
		if _, err := parseAmount(value); err == nil {
			t.Errorf("parseAmount(%q) 应拒绝多余前导零", value)
		}
	}
	for _, value := range []string{"0", "0.00", "0.10", "10", "9999999999.99"} {
		if _, err := parseAmount(value); err != nil {
			t.Errorf("parseAmount(%q) 不应拒绝合法金额: %v", value, err)
		}
	}
}

func logNames(fp *fakePayments) []string { return fp.log.names() }

// TestExpireAtOrZero — GR102：可选时间戳缺省时不得伪装成 Unix epoch。
func TestExpireAtOrZero(t *testing.T) {
	assert.True(t, expireAtOrZero(nil).IsZero(), "nil 时间戳不得伪装成 1970-01-01")
	ts := timestamppb.New(time.Date(2026, 11, 21, 8, 0, 0, 0, time.UTC))
	assert.Equal(t, ts.AsTime(), expireAtOrZero(ts))
}

// TestBuildContractRenderRequest_BadAmount — GR105：行小计错误不得吞掉后把空串金额发给 ca-svc。
func TestBuildContractRenderRequest_BadAmount(t *testing.T) {
	_, err := buildContractRenderRequest(pendingOrder(), []model.OrderItem{
		{OrderID: "o1", OriginalPrice: "not-a-number", Qty: 1},
	})
	require.Error(t, err)
}
