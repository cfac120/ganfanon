package order

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"time"
	"unicode/utf8"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/logger"
	cav1 "github.com/cfac120/ganfanon/proto/gen/go/ca/v1"
	commonv1 "github.com/cfac120/ganfanon/proto/gen/go/common/v1"
	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	productv1 "github.com/cfac120/ganfanon/proto/gen/go/product/v1"
	userv1 "github.com/cfac120/ganfanon/proto/gen/go/user/v1"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/cfac120/ganfanon/services/order-svc/internal/store"
	"github.com/google/uuid"
	"go.uber.org/zap"
	"golang.org/x/sync/errgroup"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// CreateOrderItem 询价车条目（CR2：SKU 粒度，snapshot_price 仅用于比对、不落库）。
type CreateOrderItem struct {
	SkuID         string
	Qty           int
	SnapshotPrice string
}

// CreateOrderInput POST /api/v1/orders 入参（CR2；quality 指针保留显式 0，缺省 1）。
type CreateOrderInput struct {
	Actor           model.Actor
	IdempotencyKey  string
	Items           []CreateOrderItem
	CouponID        *string
	QualityStandard *int
	DeliveryAddress string
}

// CreateOrderResult 就绪成功响应（OR16：仅④⑤⑥全部完成才 200，两分支同构）。
type CreateOrderResult struct {
	Order         model.OrderDetail
	PaymentNo     string
	PayToken      string
	ExpireAt      time.Time
	PaymentStatus string
}

// PriceDiffRow 只读校验差异行（CR2 / E5：仅价格与 MOQ 差异回带，sku_id/server_price/moq）。
type PriceDiffRow struct {
	SkuID       string `json:"sku_id"`
	ServerPrice string `json:"server_price"`
	MOQ         int64  `json:"moq"`
}

// ReadonlyRejectError 携带逐行差异明细的只读校验拒绝（handler 经 errors.As 提取后
// 以 apperr.NewErrorResponseWithDetails 构造响应——E5 唯一出口；其余错误不带明细）。
// AppErr 为值字段（E1：不持哨兵指针，随错误链传递的均为副本）。
type ReadonlyRejectError struct {
	AppErr  apperr.AppError
	Details []PriceDiffRow
}

func (e *ReadonlyRejectError) Error() string { return e.AppErr.Error() }
func (e *ReadonlyRejectError) Unwrap() error { return e.AppErr }

const (
	maxOrderItems   = 100
	maxQty          = 2147483647
	maxAddressRunes = 255
	// readonlyDeadline CR2 ② 并行取价整体 deadline（方案 §12.2 / 计划第一章）。
	readonlyDeadline = 10 * time.Second
	// readonlyConcurrency 两个 errgroup 各自在飞上限（SetLimit(16)）。
	readonlyConcurrency = 16
	depositSeq          = 1
	paymentTimeoutMin   = 30
)

// shanghai CT2 / GC28 ④ 合同日期与 order_no 日界时区（加载失败回退固定 +8 偏移，
// 不阻断启动——Asia/Shanghai 无 DST，固定偏移等价）。
var shanghai = func() *time.Location {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		return time.FixedZone("CST", 8*3600)
	}
	return loc
}()

// CreateOrder 确认订单唯一入口（CR1：单请求一次性创建 PENDING，无草稿态）。
// 顺序不可颠倒：幂等查 → CR2 只读校验（全部前置于落库）→ 取号（事务外）→
// CR3 落库（事务内零网络调用）→ ④合同 ⑤定金 ⑥就绪 CAS。
func (s *OrderService) CreateOrder(ctx context.Context, in CreateOrderInput) (*CreateOrderResult, error) {
	if err := validateCreateInput(in); err != nil {
		return nil, err
	}
	existing, err := s.deps.Store.GetOrderByIdempotencyKey(ctx, in.IdempotencyKey)
	if err != nil {
		return nil, fmt.Errorf("order: idempotency lookup: %w", err)
	}
	if existing != nil {
		return s.handleIdempotentHit(ctx, in, existing)
	}

	order, items, err := s.readonlyChecksAndBuild(ctx, in)
	if err != nil {
		return nil, err
	}

	// 取号只调一次 NextRedisOrderNo（事务外）；Redis 命令错误标记走 DB 降级（OR18）。
	candidate, seqErr := s.deps.Seq.NextRedisOrderNo(ctx)
	mustDB := seqErr != nil
	if seqErr != nil {
		logger.LFromContext(ctx).Warn("order: redis sequence unavailable, fallback to DB", zap.Error(seqErr))
	} else {
		order.OrderNo = candidate
	}

	err = s.deps.Tx(ctx, func(tx *sql.Tx) error {
		if mustDB {
			no, err := s.deps.Seq.NextDBOrderNo(ctx, tx)
			if err != nil {
				return err
			}
			order.OrderNo = no
		}
		for {
			err := s.deps.Store.InsertOrderWithItemsTx(ctx, tx, order, items)
			if errors.Is(err, store.ErrDuplicateOrderNo) {
				// 撞号（如此前 Redis 已取过号）：同一连接继续递增重取直至未占用（OR18）。
				no, err2 := s.deps.Seq.NextDBOrderNo(ctx, tx)
				if err2 != nil {
					return err2
				}
				order.OrderNo = no
				continue
			}
			return err
		}
	})
	if errors.Is(err, store.ErrDuplicateIdempotencyKey) {
		// 并发双写以先提交者为准，后者转读（OR16）。
		reread, rerr := s.deps.Store.GetOrderByIdempotencyKey(ctx, in.IdempotencyKey)
		if rerr != nil {
			return nil, fmt.Errorf("order: idempotency reread: %w", rerr)
		}
		if reread == nil {
			return nil, apperr.ErrInternal
		}
		return s.handleIdempotentHit(ctx, in, reread)
	}
	if err != nil {
		return nil, err
	}
	logger.Audit(logger.LFromContext(ctx), in.Actor.UserID, ActionCreateOrder, orderResource(order.OrderNo), ResultSuccess)
	return s.runPrepareOrchestration(ctx, order.ID, in.Actor.UserID)
}

