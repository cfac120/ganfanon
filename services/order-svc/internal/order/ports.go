// Package order 是订单聚合根的业务编排层（GC25：业务逻辑与事务编排只在 service）。
// 下游依赖一律窄端口注入（组件③适配器结构化满足），不持有 *grpc.ClientConn；
// 不引入 DI 框架与全局业务状态（ST8 / DoD 15）。
package order

import (
	"context"
	"database/sql"
	"time"

	cav1 "github.com/cfac120/ganfanon/proto/gen/go/ca/v1"
	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	productv1 "github.com/cfac120/ganfanon/proto/gen/go/product/v1"
	userv1 "github.com/cfac120/ganfanon/proto/gen/go/user/v1"
)

// Clock 注入时钟（测试以假时钟驱动；生产 realClock 取 time.Now().UTC()，GC56 ④）。
type Clock interface {
	Now() time.Time
}

// RealClock 生产时钟（UTC，GC56 ④；组件⑨装配注入）。
type RealClock struct{}

// Now 返回当前 UTC 时刻。
func (RealClock) Now() time.Time { return time.Now().UTC() }

// UserPort user-svc 只读窄端口（CR2 ① / OR15 / OR11 参数级归属）。
type UserPort interface {
	GetUser(ctx context.Context, req *userv1.GetUserRequest) (*userv1.GetUserResponse, error)
}

// CatalogPort product-svc 价格路径窄端口（CR2 ②）。
type CatalogPort interface {
	GetSku(ctx context.Context, req *productv1.GetSkuRequest) (*productv1.GetSkuResponse, error)
	GetProductPrice(ctx context.Context, req *productv1.GetProductPriceRequest) (*productv1.GetProductPriceResponse, error)
}

// CouponPort product-svc 券路径窄端口（CR2 ③ / OR4 / OR7）。
type CouponPort interface {
	ValidateCoupon(ctx context.Context, req *productv1.ValidateCouponRequest) (*productv1.ValidateCouponResponse, error)
	RedeemCoupon(ctx context.Context, req *productv1.RedeemCouponRequest) (*productv1.RedeemCouponResponse, error)
	RollbackCoupon(ctx context.Context, req *productv1.RollbackCouponRequest) (*productv1.RollbackCouponResponse, error)
	QueryCouponOperation(ctx context.Context, req *productv1.QueryCouponOperationRequest) (*productv1.QueryCouponOperationResponse, error)
}

// ContractPort ca-svc 合同模块窄端口（CR4 ④ / CR5 / OR7）。
type ContractPort interface {
	ContractRender(ctx context.Context, req *cav1.ContractRenderRequest) (*cav1.ContractRenderResponse, error)
	SubmitSignature(ctx context.Context, req *cav1.SubmitSignatureRequest) (*cav1.SubmitSignatureResponse, error)
	VoidContract(ctx context.Context, req *cav1.VoidContractRequest) (*cav1.VoidContractResponse, error)
	GetContractStatus(ctx context.Context, req *cav1.GetContractStatusRequest) (*cav1.GetContractStatusResponse, error)
}

// PaymentPort payment-svc 窄端口（CR4 ⑤ / OR4 / OR7 / FF9 / 收银台）。
type PaymentPort interface {
	CreatePayment(ctx context.Context, req *paymentv1.CreatePaymentRequest) (*paymentv1.CreatePaymentResponse, error)
	ConfirmPay(ctx context.Context, req *paymentv1.ConfirmPayRequest) (*paymentv1.ConfirmPayResponse, error)
	Refund(ctx context.Context, req *paymentv1.RefundRequest) (*paymentv1.RefundResponse, error)
	ClosePayment(ctx context.Context, req *paymentv1.ClosePaymentRequest) (*paymentv1.ClosePaymentResponse, error)
	QueryPayment(ctx context.Context, req *paymentv1.QueryPaymentRequest) (*paymentv1.QueryPaymentResponse, error)
}

// MediaClient S3 媒体窄接口（组件③ S3MediaClient 为生产适配器，组件⑨构造注入；
// service 不直接持有 S3 SDK，计划组件④）。
type MediaClient interface {
	PresignPut(ctx context.Context, bucket, key, contentType string, ttl time.Duration) (url string, expiresAt time.Time, err error)
	PresignGet(ctx context.Context, bucket, key string, ttl time.Duration) (url string, expiresAt time.Time, err error)
	HeadObject(ctx context.Context, bucket, key string) (size int64, contentType string, err error)
	DeleteObject(ctx context.Context, bucket, key string) error
}

// SequenceAllocator 订单号取号器（本组件定义并消费、组件⑤产出实现）：
// NextRedisOrderNo 只在事务外调用（Redis 主路径）；NextDBOrderNo 只在 CR3 事务内
// 用于 Redis 故障降级或撞 orders.order_no UNIQUE 时同连接续取（OR18）。
// 幂等命中不得进入任一方法（OR16）。
type SequenceAllocator interface {
	NextRedisOrderNo(ctx context.Context) (string, error)
	NextDBOrderNo(ctx context.Context, tx *sql.Tx) (string, error)
}

// Claimer 消费幂等认领窄端口（*outbox.ProcessedEvents 满足；两 consumer 与
// service 共用同一实例，组件⑨装配单例）。
type Claimer interface {
	ClaimProcessed(ctx context.Context, tx *sql.Tx, eventID, eventType string) (bool, error)
}

// UploadCounter GC29a 首次判定后的在飞计数扣减窄端口（MediaService 实现；
// 键归属取登记行 uploaded_by。履约判定与媒体服务共用，nil = 不扣减）。
type UploadCounter interface {
	DecrPending(ctx context.Context, userID string)
}

// Metrics 服务自有指标窄端口（GC52 登记名；组件⑦以显式注入的 registerer 实现）。
// 公共 HTTP/gRPC/Outbox/consumer/JWT 指标复用 pkg，不在本接口复制。
type Metrics interface {
	IncSagaCompensationFailure(action string)
	IncPaymentSucceededAfterCancel()
	IncPaymentSucceededAfterCompleted()
	SetStuckCount(status string, count int)
	IncUploadRejected(reason string)
	IncUploadPresignRejected(reason string)
	IncRedisWriteFailed(op string)
}
