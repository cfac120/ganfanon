package order

import (
	"context"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/logger"
	userv1 "github.com/cfac120/ganfanon/proto/gen/go/user/v1"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"go.uber.org/zap"
)

// OrderDetailView OR11 详情 + 当前支付单字段（payment_no / payment_status 经
// 统一裁决取权威；供应商裁剪在 handler 视图层）。
type OrderDetailView struct {
	model.OrderDetail
	PaymentNo     *string `json:"payment_no"`
	PaymentStatus string  `json:"payment_status"`
}

// ListOrders OR11 列表（归属过滤恒在参数之上由 store 落实；sales 的 customer_id
// 参数先做参数级归属——GetUser 比对绑定销售，admin/SA 全量零目录调用）。
func (s *OrderService) ListOrders(ctx context.Context, f model.OrderListFilter) ([]model.Order, int64, error) {
	if f.CustomerID != "" && f.Actor.Role == jwtx.RoleSales {
		resp, err := s.deps.Users.GetUser(ctx, &userv1.GetUserRequest{UserId: f.CustomerID})
		if err != nil {
			return nil, 0, err // NotFound → 404（适配器已映射）
		}
		if resp.GetUser().GetSalesId() != f.Actor.UserID {
			return nil, 0, apperr.ErrForbidden
		}
	}
	return s.deps.Store.ListOrders(ctx, f)
}

// GetOrder OR11 详情（参与者归属 + 统一支付裁决副作用 + 当前支付单字段）。
func (s *OrderService) GetOrder(ctx context.Context, id string, actor model.Actor) (*OrderDetailView, error) {
	detail, err := s.deps.Store.GetOrderDetail(ctx, id)
	if err != nil {
		return nil, err
	}
	if detail == nil {
		return nil, apperr.ErrNotFound
	}
	if !orderParticipant(&detail.Order, actor) {
		return nil, apperr.ErrForbidden
	}
	refs, err := NewPaymentCoordinator(s.deps).QueryAndReconcile(ctx, id, model.PaymentDeposit)
	if err != nil {
		return nil, err
	}
	detail, err = s.deps.Store.GetOrderDetail(ctx, id)
	if err != nil {
		return nil, err
	}
	if detail == nil {
		return nil, apperr.ErrNotFound
	}
	view := &OrderDetailView{OrderDetail: *detail}
	if cur := currentPayment(refs); cur != nil {
		view.PaymentNo = cur.PaymentNo
		view.PaymentStatus = authoritativePaymentStatus(ctx, s.deps, cur)
	}
	return view, nil
}

// authoritativePaymentStatus OR11 / §九 ⑦：经 QueryPayment 取权威支付状态
// （台账不落 IN_PROGRESS）；重查失败回退台账最近已知值，不触发裁决副作用。
func authoritativePaymentStatus(ctx context.Context, d Deps, cur *model.PaymentRef) string {
	if resp, err := queryPaymentByRef(ctx, d, *cur); err == nil {
		return string(protoPaymentStatus(resp.GetStatus()))
	}
	return string(cur.Status)
}

// PaymentSnapshot 五个写端点快照的当前支付单字段（OR11 字段集；payment_status
// 取 QueryPayment 权威值，不触发裁决副作用——裁决义务在 GET 详情 / latest /
// 收银台三个已登记例外端点）。status 为 nil 表示台账读取失败：响应中 payment_status
// 渲染 null，不得把读失败折叠成空串（非登记枚举值，且与「尚无支付单」无法区分）。
func (s *OrderService) PaymentSnapshot(ctx context.Context, orderID string) (*string, *string) {
	refs, err := s.deps.Store.ListPayments(ctx, orderID, model.PaymentDeposit)
	if err != nil {
		logger.LFromContext(ctx).Warn("order: payment snapshot ledger read failed", zap.Error(err))
		return nil, nil
	}
	cur := currentPayment(refs)
	if cur == nil {
		empty := ""
		return nil, &empty // 尚无支付单：沿用既有响应（payment_status 为空串）。
	}
	status := authoritativePaymentStatus(ctx, s.deps, cur)
	return cur.PaymentNo, &status
}