// validateCreateInput CR2 入参边界（调用任何下游前拦截，不落库不消耗键）。
func validateCreateInput(in CreateOrderInput) error {
	if _, err := uuid.Parse(in.IdempotencyKey); err != nil {
		return apperr.ErrInvalidParam
	}
	if len(in.Items) == 0 {
		return apperr.ErrInvalidParam
	}
	if len(in.Items) > maxOrderItems {
		return apperr.ErrInvalidParam.WithMessage("order items cannot exceed 100")
	}
	for _, it := range in.Items {
		if _, err := uuid.Parse(it.SkuID); err != nil {
			return apperr.ErrInvalidParam
		}
		if it.Qty < 1 || it.Qty > maxQty {
			return apperr.ErrInvalidParam
		}
		if _, err := parseAmount(it.SnapshotPrice); err != nil {
			return apperr.ErrInvalidParam
		}
	}
	if in.QualityStandard != nil && !model.ValidQualityStandard(*in.QualityStandard) {
		return apperr.ErrInvalidParam
	}
	if in.CouponID != nil {
		if _, err := uuid.Parse(*in.CouponID); err != nil {
			return apperr.ErrInvalidParam
		}
	}
	n := utf8.RuneCountInString(in.DeliveryAddress)
	if n < 1 || n > maxAddressRunes {
		return apperr.ErrInvalidParam
	}
	return nil
}

// handleIdempotentHit OR16 命中分支：先校归属（跨租户按未命中 → 404，防泄露
// pay_token）→ 复核 PENDING 且无取消声明 → 指纹比对 → prepared_at 分支。
func (s *OrderService) handleIdempotentHit(ctx context.Context, in CreateOrderInput, o *model.Order) (*CreateOrderResult, error) {
	if o.CustomerID != in.Actor.UserID {
		return nil, apperr.ErrNotFound
	}
	if o.Status != model.StatusPending || o.CancelRequestedAt != nil {
		return nil, apperr.ErrFailedPrecondition
	}
	detail, err := s.deps.Store.GetOrderDetail(ctx, o.ID)
	if err != nil {
		return nil, err
	}
	if detail == nil {
		return nil, apperr.ErrNotFound
	}
	if !fingerprintEqual(in, detail) {
		return nil, apperr.ErrInvalidParam.WithMessage("submission differs from the previous one, please resubmit")
	}
	if o.PreparedAt == nil {
		// 续跑④⑤⑥（CR4）：不重复 CR2、不取号、不重复落库。
		return s.resumeWithAudit(ctx, o.ID, in.Actor.UserID, o.OrderNo)
	}
	// 就绪命中：经 QueryPayment 重取权威凭据（台账无 pay_token/expire_at，
	// payment_no 仅最近已知值不得直接回显，OR16 / PAY11）。
	refs, err := s.deps.Store.ListPayments(ctx, o.ID, model.PaymentDeposit)
	if err != nil {
		return nil, err
	}
	cur := currentPayment(refs)
	if cur == nil || cur.PaymentNo == nil {
		// 台账行无 payment_no（受理前中断）→ 按 IS NULL 分支续跑。
		return s.resumeWithAudit(ctx, o.ID, in.Actor.UserID, o.OrderNo)
	}
	resp, err := s.deps.Payments.QueryPayment(ctx, &paymentv1.QueryPaymentRequest{PaymentNo: cur.PaymentNo})
	if err != nil {
		return nil, err
	}
	if err := s.writeBackPayment(ctx, o.ID, cur.BizNo, resp); err != nil {
		return nil, err
	}
	logger.Audit(logger.LFromContext(ctx), in.Actor.UserID, ActionCreateOrder, orderResource(o.OrderNo), ResultSuccess)
	return &CreateOrderResult{
		Order: *detail, PaymentNo: resp.GetPaymentNo(), PayToken: resp.GetPayToken(),
		ExpireAt: expireAtOrZero(resp.GetExpireAt()), PaymentStatus: string(protoPaymentStatus(resp.GetStatus())),
	}, nil
}

