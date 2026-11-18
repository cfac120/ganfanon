package service

import (
	"context"
	"database/sql"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/store"
)

// 行读取是否加锁（store 读取方法的 forUpdate 形参）；调用点用具名取值替代裸 true/false。
const (
	readForUpdate = true
	readPlain     = false
)

// TxFunc 事务执行入口（pkg/db.WithTx 的适配签名；service 内一切跨行写操作经它编排）。
type TxFunc func(ctx context.Context, fn func(tx *sql.Tx) error) error

// ProcessedClaimer 消费幂等认领窄端口（*outbox.ProcessedEvents 实现、组件⑨注入；
// 两个 consumer 与 service 共用同一实例）。
type ProcessedClaimer interface {
	ClaimProcessed(ctx context.Context, tx *sql.Tx, eventID, eventType string) (bool, error)
}

// Clock 时钟窄端口（邀约、取消墓碑与副本写入使用 UTC 毫秒值；报价窗口绝对时间由 DB 生成）。
type Clock interface {
	Now() time.Time
}

// Deps 依赖聚合（构造参数、无 DI 框架，ST9）。
// SourcingTopic 仅供发布侧死信列表的 topic 字段（OR20 ④），由组件⑨注入
// svcCfg.KafkaTopicSourcing，禁止硬编码。
type Deps struct {
	Store         store.Store
	Tx            TxFunc
	Processed     ProcessedClaimer
	Clock         Clock
	QuoteWindow   time.Duration
	SourcingTopic string
	Metrics       *Metrics
}

// Service sourcing-svc 业务编排层（GC25：业务逻辑与事务编排只在 service 层）。
type Service struct {
	store         store.Store
	tx            TxFunc
	processed     ProcessedClaimer
	clock         Clock
	quoteWindow   time.Duration
	sourcingTopic string
	metrics       *Metrics
}

// New 构造 Service。
func New(d Deps) *Service {
	return &Service{
		store:         d.Store,
		tx:            d.Tx,
		processed:     d.Processed,
		clock:         d.Clock,
		quoteWindow:   d.QuoteWindow,
		sourcingTopic: d.SourcingTopic,
		metrics:       d.Metrics,
	}
}

// nowUTC 取注入时钟的 UTC 毫秒值，供仍由应用负责的时间戳使用。
func (s *Service) nowUTC() time.Time {
	return s.clock.Now().UTC().Truncate(time.Millisecond)
}

// errNotFound / errInvalidParam / errFailedPrecondition / errForbidden
// 一律 WithMessage 指针形式：respondError 经 errors.As(*AppError) 提取，
// AppError 的 Error 为值接收者——链上包值为 AppError 值时指针提取落空、
// 会被误判为 500（user-svc 同款口径）。
func errNotFound(msg string) error {
	return apperr.ErrNotFound.WithMessage(msg)
}

func errInvalidParam(msg string) error {
	return apperr.ErrInvalidParam.WithMessage(msg)
}

func errFailedPrecondition(msg string) error {
	return apperr.ErrFailedPrecondition.WithMessage(msg)
}

func errForbidden(msg string) error {
	return apperr.ErrForbidden.WithMessage(msg)
}
