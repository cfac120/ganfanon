//go:build integration

package integration

import (
	"context"
	"database/sql"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/config"
	"github.com/cfac120/ganfanon/pkg/outbox"
	"github.com/cfac120/ganfanon/pkg/testutil"
	cav1 "github.com/cfac120/ganfanon/proto/gen/go/ca/v1"
	commonv1 "github.com/cfac120/ganfanon/proto/gen/go/common/v1"
	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	productv1 "github.com/cfac120/ganfanon/proto/gen/go/product/v1"
	userv1 "github.com/cfac120/ganfanon/proto/gen/go/user/v1"
	"github.com/cfac120/ganfanon/services/order-svc/internal/client"
	"github.com/cfac120/ganfanon/services/order-svc/internal/fulfillment"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/cfac120/ganfanon/services/order-svc/internal/order"
	"github.com/cfac120/ganfanon/services/order-svc/internal/store"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// —— 四下游可控合约替身（bufconn 进程内；完整 bufconn 集成，组件⑧）——

type fakePaymentServer struct {
	paymentv1.UnimplementedPaymentServiceServer
	createFn func(context.Context, *paymentv1.CreatePaymentRequest) (*paymentv1.CreatePaymentResponse, error)
	queryFn  func(context.Context, *paymentv1.QueryPaymentRequest) (*paymentv1.QueryPaymentResponse, error)
	closeFn  func(context.Context, *paymentv1.ClosePaymentRequest) (*paymentv1.ClosePaymentResponse, error)
	refundFn func(context.Context, *paymentv1.RefundRequest) (*paymentv1.RefundResponse, error)
}

func (f *fakePaymentServer) CreatePayment(ctx context.Context, req *paymentv1.CreatePaymentRequest) (*paymentv1.CreatePaymentResponse, error) {
	if f.createFn != nil {
		return f.createFn(ctx, req)
	}
	return &paymentv1.CreatePaymentResponse{
		PaymentNo: shortPayNo(req.GetBizNo()), PayToken: "token-" + req.GetBizNo(),
		ExpireAt: timestamppb.New(time.Now().Add(30 * time.Minute)),
		Status:   paymentv1.TransactionStatus_TRANSACTION_STATUS_INIT,
		BizNo:    req.GetBizNo(), Seq: req.GetSeq(),
	}, nil
}
func (f *fakePaymentServer) QueryPayment(ctx context.Context, req *paymentv1.QueryPaymentRequest) (*paymentv1.QueryPaymentResponse, error) {
	if f.queryFn != nil {
		return f.queryFn(ctx, req)
	}
	no := req.GetPaymentNo()
	if no == "" {
		no = shortPayNo(req.GetBizNo())
	}
	return &paymentv1.QueryPaymentResponse{
		PaymentNo: no, Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_INIT,
		Amount:   &commonv1.Money{Amount: "30.00", CurrencyCode: "USD"},
		ExpireAt: timestamppb.New(time.Now().Add(30 * time.Minute)),
		OrderId:  "o1", PaymentType: paymentv1.PaymentType_PAYMENT_TYPE_DEPOSIT,
	}, nil
}
func (f *fakePaymentServer) ConfirmPay(_ context.Context, _ *paymentv1.ConfirmPayRequest) (*paymentv1.ConfirmPayResponse, error) {
	return &paymentv1.ConfirmPayResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS}, nil
}
func (f *fakePaymentServer) ClosePayment(ctx context.Context, req *paymentv1.ClosePaymentRequest) (*paymentv1.ClosePaymentResponse, error) {
	if f.closeFn != nil {
		return f.closeFn(ctx, req)
	}
	return &paymentv1.ClosePaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_CLOSED}, nil
}
func (f *fakePaymentServer) Refund(ctx context.Context, req *paymentv1.RefundRequest) (*paymentv1.RefundResponse, error) {
	if f.refundFn != nil {
		return f.refundFn(ctx, req)
	}
	return &paymentv1.RefundResponse{RefundNo: req.GetRefundNo(), Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_REFUNDED}, nil
}

type fakeProductServer struct {
	productv1.UnimplementedProductServiceServer
	priceFn func(context.Context, *productv1.GetProductPriceRequest) (*productv1.GetProductPriceResponse, error)
}

func (f *fakeProductServer) GetSku(_ context.Context, req *productv1.GetSkuRequest) (*productv1.GetSkuResponse, error) {
	return &productv1.GetSkuResponse{
		SkuId: req.GetSkuId(), ProductId: "p1", ProductName: "产品", Spec: "规格",
		Category: "porcelain", Pattern: "花色", Moq: 1,
	}, nil
}
func (f *fakeProductServer) GetProductPrice(ctx context.Context, req *productv1.GetProductPriceRequest) (*productv1.GetProductPriceResponse, error) {
	if f.priceFn != nil {
		return f.priceFn(ctx, req)
	}
	return &productv1.GetProductPriceResponse{Price: &commonv1.Money{Amount: "10.00", CurrencyCode: "USD"}}, nil
}