// resumeWithAudit CR8：幂等续跑④⑤⑥成单同样落 create_order 审计（重放与续跑均覆盖）。
func (s *OrderService) resumeWithAudit(ctx context.Context, orderID, userID, orderNo string) (*CreateOrderResult, error) {
	res, err := s.runPrepareOrchestration(ctx, orderID, userID)
	if err == nil {
		logger.Audit(logger.LFromContext(ctx), userID, ActionCreateOrder, orderResource(orderNo), ResultSuccess)
	}
	return res, err
}

// fingerprintEqual OR16 请求指纹：排序后 sku_id+qty / quality_standard / coupon_id /
// delivery_address 的稳定比较——不含 snapshot_price（改价重试同键合法）。
func fingerprintEqual(in CreateOrderInput, detail *model.OrderDetail) bool {
	if (in.CouponID == nil) != (detail.Order.CouponID == nil) {
		return false
	}
	if in.CouponID != nil && *in.CouponID != *detail.Order.CouponID {
		return false
	}
	q := 1
	if in.QualityStandard != nil {
		q = *in.QualityStandard
	}
	if q != detail.Order.QualityStandard || in.DeliveryAddress != detail.Order.DeliveryAddress {
		return false
	}
	if len(in.Items) != len(detail.Items) {
		return false
	}
	reqPairs := make([]string, 0, len(in.Items))
	for _, it := range in.Items {
		reqPairs = append(reqPairs, fmt.Sprintf("%s:%d", it.SkuID, it.Qty))
	}
	dbPairs := make([]string, 0, len(detail.Items))
	for _, it := range detail.Items {
		dbPairs = append(dbPairs, fmt.Sprintf("%s:%d", it.SkuID, it.Qty))
	}
	sort.Strings(reqPairs)
	sort.Strings(dbPairs)
	for i := range reqPairs {
		if reqPairs[i] != dbPairs[i] {
			return false
		}
	}
	return true
}

// currentPayment 当前有效支付单（OR11 详情口径：存在 SUCCESS 台账行时取该行，
// 否则最大 seq 行）。
func currentPayment(refs []model.PaymentRef) *model.PaymentRef {
	if len(refs) == 0 {
		return nil
	}
	var best *model.PaymentRef
	for i := range refs {
		r := &refs[i]
		if r.Status == model.PaymentSuccess {
			return r
		}
		if best == nil || r.Seq > best.Seq {
			best = r
		}
	}
	return best
}

// readonlyChecksAndBuild CR2 只读校验（全部前置于落库）+ 构建订单与明细快照。
func (s *OrderService) readonlyChecksAndBuild(ctx context.Context, in CreateOrderInput) (*model.Order, []model.OrderItem, error) {
	l := logger.LFromContext(ctx)
	// ① 客户快照（name / 绑定 sales_id / region_id）；无绑定销售阻断。
	custResp, err := s.deps.Users.GetUser(ctx, &userv1.GetUserRequest{UserId: in.Actor.UserID})
	if err != nil {
		return nil, nil, err
	}
	cust := custResp.GetUser()
	if cust.GetSalesId() == "" {
		logger.AuditFailure(l, in.Actor.UserID, ActionReadonlyReject, noResource, ResultSalesUnbound)
		return nil, nil, apperr.ErrFailedPrecondition
	}
	salesResp, err := s.deps.Users.GetUser(ctx, &userv1.GetUserRequest{UserId: cust.GetSalesId()})
	if err != nil {
		return nil, nil, err
	}
	quality := 1
	if in.QualityStandard != nil {
		quality = *in.QualityStandard
	}

	// ② 并行取 SKU 与实时价（两个 errgroup 各 SetLimit(16)、共享 10s 整体 deadline）。
	skus, prices, err := s.fetchSkusAndPrices(ctx, in, cust, quality)
	if err != nil {
		return nil, nil, err
	}

	// 价格复核与 MOQ 逐行校验（差异行只含 sku_id/server_price/moq，E5）。
	var priceDiff, moqDiff []PriceDiffRow
	gross := new(big.Rat)
	for i, it := range in.Items {
		serverPrice := prices[i].GetAmount()
		row := PriceDiffRow{SkuID: it.SkuID, ServerPrice: serverPrice, MOQ: skus[i].GetMoq()}
		if !amountEqual(it.SnapshotPrice, serverPrice) {
			priceDiff = append(priceDiff, row)
		}
		if int64(it.Qty) < skus[i].GetMoq() {
			moqDiff = append(moqDiff, row)
		}
		sub, err := lineSubtotal(serverPrice, it.Qty)
		if err != nil {
			return nil, nil, apperr.ErrInvalidParam
		}
		if err := checkAmountRange(sub); err != nil {
			return nil, nil, apperr.ErrInvalidParam
		}
		gross.Add(gross, sub)
	}
	if len(priceDiff) > 0 {
		logger.AuditFailure(l, in.Actor.UserID, ActionReadonlyReject, noResource, ResultPriceMismatch)
		return nil, nil, &ReadonlyRejectError{AppErr: apperr.ErrPriceMismatch, Details: priceDiff}
	}
	if len(moqDiff) > 0 {
		logger.AuditFailure(l, in.Actor.UserID, ActionReadonlyReject, noResource, ResultMoqNotMet)
		return nil, nil, &ReadonlyRejectError{AppErr: apperr.ErrMoqNotMet, Details: moqDiff}
	}
	if err := checkAmountRange(gross); err != nil {
		return nil, nil, apperr.ErrInvalidParam
	}

	// ③ 有券才独立 ValidateCoupon（无券跳过、不得以空 coupon_id 调上游）。
	couponAmount, err := s.couponAmountOf(ctx, in, cust, prices)
	if err != nil {
		return nil, nil, err
	}
	net, err := netAmountOf(ctx, in.Actor.UserID, couponAmount, gross)
	if err != nil {
		return nil, nil, err
	}

	// 构建订单与明细（UUID 应用层预生成 GC27；快照一次写入 EV3 不回写）。
	order, items := s.buildOrderSnapshot(orderSnapshotInput{
		in: in, cust: cust, salesName: salesResp.GetUser().GetName(), quality: quality,
		skus: skus, prices: prices, couponAmount: couponAmount, net: net,
	})
	return order, items, nil
}

