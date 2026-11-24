// Package handler 是 order-svc 的 REST 入站薄壳（GC25：binding / actor 构造 /
// DTO 映射 / 视图装配，业务判定一律在 service）。§9.3 恰 27 端点，逐路由
// RequireRole（GC54 admin 自动含 senior_admin；SA-only 只传 senior_admin）。
package handler

import (
	"context"

	"github.com/cfac120/ganfanon/services/order-svc/internal/fulfillment"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/cfac120/ganfanon/services/order-svc/internal/order"
)

// OrderPort 订单端点窄接口（OrderService 满足）。
type OrderPort interface {
	CreateOrder(ctx context.Context, in order.CreateOrderInput) (*order.CreateOrderResult, error)
	GetContract(ctx context.Context, orderID, actorID string) (*order.ContractView, error)
	SubmitSignature(ctx context.Context, orderID, actorID string, in order.SignatureInput) (*order.SignatureResult, error)
	ListOrders(ctx context.Context, f model.OrderListFilter) ([]model.Order, int64, error)
	GetOrder(ctx context.Context, id string, actor model.Actor) (*order.OrderDetailView, error)
	CancelOrder(ctx context.Context, id string, actor model.Actor) (*model.OrderDetail, error)
	PaymentSnapshot(ctx context.Context, orderID string) (paymentNo *string, paymentStatus *string)
}

// PaymentPort 支付 / 收银台端点窄接口（PaymentCoordinator 满足）。
type PaymentPort interface {
	AcceptOrder(ctx context.Context, orderID string, actor model.Actor) (*order.PaymentCredentials, error)
	ReopenPayment(ctx context.Context, orderID string, kind model.PaymentType, actor model.Actor) (*order.PaymentCredentials, error)
	LatestPayment(ctx context.Context, orderID string, kind model.PaymentType, actor model.Actor) (*order.PaymentView, error)
	GetPaymentByNo(ctx context.Context, paymentNo string, actor model.Actor) (*order.CashierView, error)
	ConfirmPay(ctx context.Context, paymentNo, payToken string, actor model.Actor) (*order.PaymentView, error)
	ClosePay(ctx context.Context, paymentNo string, actor model.Actor) (*order.PaymentView, error)
	ManualFinish(ctx context.Context, orderID string, actor model.Actor) (*order.FinishResult, error)
}

// FulfillmentPort 履约端点窄接口（fulfillment.Service 满足）。
type FulfillmentPort interface {
	AssignInspector(ctx context.Context, orderID string, actor model.Actor, inspectorID string) (*model.OrderDetail, error)
	StartProduction(ctx context.Context, orderID string, actor model.Actor) (*model.OrderDetail, error)
	AddProgress(ctx context.Context, orderID string, actor model.Actor, in fulfillment.ProgressInput) (*model.OrderDetail, error)
	RecordQC(ctx context.Context, orderID string, actor model.Actor, in fulfillment.QCInput) (*model.OrderDetail, error)
	BookShipment(ctx context.Context, orderID string, actor model.Actor, in fulfillment.ShipmentInput) (*fulfillment.ShipmentView, error)
	SubmitBL(ctx context.Context, orderID string, actor model.Actor, objectKey string) (*fulfillment.BLView, error)
}

// MediaPort 媒体端点窄接口（MediaService 满足）。
type MediaPort interface {
	Presign(ctx context.Context, orderID string, actor model.Actor, purpose, contentType string) (*order.PresignResult, error)
	Download(ctx context.Context, orderID, objectKey string, actor model.Actor) (*order.DownloadResult, error)
}

// OpsPort 运维端点窄接口（OrderService + SagaService 组合满足）。
type OpsPort interface {
	ListSagaOps(ctx context.Context, page, pageSize int, status string) ([]model.SagaOpsItem, int64, error)
	ReplaySaga(ctx context.Context, sagaID, actorID string) error
	ListReopenExhausted(ctx context.Context, page, pageSize int) ([]model.ReopenExhaustedItem, int64, error)
	ListStuckOrders(ctx context.Context, page, pageSize int) ([]model.StuckOrder, int64, error)
	ListDeadLetters(ctx context.Context, page, pageSize int) ([]model.DeadLetterItem, int64, error)
	ReplayDeadLetter(ctx context.Context, service, id string, actor model.Actor) (*order.ReplayResult, error)
}
