package main

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readpref"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
	"google.golang.org/grpc"

	"github.com/cfac120/ganfanon/pkg/config"
	"github.com/cfac120/ganfanon/pkg/grpcx"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/cfac120/ganfanon/pkg/otelx"
	"github.com/cfac120/ganfanon/pkg/outbox"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/client"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/consumer"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/service"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/store"
)

type telemetryResources struct {
	tp             trace.TracerProvider
	tracerShutdown func()
	meterShutdown  func()
}

type storeResources struct {
	st  store.Store
	rs  *store.RedisStore
	mc  *mongo.Client
	rdb *redis.Client
}

type clientResources struct {
	conn *grpc.ClientConn
	dir  client.UserDirectory
	auth *middleware.TokenAuthenticator
}

type processingResources struct {
	hub   *service.Hub
	svc   service.Service
	proc  *consumer.Processor
	specs []consumer.GroupSpec
	cm    *outbox.ConsumerMetrics
}

type appResources struct {
	base *config.BaseConfig
	cfg  svcConfig
	telemetryResources
	storeResources
	clientResources
	processingResources
}

func loadServiceConfig() (*config.BaseConfig, svcConfig) {
	config.MustLoad(".env")
	base, err := config.UnmarshalBaseConfig()
	if err != nil {
		logger.L().Fatal("notify-svc: unmarshal base config", zap.Error(err))
	}
	cfg, err := loadSvcConfig()
	if err != nil {
		logger.L().Fatal("notify-svc: load service config", zap.Error(err))
	}
	return base, cfg
}

func initTelemetry(ctx context.Context, serviceName string) telemetryResources {
	tp, tracerShutdown := otelx.InitTracer(ctx, serviceName)
	_, meterShutdown, err := otelx.InitMeter()
	if err != nil {
		logger.L().Fatal("notify-svc: init meter", zap.Error(err))
	}
	if err := grpcx.ValidateRegistration(); err != nil {
		logger.L().Fatal("notify-svc: grpc elasticity registration", zap.Error(err))
	}
	return telemetryResources{tp: tp, tracerShutdown: tracerShutdown, meterShutdown: meterShutdown}
}

func openStores(ctx context.Context, base *config.BaseConfig) storeResources {
	dbName, err := databaseFromURI(base.Mongo.URI)
	if err != nil {
		logger.L().Fatal("notify-svc: mongo uri", zap.Error(err))
	}
	// DefaultDocumentM 必须开启：否则 Message.Payload(any) 解码为 bson.D，
	// 出站 json.Marshal 会输出 [{Key,Value}] 数组、破坏 N44 帧形状。
	mc, err := mongo.Connect(options.Client().ApplyURI(base.Mongo.URI).
		SetBSONOptions(&options.BSONOptions{DefaultDocumentM: true}))
	if err != nil {
		logger.L().Fatal("notify-svc: connect mongo", zap.Error(err))
	}
	if err := mc.Ping(ctx, readpref.Primary()); err != nil {
		logger.L().Fatal("notify-svc: ping mongo", zap.Error(err))
	}
	st := store.NewMongoStore(mc, dbName)
	// N17 启动索引自检 fail-fast：不得惰性创建、不得带病就绪。
	if err := st.VerifyIndexes(ctx); err != nil {
		logger.L().Fatal("notify-svc: index manifest drift", zap.Error(err))
	}
	rdb := redis.NewClient(&redis.Options{
		Addr: base.Redis.Addr, Username: base.Redis.Username, Password: base.Redis.Password,
	})
	if err := rdb.Ping(ctx).Err(); err != nil {
		logger.L().Fatal("notify-svc: ping redis", zap.Error(err))
	}
	return storeResources{st: st, rs: store.NewRedis(rdb), mc: mc, rdb: rdb}
}

func initClients(cfg svcConfig, base *config.BaseConfig, rs *store.RedisStore) clientResources {
	userConn, err := client.Dial(cfg.UserSvcAddr)
	if err != nil {
		logger.L().Fatal("notify-svc: dial user-svc", zap.Error(err))
	}
	dir := client.NewUserDirectory(userConn)
	authenticator, err := middleware.NewTokenAuthenticator(base.JWT.Secret, rs, base.JWT.SecretPrev)
	if err != nil {
		logger.L().Fatal("notify-svc: token authenticator", zap.Error(err))
	}
	return clientResources{conn: userConn, dir: dir, auth: authenticator}
}

func newProcessing(ctx context.Context, cfg svcConfig, stores storeResources, clients clientResources) processingResources {
	mailer := client.NewSMTPMailer(client.SMTPConfig{
		Host: cfg.SMTPHost, Port: cfg.SMTPPort, From: cfg.SMTPFrom,
		Username: cfg.SMTPUsername, Password: cfg.SMTPPassword,
	})
	metrics := service.NewMetrics(nil)
	cm := outbox.NewConsumerMetrics(nil)

	hub := service.NewHub(stores.rs, cfg.WSMaxConnections, uuid.NewString())
	go hub.Run(ctx)
	svc := service.New(service.Deps{
		Store: stores.st, Dir: clients.dir, Mailer: mailer, Pusher: hub,
		Metrics: metrics, Now: time.Now, RoleCache: stores.rs,
	})
	specs := consumer.GroupSpecs(consumer.Topics{
		Order: cfg.KafkaTopicOrder, Sourcing: cfg.KafkaTopicSourcing,
		User: cfg.KafkaTopicUser, Coupon: cfg.KafkaTopicCoupon,
	})
	proc := consumer.NewProcessor(stores.st, svc, cm, consumer.WithGroupEvents(consumer.GroupEvents(specs)))
	return processingResources{hub: hub, svc: svc, proc: proc, specs: specs, cm: cm}
}

func bootstrap(ctx context.Context, base *config.BaseConfig, cfg svcConfig) *appResources {
	telemetry := initTelemetry(ctx, cfg.ServiceName)
	stores := openStores(ctx, base)
	clients := initClients(cfg, base, stores.rs)
	processing := newProcessing(ctx, cfg, stores, clients)
	return &appResources{
		base: base, cfg: cfg, telemetryResources: telemetry,
		storeResources: stores, clientResources: clients, processingResources: processing,
	}
}

// prebuildDLQSeries 预建五组 kafka_dlq_total 零值序列（GC52：启动即暴露）。
func prebuildDLQSeries(cm *outbox.ConsumerMetrics, specs []consumer.GroupSpec) {
	for _, s := range specs {
		cm.KafkaDLQTotal.WithLabelValues(s.Group, s.Topic).Add(0)
	}
}

func startConsumer(ctx context.Context, a *appResources) *consumer.Runner {
	prebuildDLQSeries(a.cm, a.specs)
	runner, err := consumer.NewRunner(strings.Split(a.base.Kafka.Brokers, ","), a.specs, a.proc)
	if err != nil {
		logger.L().Fatal("notify-svc: new consumer runner", zap.Error(err))
	}
	if err := runner.Start(ctx); err != nil {
		logger.L().Fatal("notify-svc: start consumer", zap.Error(err))
	}
	return runner
}