type fakeCouponServer struct {
	productv1.UnimplementedCouponServiceServer
	validateFn func(context.Context, *productv1.ValidateCouponRequest) (*productv1.ValidateCouponResponse, error)
	redeemFn   func(context.Context, *productv1.RedeemCouponRequest) (*productv1.RedeemCouponResponse, error)
	queryFn    func(context.Context, *productv1.QueryCouponOperationRequest) (*productv1.QueryCouponOperationResponse, error)
}

func (f *fakeCouponServer) ValidateCoupon(ctx context.Context, req *productv1.ValidateCouponRequest) (*productv1.ValidateCouponResponse, error) {
	if f.validateFn != nil {
		return f.validateFn(ctx, req)
	}
	return &productv1.ValidateCouponResponse{Valid: true, CouponAmount: &commonv1.Money{Amount: "0.00", CurrencyCode: "USD"}}, nil
}
func (f *fakeCouponServer) RedeemCoupon(ctx context.Context, req *productv1.RedeemCouponRequest) (*productv1.RedeemCouponResponse, error) {
	if f.redeemFn != nil {
		return f.redeemFn(ctx, req)
	}
	return &productv1.RedeemCouponResponse{Result: productv1.RedeemResult_REDEEM_RESULT_SUCCESS}, nil
}
func (f *fakeCouponServer) RollbackCoupon(_ context.Context, _ *productv1.RollbackCouponRequest) (*productv1.RollbackCouponResponse, error) {
	return &productv1.RollbackCouponResponse{Result: productv1.RollbackResult_ROLLBACK_RESULT_ROLLED_BACK}, nil
}
func (f *fakeCouponServer) QueryCouponOperation(ctx context.Context, req *productv1.QueryCouponOperationRequest) (*productv1.QueryCouponOperationResponse, error) {
	if f.queryFn != nil {
		return f.queryFn(ctx, req)
	}
	return &productv1.QueryCouponOperationResponse{Result: productv1.RedeemResult_REDEEM_RESULT_UNSPECIFIED}, nil
}

type fakeContractServer struct {
	cav1.UnimplementedContractServiceServer
	renderFn func(context.Context, *cav1.ContractRenderRequest) (*cav1.ContractRenderResponse, error)
	submitFn func(context.Context, *cav1.SubmitSignatureRequest) (*cav1.SubmitSignatureResponse, error)
	voidFn   func(context.Context, *cav1.VoidContractRequest) (*cav1.VoidContractResponse, error)
	statusFn func(context.Context, *cav1.GetContractStatusRequest) (*cav1.GetContractStatusResponse, error)
}

func (f *fakeContractServer) ContractRender(ctx context.Context, req *cav1.ContractRenderRequest) (*cav1.ContractRenderResponse, error) {
	if f.renderFn != nil {
		return f.renderFn(ctx, req)
	}
	return &cav1.ContractRenderResponse{ContractId: "ct-" + req.GetOrderId(), HtmlContent: "<html>contract</html>", DocumentHash: strings.Repeat("ab", 32)}, nil
}
func (f *fakeContractServer) SubmitSignature(ctx context.Context, req *cav1.SubmitSignatureRequest) (*cav1.SubmitSignatureResponse, error) {
	if f.submitFn != nil {
		return f.submitFn(ctx, req)
	}
	return &cav1.SubmitSignatureResponse{Verified: true, SignatureId: "sig-" + req.GetOrderId(), Timestamp: timestamppb.Now()}, nil
}
func (f *fakeContractServer) VoidContract(ctx context.Context, req *cav1.VoidContractRequest) (*cav1.VoidContractResponse, error) {
	if f.voidFn != nil {
		return f.voidFn(ctx, req)
	}
	return &cav1.VoidContractResponse{}, nil
}
func (f *fakeContractServer) GetContractStatus(ctx context.Context, req *cav1.GetContractStatusRequest) (*cav1.GetContractStatusResponse, error) {
	if f.statusFn != nil {
		return f.statusFn(ctx, req)
	}
	return &cav1.GetContractStatusResponse{Status: cav1.ContractStatus_CONTRACT_STATUS_GENERATED, DocumentHash: strings.Repeat("ab", 32)}, nil
}

type fakeUserServer struct {
	userv1.UnimplementedUserServiceServer
}

func (f *fakeUserServer) GetUser(_ context.Context, req *userv1.GetUserRequest) (*userv1.GetUserResponse, error) {
	switch req.GetUserId() {
	case "u1":
		return &userv1.GetUserResponse{User: &userv1.User{UserId: "u1", Name: "客户", Role: "customer", SalesId: "s1", RegionId: 1}}, nil
	case "s1":
		return &userv1.GetUserResponse{User: &userv1.User{UserId: "s1", Name: "销售", Role: "sales"}}, nil
	case "i1":
		return &userv1.GetUserResponse{User: &userv1.User{UserId: "i1", Name: "监造", Role: "inspector"}}, nil
	default:
		return &userv1.GetUserResponse{User: &userv1.User{UserId: req.GetUserId(), Name: "用户", Role: "customer", RegionId: 1}}, nil
	}
}

