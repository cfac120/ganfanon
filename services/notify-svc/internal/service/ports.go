// Package service 是 notify-svc 的业务编排层（GC25）：单包多文件（ST10 ②），
// 只经 Store / UserDirectory / Mailer / Pusher 接口访问外部，不直调 gRPC。
package service

import (
	"context"
	"encoding/json"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/client"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/store"
)

// 出站与持久化接口别名：单一事实源在 store / client，service 不重复定义（ST10）。
type (
	// Store 是聚合持久化接口。
	Store = store.Store
	// UserDirectory 是 user-svc 只读目录。
	UserDirectory = client.UserDirectory
	// Mail 是一封业务邮件。
	Mail = client.Mail
	// Mailer 是邮件投递接口。
	Mailer = client.Mailer
)

// Pusher 把一帧推给目标用户（由 *Hub 实现：本地连接表 + Redis Pub/Sub 底板，N4）。
type Pusher interface {
	Push(targetUserIDs []string, frame OutboundFrame) error
}

// roleCache 是角色解析缓存的窄接口（N21，由 *store.RedisStore 满足）。
// 缓存只是加速层：任何失败按未命中处理，不得让 Redis 故障使事件失败。
type roleCache interface {
	GetRoleMembers(ctx context.Context, role string, regionID uint32) ([]string, bool, error)
	SetRoleMembers(ctx context.Context, role string, regionID uint32, ids []string) error
}

// ConnIdentity 是握手后固定在连接上的身份（N2 / N5）。
// Exp 是握手 token 的到期时刻：连接有效期 = token 剩余寿命，到点主动关闭（4401）。
type ConnIdentity struct {
	UserID  string
	Role    string
	SalesID string
	Exp     time.Time
}

// InboxQuery 是 inbox 列表入参（N32 / AD71）；Cursor 为空即首页。
type InboxQuery struct {
	Type        string
	CreatedFrom string
	CreatedTo   string
	Cursor      string
	Limit       int
}

