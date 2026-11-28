// Package store 是 notify-svc 的纯持久化层（GC25）：MongoDB 聚合 Store 与
// Redis 三面（吊销读源 / WS 广播底板 / 角色缓存）。不含业务编排——
// 幂等分支、通道分流与文案一律在 service 层判定。
package store

import (
	"context"
	"errors"
	"time"

	"go.mongodb.org/mongo-driver/v2/mongo"

	"github.com/cfac120/ganfanon/services/notify-svc/internal/model"
)

// ErrNotFound 是「行不存在」的统一哨兵：GetConversation / GetDeadLetter /
// FindMessageByClientMsgID 无命中时返回，由 service 映射为 404（防枚举）。
var ErrNotFound = errors.New("store: not found")

// ErrInvalidCursor 是游标串非法的哨兵：不透明串解码失败一律归此类，
// 由 service 映射为 ErrInvalidParam（400）——不得退化成 500。
var ErrInvalidCursor = errors.New("store: invalid cursor")

// NotificationFilter 是 inbox 列表的筛选条件（N32 / AD71）；零值 = 不过滤。
// 合法性（type 在矩阵内、from ≤ to）由 service 校验，store 只按值绑定。
type NotificationFilter struct {
	Type string
	From time.Time
	To   time.Time
}

// NotificationInsertResult 是批量写入中一行的结果：零值 = 已插入。
type NotificationInsertResult struct {
	Dup    bool // 撞 {event_id, target_user_id} 唯一索引：该通知已写过（N22 幂等判据）
	Failed bool // 非重复键的写错误，本行未落库
}

// LanguageUpdate 是一次 language 回填：按 {user_id, event_id} 定位该收件人的 inbox 行；nil = NULL。
type LanguageUpdate struct {
	UserID  string
	EventID string
	Lang    *string
}

// ConversationTouch 是一次会话物化缓存推进：写摘要 / 时间，并把 SenderID 的
// last_read_seq 以 $max 推进到 Seq（N27 ②）。
type ConversationTouch struct {
	ConvID   string
	Summary  *string
	At       time.Time
	SenderID string
	Seq      uint64
}

// Store 是本服务唯一的聚合持久化接口（ST10 ①：不拆子接口，测试内嵌覆写）。
//
// 判据约定：
//   - Insert* 的 dup 由 mongo.IsDuplicateKeyError 判定，是 N22 / N28 / N37 幂等分支的唯一依据；
//     写扩散经 InsertNotifications 一次批量写入，逐行回填 dup（单行版本供测试与单收件人场景）；
//   - NextSeq 只原子递增 last_seq（N27 ①），缓存与位点由 TouchConversation 单独更新（N27 ②）；
//   - List* 一律游标分页、禁 skip（N34）；ListMessagesAfter 多取一行供调用方判 hasMore；
//   - 未读判据一律取实际 messages（N39 / N40），不得以 last_seq − last_read_seq 计数。
type Store interface {
	Ping(ctx context.Context) error
	VerifyIndexes(ctx context.Context) error

	InsertMessage(ctx context.Context, m *model.Message) (dup bool, err error)
	FindMessageByClientMsgID(ctx context.Context, convID, clientMsgID string) (*model.Message, error)
	ListMessagesAfter(ctx context.Context, convID string, afterSeq uint64, limit int) ([]model.Message, error)
	NextSeq(ctx context.Context, convID string) (uint64, error)

	GetOrCreateConversation(ctx context.Context, customerID, salesID string) (*model.Conversation, bool, error)
	GetConversation(ctx context.Context, convID string) (*model.Conversation, error)
	TouchConversation(ctx context.Context, touch ConversationTouch) error
	AdvanceReadSeq(ctx context.Context, convID, userID string, seq uint64) error
	RebindSales(ctx context.Context, customerID, newSalesID string) (changed bool, err error)
	ListConversations(ctx context.Context, userID string, cursor string, limit int) ([]model.Conversation, string, error)
	LatestMessages(ctx context.Context, convIDs []string) (map[string]model.Message, error)
	UnreadCounts(ctx context.Context, userID string, convIDs []string) (map[string]int64, error)
	ConversationUnread(ctx context.Context, userID string) (int64, error)

	InsertNotifications(ctx context.Context, ns []*model.Notification) (results []NotificationInsertResult, err error)
	ListNotifications(ctx context.Context, userID string, f NotificationFilter, cursor string, limit int) ([]model.Notification, string, error)
	CountUnreadNotifications(ctx context.Context, userID string) (int64, error)
	CountUnreadNotificationsByUsers(ctx context.Context, userIDs []string) (map[string]int64, error)
	MarkNotificationRead(ctx context.Context, userID, id string) (bool, error)
	MarkAllNotificationsRead(ctx context.Context, userID string) (int64, error)
	FindNotificationsByEvent(ctx context.Context, eventID string) ([]model.Notification, error)
	SetEmailStatus(ctx context.Context, userID, eventID, status string) error
	SetNotificationLanguages(ctx context.Context, updates []LanguageUpdate) error

	MarkProcessed(ctx context.Context, eventID, eventType string) (first bool, err error)
	IsProcessed(ctx context.Context, eventID string) (bool, error)
	InsertDeadLetter(ctx context.Context, d *model.DeadLetter) (dup bool, err error)
	GetDeadLetter(ctx context.Context, id string) (*model.DeadLetter, error)
	ListDeadLetters(ctx context.Context, group, cursor string, limit int) ([]model.DeadLetter, string, error)
}

// NewMongoStore 由注入的客户端与库名构造聚合 Store。
// 客户端须开启 options.BSONOptions{DefaultDocumentM: true}（见 model.Message.Payload 注释）。
func NewMongoStore(client *mongo.Client, db string) Store {
	return &mongoStore{db: client.Database(db)}
}