// fetchSkusAndPrices ② 两个 errgroup 各 SetLimit(16)、共享 10s 整体 deadline 并行取 SKU 与实时价。
func (s *OrderService) fetchSkusAndPrices(ctx context.Context, in CreateOrderInput, cust *userv1.User, quality int) ([]*productv1.GetSkuResponse, []*commonv1.Money, error) {
	rctx, cancel := context.WithTimeout(ctx, readonlyDeadline)
	defer cancel()
	skus := make([]*productv1.GetSkuResponse, len(in.Items))
	prices := make([]*commonv1.Money, len(in.Items))
	g1, ctx1 := errgroup.WithContext(rctx)
	g1.SetLimit(readonlyConcurrency)
	g2, ctx2 := errgroup.WithContext(rctx)
	g2.SetLimit(readonlyConcurrency)
	for i, it := range in.Items {
		i, it := i, it
		g1.Go(func() error {
			resp, err := s.deps.Catalog.GetSku(ctx1, &productv1.GetSkuRequest{SkuId: it.SkuID})
			if err != nil {
				return err
			}
			skus[i] = resp
			return nil
		})
		g2.Go(func() error {
			q := uint32(quality)
			resp, err := s.deps.Catalog.GetProductPrice(ctx2, &productv1.GetProductPriceRequest{
				SkuId: it.SkuID, RegionId: cust.GetRegionId(), QualityStandard: &q,
			})
			if err != nil {
				return err
			}
			prices[i] = resp.GetPrice()
			return nil
		})
	}
	if err := g1.Wait(); err != nil {
		return nil, nil, err
	}
	if err := g2.Wait(); err != nil {
		return nil, nil, err
	}
	return skus, prices, nil
}

// couponAmountOf ③ 有券才独立 ValidateCoupon（无券跳过、不得以空 coupon_id 调上游）；
// 券不可用落 readonly_reject 审计并返回 ErrCouponInvalid。无券返回 "0.00"。
func (s *OrderService) couponAmountOf(ctx context.Context, in CreateOrderInput, cust *userv1.User, prices []*commonv1.Money) (string, error) {
	if in.CouponID == nil {
		return "0.00", nil
	}
	vitems := make([]*productv1.CouponValidateItem, 0, len(in.Items))
	for i, it := range in.Items {
		vitems = append(vitems, &productv1.CouponValidateItem{
			SkuId: it.SkuID, Qty: uint32(it.Qty), OriginalPrice: prices[i],
		})
	}
	vresp, err := s.deps.Coupons.ValidateCoupon(ctx, &productv1.ValidateCouponRequest{
		CouponId: *in.CouponID, CustomerId: in.Actor.UserID, RegionId: cust.GetRegionId(), Items: vitems,
	})
	if err != nil {
		return "", err
	}
	if !vresp.GetValid() {
		logger.AuditFailure(logger.LFromContext(ctx), in.Actor.UserID, ActionReadonlyReject, noResource, ResultCouponInvalid)
		return "", apperr.ErrCouponInvalid
	}
	return vresp.GetCouponAmount().GetAmount(), nil
}

// netAmountOf 券额 / 净额位宽校验（CR2：行小计 / Σ原价 / 券额 / 净额四项均须校验）并
// 计算净额 = Σ原价 − 券额；券额不低于 Σ原价按券不可用拒绝（落 readonly_reject 审计）。
func netAmountOf(ctx context.Context, userID, couponAmount string, gross *big.Rat) (string, error) {
	couponRat, err := parseAmount(couponAmount)
	if err != nil {
		return "", apperr.ErrInvalidParam
	}
	if err := checkAmountRange(couponRat); err != nil {
		return "", apperr.ErrInvalidParam
	}
	if couponRat.Cmp(gross) >= 0 {
		logger.AuditFailure(logger.LFromContext(ctx), userID, ActionReadonlyReject, noResource, ResultCouponInvalid)
		return "", apperr.ErrCouponInvalid
	}
	net, err := formatAmount2(new(big.Rat).Sub(gross, couponRat))
	if err != nil {
		return "", apperr.ErrInvalidParam
	}
	netRat, _ := parseAmount(net)
	if err := checkAmountRange(netRat); err != nil {
		return "", apperr.ErrInvalidParam
	}
	return net, nil
}