// InboxRow 是 §9.5 的 inbox 响应行——**不出** user_id / event_id / target_user_id /
// language / email_status（N32 内部字段）。
type InboxRow struct {
	ID        string    `json:"id"`
	Type      string    `json:"type"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	Read      bool      `json:"read"`
	RefType   string    `json:"ref_type"`
	RefID     *string   `json:"ref_id"`
	CreatedAt time.Time `json:"created_at"`
}

// InboxPage 是游标分页信封（§九 通用约定 ②：数组键统一 items）。
type InboxPage struct {
	Items      []InboxRow `json:"items"`
	NextCursor string     `json:"next_cursor,omitempty"`
}

// ConversationRow 是会话列表行（N39）。LastMessage / LastMessageAt 取实际 messages
// 的最新行，TTL 清空后为 NULL；UnreadCount 是该会话本人的实际未读行数。
type ConversationRow struct {
	ConversationID string     `json:"conversation_id"`
	PeerUserID     string     `json:"peer_user_id"`
	PeerName       string     `json:"peer_name"`
	PeerRole       string     `json:"peer_role"`
	LastMessage    *string    `json:"last_message"`
	LastMessageAt  *time.Time `json:"last_message_at"`
	UnreadCount    int64      `json:"unread_count"`
}

// ConversationPage 是会话列表游标分页信封。
type ConversationPage struct {
	Items      []ConversationRow `json:"items"`
	NextCursor string            `json:"next_cursor,omitempty"`
}

// MessagePage 是会话历史游标分页信封（cursor = 上一页末条 seq）。
type MessagePage struct {
	Items      []OutboundMessage `json:"items"`
	NextCursor string            `json:"next_cursor,omitempty"`
}

// DeadLetterRow 是 OR20 ④ 的归一死信行（列表行与重放响应同构）。
// Payload / TraceContext 以 JSON 值下发（「payload JSON」「trace_context JSON」，
// 与其余四个死信端点服务同形）：payload 恒为 JSON 对象；trace_context 为 W3C JSON 对象，
// 无链路时为 null。Source 恒 "consume"、Replayable 恒 true、MovedAt 恒空串——本服务无发布侧死信、
// 无「硬性不可重放」的登记情形（N20 过期与 N21 恢复后均可重放）。
type DeadLetterRow struct {
	ID               string          `json:"id"`
	Source           string          `json:"source"`
	EventID          string          `json:"event_id"`
	EventType        string          `json:"event_type"`
	Topic            string          `json:"topic"`
	ConsumerGroup    string          `json:"consumer_group"`
	Payload          json.RawMessage `json:"payload"`
	ErrorMessage     *string         `json:"error_message"`
	DeliveryAttempts int             `json:"delivery_attempts"`
	TraceContext     json.RawMessage `json:"trace_context"`
	CreatedAt        time.Time       `json:"created_at"`
	MovedAt          string          `json:"moved_at"`
	Replayable       bool            `json:"replayable"`
}

// DeadLetterPage 是死信列表游标分页信封。
type DeadLetterPage struct {
	Items      []DeadLetterRow `json:"items"`
	NextCursor string          `json:"next_cursor,omitempty"`
}

// ReplayResult 是重放响应（OR20 ④ / N20）。Degraded 标识 #16 过期附件降级为无邮件附件。
type ReplayResult struct {
	Replayed bool   `json:"replayed"`
	ID       string `json:"id"`
	Source   string `json:"source"`
	Degraded bool   `json:"degraded"`
}

// Service 是本服务的全部业务入口（handler 与消费端只经此接口）。
// 方法随组件④各 TDD 步增量落地，最终面为计划声明的 14 个方法。
type Service interface {
	ListInbox(ctx context.Context, userID string, q InboxQuery) (InboxPage, error)
	UnreadInbox(ctx context.Context, userID string) (int64, error)
	MarkInboxRead(ctx context.Context, userID, id string) error
	MarkAllInboxRead(ctx context.Context, userID string) (int64, error)
	ListConversations(ctx context.Context, userID, role, cursor string, limit int) (ConversationPage, error)
	ConversationHistory(ctx context.Context, userID, convID, cursor string, limit int) (MessagePage, error)
	ConversationUnread(ctx context.Context, userID string) (int64, error)
	MarkConversationRead(ctx context.Context, userID, convID string, lastReadSeq uint64) error
	ListDeadLetters(ctx context.Context, group, cursor string, limit int) (DeadLetterPage, error)
	ReplayDeadLetter(ctx context.Context, actor, id string) (ReplayResult, error)
	AuthorizeConn(ctx context.Context, claims *jwtx.CustomClaims) (ConnIdentity, error)
	HandleSend(ctx context.Context, c ConnIdentity, in InboundMessage) (SendAck, error)
	Catchup(ctx context.Context, c ConnIdentity, convID string, afterSeq uint64, limit int) ([]OutboundMessage, bool, error)
	HandleEvent(ctx context.Context, ev Event) (degraded bool, err error)
}

// Deps 是显式依赖注入（ST10：不上 DI 框架）。
type Deps struct {
	Store   Store
	Dir     UserDirectory
	Mailer  Mailer
	Pusher  Pusher
	Metrics *Metrics
	Now     func() time.Time
	// RoleCache 是 N21 的角色解析缓存（*store.RedisStore）；nil 表示不缓存、直调 gRPC。
	RoleCache roleCache
}

type service struct {
	store   Store
	dir     UserDirectory
	mailer  Mailer
	pusher  Pusher
	metrics *Metrics
	now     func() time.Time
	roles   roleCache
}

// New 组装 Service。Now 缺省为 time.Now；Metrics 缺省注册到独立注册表
// （避免测试污染全局默认注册表）。
func New(deps Deps) Service {
	now := deps.Now
	if now == nil {
		now = time.Now
	}
	metrics := deps.Metrics
	if metrics == nil {
		metrics = NewMetrics(prometheus.NewRegistry())
	}
	return &service{
		store: deps.Store, dir: deps.Dir, mailer: deps.Mailer, pusher: deps.Pusher,
		metrics: metrics, now: now, roles: deps.RoleCache,
	}
}

// defaultSleep 是可注入的默认退避睡眠（Hub 重订用）；synctest bubble 内由假时钟驱动。
var defaultSleep = time.Sleep