// shortPayNo 生成 ≤32 字符支付单号（payment_no VARCHAR(32)，PAY1）。
func shortPayNo(bizNo string) string {
	s := "PAY-" + bizNo
	if len(s) > 32 {
		s = s[:32]
	}
	return s
}

// bufconnDial 进程内 bufconn 连接（完整集成，非真实网络）。
func bufconnDial(t *testing.T, register func(*grpc.Server)) *grpc.ClientConn {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer()
	register(srv)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// testApp 完整应用面（store / 四服务 / PE / metrics / 四下游替身）。
type testApp struct {
	db      *sql.DB
	st      store.Store
	orders  *order.OrderService
	pay     *order.PaymentCoordinator
	saga    *order.SagaService
	media   *order.MediaService
	ful     *fulfillment.Service
	pe      *outbox.ProcessedEvents
	metrics *order.PromMetrics
	reg     *prometheus.Registry
	rdb     *redis.Client
	deps    order.Deps

	paymentF *fakePaymentServer
	productF *fakeProductServer
	couponF  *fakeCouponServer
	caF      *fakeContractServer
	userF    *fakeUserServer
}

func newTestApp(t *testing.T, database *sql.DB, rdb *redis.Client) *testApp {
	t.Helper()
	testutil.BubbleSafeLogger(t)
	app := &testApp{
		db: database, st: store.NewMySQLStore(database), rdb: rdb,
		paymentF: &fakePaymentServer{}, productF: &fakeProductServer{},
		couponF: &fakeCouponServer{}, caF: &fakeContractServer{}, userF: &fakeUserServer{},
	}
	payConn := bufconnDial(t, func(s *grpc.Server) { paymentv1.RegisterPaymentServiceServer(s, app.paymentF) })
	prodConn := bufconnDial(t, func(s *grpc.Server) {
		productv1.RegisterProductServiceServer(s, app.productF)
		productv1.RegisterCouponServiceServer(s, app.couponF)
	})
	caConn := bufconnDial(t, func(s *grpc.Server) { cav1.RegisterContractServiceServer(s, app.caF) })
	userConn := bufconnDial(t, func(s *grpc.Server) { userv1.RegisterUserServiceServer(s, app.userF) })

	retryCfg, err := outbox.NewConsumerRetryConfig(
		outbox.WithRetryMaxAttempts(5),
		outbox.WithBaseDelay(10*time.Millisecond),
		outbox.WithMaxDelay(30*time.Millisecond),
	)
	require.NoError(t, err)
	pe, err := outbox.NewProcessedEvents(database, outbox.WithConsumerRetryConfig(*retryCfg))
	require.NoError(t, err)
	app.pe = pe

	app.reg = prometheus.NewRegistry()
	app.metrics = order.NewPromMetrics(app.reg)

	mediaClient, err := client.NewS3MediaClient(context.Background(), config.S3Config{
		Endpoint: RustFS(t), PublicEndpoint: "http://" + RustFS(t),
		Region: "us-east-1", AccessKey: rustfsKey, SecretKey: rustfsSecret, BucketPrefix: "itest-",
	})
	require.NoError(t, err)

	app.deps = order.Deps{
		Store: app.st, Tx: store.NewTxFunc(database),
		Users: client.NewUserClient(userConn), Catalog: client.NewProductCatalogClient(prodConn),
		Coupons: client.NewCouponClient(prodConn), Contracts: client.NewContractClient(caConn),
		Payments: client.NewPaymentClient(payConn), Media: mediaClient,
		Seq:     order.NewRedisSequenceAllocator(rdb, app.st, order.RealClock{}),
		Claimer: pe, Clock: order.RealClock{}, Metrics: app.metrics,
		QuoteWindow: 72 * time.Hour, UploadCounter: nil,
	}
	app.orders = order.NewOrderService(app.deps)
	app.pay = order.NewPaymentCoordinator(app.deps)
	app.media = order.NewMediaService(app.deps, rdb)
	app.deps.UploadCounter = app.media
	app.saga = order.NewSagaService(app.deps, app.orders, app.pay)
	app.ful = fulfillment.NewService(app.deps)
	return app
}

// createTestOrder 经完整下单链路创建一笔就绪订单（返回订单 ID）。
func (a *testApp) createTestOrder(t *testing.T) string {
	t.Helper()
	res, err := a.orders.CreateOrder(context.Background(), order.CreateOrderInput{
		Actor:           model.Actor{UserID: "u1", Role: "customer"},
		IdempotencyKey:  fmt.Sprintf("11111111-1111-4111-8111-%012d", time.Now().UnixNano()%1e12),
		Items:           []order.CreateOrderItem{{SkuID: "22222222-2222-4222-8222-222222222222", Qty: 10, SnapshotPrice: "10.00"}},
		DeliveryAddress: "收货地址",
	})
	require.NoError(t, err)
	return res.Order.Order.ID
}