// orderSnapshotInput 构建订单与明细快照所需的只读校验产物。
type orderSnapshotInput struct {
	in           CreateOrderInput
	cust         *userv1.User
	salesName    string
	quality      int
	skus         []*productv1.GetSkuResponse
	prices       []*commonv1.Money
	couponAmount string
	net          string
}

// buildOrderSnapshot 构建订单与明细（UUID 应用层预生成 GC27；快照一次写入 EV3 不回写）。
func (s *OrderService) buildOrderSnapshot(v orderSnapshotInput) (*model.Order, []model.OrderItem) {
	now := s.deps.Clock.Now()
	salesID := v.cust.GetSalesId()
	order := &model.Order{
		ID: uuid.NewString(), Status: model.StatusPending, QualityStandard: v.quality, Version: 0,
		CustomerName: v.cust.GetName(), SalesName: v.salesName, DeliveryAddress: v.in.DeliveryAddress,
		IdempotencyKey: v.in.IdempotencyKey, CustomerID: v.in.Actor.UserID, RegionID: int(v.cust.GetRegionId()),
		CurrencyCode: "USD", TotalAmount: v.net, CouponID: v.in.CouponID, CouponAmount: v.couponAmount,
		SalesID: &salesID, CreatedAt: now,
	}
	items := make([]model.OrderItem, 0, len(v.in.Items))
	for i, it := range v.in.Items {
		items = append(items, model.OrderItem{
			ID: uuid.NewString(), OrderID: order.ID, SkuID: it.SkuID, ProductID: v.skus[i].GetProductId(),
			ProductName: v.skus[i].GetProductName(), Spec: v.skus[i].GetSpec(), Category: v.skus[i].GetCategory(),
			Pattern: v.skus[i].GetPattern(), Qty: it.Qty, OriginalPrice: v.prices[i].GetAmount(), CreatedAt: now,
		})
	}
	return order, items
}

// renderContractStep ④ 合同渲染（CT2 逐字段；contract_date 先转 Asia/Shanghai 自然日再构造
// UTC 零点）。ContractRender 返回后必须复读订单：已取消或已有声明 → 幂等 Void 新合同并停止；
// 返回复读后的订单与详情供后续步骤使用。
func (s *OrderService) renderContractStep(ctx context.Context, orderID string) (*model.Order, *model.OrderDetail, error) {
	o, err := s.deps.Store.GetOrder(ctx, orderID)
	if err != nil {
		return nil, nil, err
	}
	if o == nil {
		return nil, nil, apperr.ErrNotFound
	}
	if err := s.checkStillPreparable(o); err != nil {
		return nil, nil, err
	}
	detail, err := s.deps.Store.GetOrderDetail(ctx, orderID)
	if err != nil {
		return nil, nil, err
	}
	renderReq, err := buildContractRenderRequest(o, detail.Items)
	if err != nil {
		return nil, nil, err
	}
	if _, err := s.deps.Contracts.ContractRender(ctx, renderReq); err != nil {
		return nil, nil, err
	}
	// ContractRender 返回后必须复读订单：已取消或已有声明 → 幂等 Void 新合同并停止。
	o, err = s.deps.Store.GetOrder(ctx, orderID)
	if err != nil {
		return nil, nil, err
	}
	if o.Status == model.StatusCancelled || o.CancelRequestedAt != nil {
		s.voidContractQuiet(ctx, orderID)
		return nil, nil, apperr.ErrFailedPrecondition
	}
	if err := s.checkStillPreparable(o); err != nil {
		s.voidContractQuiet(ctx, orderID)
		return nil, nil, err
	}
	return o, detail, nil
}

// createDepositPaymentStep ⑤ 先插 DEPOSIT seq=1 台账再 CreatePayment（写台账失败即不调上游）；
// 按响应调和台账并落 create_payment 审计，返回响应与 biz_no 供 ⑥ 调和迟受理使用。
func (s *OrderService) createDepositPaymentStep(ctx context.Context, orderID, actorID, totalAmount string) (*paymentv1.CreatePaymentResponse, string, error) {
	l := logger.LFromContext(ctx)
	bizNo := fmt.Sprintf("%s-DEPOSIT-%d", orderID, depositSeq)
	deposit, err := depositAmount(totalAmount)
	if err != nil {
		return nil, "", apperr.ErrInvalidParam
	}
	err = s.deps.Tx(ctx, func(tx *sql.Tx) error {
		return s.deps.Store.InsertPaymentTx(ctx, tx, model.PaymentRef{
			OrderID: orderID, PaymentType: model.PaymentDeposit, Seq: depositSeq,
			BizNo: bizNo, Status: model.PaymentInit, CreatedAt: s.deps.Clock.Now(),
		})
	})
	if err != nil && !errors.Is(err, store.ErrDuplicatePaymentPK) {
		// PK 冲突 = 已写（续跑复用行）；其余错误即不调 CreatePayment。
		return nil, "", err
	}
	resp, err := s.deps.Payments.CreatePayment(ctx, &paymentv1.CreatePaymentRequest{
		BizNo: bizNo, OrderId: orderID,
		Amount:         &commonv1.Money{Amount: deposit, CurrencyCode: "USD"},
		PaymentType:    paymentv1.PaymentType_PAYMENT_TYPE_DEPOSIT,
		PaymentMethod:  paymentv1.PaymentMethod_PAYMENT_METHOD_ALIPAY,
		TimeoutMinutes: paymentTimeoutMin,
		Seq:            depositSeq,
	})
	if err != nil {
		if isDeterministicReject(err) {
			// 可确认上游未建单：删除预插且未受理的台账行后再返回（O1）。
			if delErr := s.deps.Tx(ctx, func(tx *sql.Tx) error {
				return s.deps.Store.DeletePendingPaymentTx(ctx, tx, orderID, model.PaymentDeposit, depositSeq)
			}); delErr != nil {
				l.Warn("order: delete pending payment failed", zap.Error(delErr))
			}
		}
		// 结果未知 / 在飞路径保留空号行供同一 biz_no 续跑。
		return nil, "", err
	}
	insertedOriginal := false
	if resp.GetReopenRejected() && int(resp.GetSeq()) != depositSeq {
		// 防御分支（创建路径不可达）：原单 seq 更小时删本次预插行、按响应真实
		// biz_no/seq 回写原单（O1；不得 UPDATE 预插行的 seq 撞原行 PK）。
		if delErr := s.deps.Tx(ctx, func(tx *sql.Tx) error {
			return s.deps.Store.DeletePendingPaymentTx(ctx, tx, orderID, model.PaymentDeposit, depositSeq)
		}); delErr != nil {
			l.Warn("order: delete rejected preinsert failed", zap.Error(delErr))
		}
		insertedOriginal, err = NewPaymentCoordinator(s.deps).insertResponseLedger(ctx, orderID, model.PaymentDeposit, resp)
		if err != nil {
			return nil, "", err
		}
	}
	if !insertedOriginal {
		if err := s.writeBackCreateResponse(ctx, orderID, resp); err != nil {
			return nil, "", err
		}
	}
	logger.Audit(l, actorID, ActionCreatePayment, paymentResource(resp.GetPaymentNo()), ResultSuccess)
	return resp, bizNo, nil
}

// runPrepareOrchestration CR4 落库后编排④⑤⑥（各步前复核 PENDING 且无取消声明；
// 任一失败非 200、不返回部分订单或空凭据，同键续跑）。
func (s *OrderService) runPrepareOrchestration(ctx context.Context, orderID, actorID string) (*CreateOrderResult, error) {
	// ④ 合同渲染；已取消或已有声明即幂等 Void 新合同并停止。
	// detail 在此刻意丢弃：⑥ 的 CAS 之后必须重取权威快照（见下方两处 GetOrderDetail），
	// 渲染时的快照可能已过期，绑定它只会形成死赋值。
	o, _, err := s.renderContractStep(ctx, orderID)
	if err != nil {
		return nil, err
	}

	// ⑤ 预插 DEPOSIT 台账并建单；响应与 biz_no 供 ⑥ 调和迟受理使用。
	resp, bizNo, err := s.createDepositPaymentStep(ctx, orderID, actorID, o.TotalAmount)
	if err != nil {
		return nil, err
	}

	// ⑥ CAS 写 prepared_at（PENDING + version + 无取消声明）。
	o, err = s.deps.Store.GetOrder(ctx, orderID)
	if err != nil {
		return nil, err
	}
	var ok bool
	err = s.deps.Tx(ctx, func(tx *sql.Tx) error {
		var casErr error
		ok, casErr = s.deps.Store.MarkPreparedTx(ctx, tx, orderID, o.Version)
		return casErr
	})
	if err != nil {
		return nil, err
	}
	if !ok {
		cur, rerr := s.deps.Store.GetOrder(ctx, orderID)
		if rerr != nil {
			return nil, rerr
		}
		if cur == nil {
			return nil, apperr.ErrNotFound
		}
		if cur.Status == model.StatusCancelled || cur.CancelRequestedAt != nil {
			s.reconcileLatePayment(ctx, orderID, bizNo, cur.OrderNo)
			return nil, apperr.ErrFailedPrecondition
		}
		if cur.Status == model.StatusPending && cur.PreparedAt != nil {
			// 并发编排已提交 prepared_at：本次是幂等续跑胜者之一，返回同一权威凭据。
			detail, err := s.deps.Store.GetOrderDetail(ctx, orderID)
			if err != nil {
				return nil, err
			}
			return &CreateOrderResult{
				Order: *detail, PaymentNo: resp.GetPaymentNo(), PayToken: resp.GetPayToken(),
				ExpireAt: expireAtOrZero(resp.GetExpireAt()), PaymentStatus: string(protoPaymentStatus(resp.GetStatus())),
			}, nil
		}
		return nil, apperr.ErrFailedPrecondition
	}
	detail, err := s.deps.Store.GetOrderDetail(ctx, orderID)
	if err != nil {
		return nil, err
	}
	return &CreateOrderResult{
		Order: *detail, PaymentNo: resp.GetPaymentNo(), PayToken: resp.GetPayToken(),
		ExpireAt: expireAtOrZero(resp.GetExpireAt()), PaymentStatus: string(protoPaymentStatus(resp.GetStatus())),
	}, nil
}

// checkStillPreparable 编排各步前置复核（PENDING 且无取消声明，OR14）。
func (s *OrderService) checkStillPreparable(o *model.Order) error {
	if o.Status != model.StatusPending || o.CancelRequestedAt != nil {
		return apperr.ErrFailedPrecondition
	}
	return nil
}

// expireAtOrZero 把可选 protobuf 时间戳转为响应字段；nil 返回 Go 零值，
// 不得经 AsTime() 伪装成 1970-01-01 这个看似有效的时间。
func expireAtOrZero(ts *timestamppb.Timestamp) time.Time {
	if ts == nil {
		return time.Time{}
	}
	return ts.AsTime()
}

// buildContractRenderRequest CT2 逐字段组装（不传 payment_terms/delivery_terms/
// coupon_amount——7/8 号位已退役；减免由 ca-svc 自行派生）。
func buildContractRenderRequest(o *model.Order, items []model.OrderItem) (*cav1.ContractRenderRequest, error) {
	lines := make([]*cav1.ContractProductLine, 0, len(items))
	for _, it := range items {
		sub, err := lineSubtotal(it.OriginalPrice, it.Qty)
		if err != nil {
			return nil, fmt.Errorf("order: contract line subtotal: %w", err)
		}
		subStr, err := formatAmount2(sub)
		if err != nil {
			return nil, fmt.Errorf("order: contract line amount: %w", err)
		}
		lines = append(lines, &cav1.ContractProductLine{
			ProductName:   it.ProductName,
			Specification: it.Spec,
			Quantity:      int32(it.Qty),
			UnitPrice:     &commonv1.Money{Amount: it.OriginalPrice, CurrencyCode: "USD"},
			Subtotal:      &commonv1.Money{Amount: subStr, CurrencyCode: "USD"},
		})
	}
	// contract_date：created_at → Asia/Shanghai 自然日 → 该日 UTC 零点（GC28 ④）。
	local := o.CreatedAt.In(shanghai)
	contractDate := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC)
	return &cav1.ContractRenderRequest{
		OrderId:         o.ID,
		CustomerId:      o.CustomerID,
		Buyer:           &cav1.ContractParty{Name: o.CustomerName, Address: o.DeliveryAddress},
		SalesName:       o.SalesName,
		Items:           lines,
		TotalAmount:     &commonv1.Money{Amount: o.TotalAmount, CurrencyCode: "USD"},
		ContractDate:    timestamppb.New(contractDate),
		QualityStandard: uint32(o.QualityStandard),
	}, nil
}

// voidContractQuiet 幂等作废（NotFound = 无合同空操作；失败只 WARN——取消编排
// 会经 Saga 重试补齐，不阻断当前错误返回）。
func (s *OrderService) voidContractQuiet(ctx context.Context, orderID string) {
	if _, err := s.deps.Contracts.VoidContract(ctx, &cav1.VoidContractRequest{OrderId: orderID}); err != nil {
		if !errors.Is(err, apperr.ErrNotFound) {
			logger.LFromContext(ctx).Warn("order: void contract failed", zap.String("order_id", orderID), zap.Error(err))
		}
	}
}

// isDeterministicReject 可确认上游未建单的确定性拒绝（O1：FailedPrecondition 含
// 累计上限 5 张 / InvalidArgument）；其余（Unavailable/DeadlineExceeded/Aborted）
// 结果未知或在飞，保留空号行。
func isDeterministicReject(err error) bool {
	code := grpcCodeOf(err)
	return code == codes.FailedPrecondition || code == codes.InvalidArgument
}

// grpcCodeOf 从适配器错误链提取真实 gRPC code（errors.As 遍历双 Unwrap；
// 非 gRPC 错误返回 Unknown）。Aborted 与 FailedPrecondition 的 apperr 哨兵同值，
// 台账清理 / 瞬态裁决必须按真实 code 区分（O1 / OR4）。
func grpcCodeOf(err error) codes.Code {
	var ge interface{ GRPCStatus() *status.Status }
	if errors.As(err, &ge) {
		return ge.GRPCStatus().Code()
	}
	return codes.Unknown
}

// writeBackCreateResponse CreatePayment 受理后回写台账（O1 更新点①：按响应真实
// status 回写，同 biz_no 重放可能返回 SUCCESS/CLOSED/REFUNDED，不得固定覆盖 INIT）。
func (s *OrderService) writeBackCreateResponse(ctx context.Context, orderID string, resp *paymentv1.CreatePaymentResponse) error {
	no := resp.GetPaymentNo()
	row := model.PaymentRef{
		OrderID: orderID, PaymentType: model.PaymentDeposit, Seq: int(resp.GetSeq()),
		BizNo: resp.GetBizNo(), PaymentNo: &no, Status: protoPaymentStatus(resp.GetStatus()),
	}
	return s.deps.Tx(ctx, func(tx *sql.Tx) error {
		return s.deps.Store.UpdatePaymentByBizNoTx(ctx, tx, row)
	})
}

// writeBackPayment QueryPayment 回读终态同步回写台账（O1 更新点③）。
// IN_PROGRESS 永不落台账（与 writeBackQueryResult 同口径，GR101）。
func (s *OrderService) writeBackPayment(ctx context.Context, orderID, bizNo string, resp *paymentv1.QueryPaymentResponse) error {
	status := protoPaymentStatus(resp.GetStatus())
	if status == model.PaymentInProgress {
		return nil
	}
	no := resp.GetPaymentNo()
	row := model.PaymentRef{
		OrderID: orderID, BizNo: bizNo, PaymentNo: &no, Status: status,
	}
	return s.deps.Tx(ctx, func(tx *sql.Tx) error {
		return s.deps.Store.UpdatePaymentByBizNoTx(ctx, tx, row)
	})
}

// reconcileLatePayment ⑥ CAS 落败后的迟受理调和（CR4：INIT/FAILED 关单、
// SUCCESS 按 OR13③ 同款确定性退款 + 台账回写 + 指标 + 审计、IN_PROGRESS 保持无凭据由事件/查单兜底）。
func (s *OrderService) reconcileLatePayment(ctx context.Context, orderID, bizNo, orderNo string) {
	resp, err := s.deps.Payments.QueryPayment(ctx, &paymentv1.QueryPaymentRequest{BizNo: &bizNo})
	if err != nil {
		logger.LFromContext(ctx).Warn("order: reconcile late payment query failed", zap.Error(err))
		return
	}
	switch protoPaymentStatus(resp.GetStatus()) {
	case model.PaymentInit, model.PaymentFailed:
		if _, err := s.deps.Payments.ClosePayment(ctx, &paymentv1.ClosePaymentRequest{PaymentNo: resp.GetPaymentNo()}); err != nil {
			logger.LFromContext(ctx).Warn("order: reconcile late payment close failed", zap.Error(err))
		}
	case model.PaymentSuccess:
		refundNo := bizNo + "-REFUND-CANCEL"
		if _, err := s.deps.Payments.Refund(ctx, &paymentv1.RefundRequest{
			RefundNo: refundNo, BizNo: bizNo,
		}); err != nil {
			logger.LFromContext(ctx).Warn("order: reconcile late payment refund failed", zap.Error(err))
			if sagaErr := upsertRefundSaga(ctx, s.deps, orderID, model.SagaRefundAfterCancel, bizNo, err.Error()); sagaErr != nil {
				logger.LFromContext(ctx).Warn("order: reconcile late payment saga failed", zap.Error(sagaErr))
			}
			return
		}
		var reported bool
		if err := s.deps.Tx(ctx, func(tx *sql.Tx) error {
			var err error
			reported, err = s.deps.Store.MarkPaymentRefundedReportedTx(ctx, tx, orderID, bizNo)
			return err
		}); err != nil {
			logger.LFromContext(ctx).Warn("order: reconcile late payment write back refunded failed", zap.Error(err))
			if sagaErr := upsertRefundSaga(ctx, s.deps, orderID, model.SagaRefundAfterCancel, bizNo, err.Error()); sagaErr != nil {
				logger.LFromContext(ctx).Warn("order: reconcile late payment saga failed", zap.Error(sagaErr))
			}
			return
		}
		if !reported {
			return
		}
		s.deps.Metrics.IncPaymentSucceededAfterCancel()
		logger.Audit(logger.LFromContext(ctx), systemUser, ActionAutoRefundAfterCancel, orderResource(orderNo), ResultSuccess)
	}
}

// protoPaymentStatus payment-svc 枚举 → 台账状态域（PAY16 五态）。
func protoPaymentStatus(s paymentv1.TransactionStatus) model.PaymentStatus {
	switch s {
	case paymentv1.TransactionStatus_TRANSACTION_STATUS_INIT:
		return model.PaymentInit
	case paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS:
		return model.PaymentSuccess
	case paymentv1.TransactionStatus_TRANSACTION_STATUS_FAILED:
		return model.PaymentFailed
	case paymentv1.TransactionStatus_TRANSACTION_STATUS_CLOSED:
		return model.PaymentClosed
	case paymentv1.TransactionStatus_TRANSACTION_STATUS_REFUNDED:
		return model.PaymentRefunded
	case paymentv1.TransactionStatus_TRANSACTION_STATUS_IN_PROGRESS:
		return model.PaymentInProgress
	default:
		return model.PaymentInit
	}
}
