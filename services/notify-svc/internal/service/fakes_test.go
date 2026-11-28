package service

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.uber.org/zap/zaptest/observer"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"github.com/cfac120/ganfanon/pkg/grpcx"
	userv1 "github.com/cfac120/ganfanon/proto/gen/go/user/v1"

	"github.com/cfac120/ganfanon/services/notify-svc/internal/client"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/model"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/store"
)

// fakeStore 内嵌 store.Store（ST10 ①：单一聚合接口 + 测试内嵌覆写）。
// 未覆写的方法调用即 nil 接口 panic——迫使每个用例显式声明它依赖的持久化面，
// 避免「测试悄悄走了真实实现」的假绿。
type fakeStore struct {
	store.Store
	mu sync.Mutex

	insertNotificationFn        func(context.Context, *model.Notification) (bool, error)
	notifications               []model.Notification
	inserted                    []model.Notification
	emailStatusCalls            []string
	languageCalls               []*string
	unreadNotifications         int64
	unreadNotificationsByUser   map[string]int64
	unreadNotificationsBatchFn  func(context.Context, []string) (map[string]int64, error)
	unreadNotificationBatchCall int

	insertMessageFn      func(context.Context, *model.Message) (bool, error)
	findByClientMsgIDFn  func(context.Context, string, string) (*model.Message, error)
	nextSeqFn            func(context.Context, string) (uint64, error)
	nextSeqCalls         int
	insertedMessages     []model.Message
	listMessagesAfterFn  func(context.Context, string, uint64, int) ([]model.Message, error)
	touchConversationFn  func(context.Context, string, *string, time.Time, string, uint64) error
	touchCalls           []touchCall
	getOrCreateConvFn    func(context.Context, string, string) (*model.Conversation, bool, error)
	getConversationFn    func(context.Context, string) (*model.Conversation, error)
	advanceReadSeqFn     func(context.Context, string, string, uint64) error
	advanceReadSeqCalls  []uint64
	rebindSalesFn        func(context.Context, string, string) (bool, error)
	rebindCalls          [][2]string
	listConversationsFn  func(context.Context, string, string, int) ([]model.Conversation, string, error)
	latestMessagesFn     func(context.Context, []string) (map[string]model.Message, error)
	unreadCountsFn       func(context.Context, string, []string) (map[string]int64, error)
	unreadCountsCalls    [][]string
	conversationUnreadFn func(context.Context, string) (int64, error)
	conversationUnreadN  int
	listNotificationsFn  func(context.Context, string, store.NotificationFilter, string, int) ([]model.Notification, string, error)
	markReadFn           func(context.Context, string, string) (bool, error)
	markAllReadFn        func(context.Context, string) (int64, error)
	getDeadLetterFn      func(context.Context, string) (*model.DeadLetter, error)
	listDeadLettersFn    func(context.Context, string, string, int) ([]model.DeadLetter, string, error)
	setLanguagesFn       func(context.Context, []store.LanguageUpdate) error
	setLanguagesCalls    int
}

type touchCall struct {
	convID   string
	summary  *string
	at       time.Time
	senderID string
	seq      uint64
}

// InsertNotifications 模拟无序批量写入：insertNotificationFn 非空时逐行取其判定（测试注入 dup / 失败），
// 否则按 {event_id, target_user_id} 是否已有行判 dup。未撞键的行落到 notifications，供后续轮次的
// FindNotificationsByEvent / SetEmailStatus 读取（与真实集合的行为一致）。
func (f *fakeStore) InsertNotifications(ctx context.Context, ns []*model.Notification) ([]store.NotificationInsertResult, error) {
	f.mu.Lock()
	for _, n := range ns {
		f.inserted = append(f.inserted, *n)
	}
	f.mu.Unlock()

	results := make([]store.NotificationInsertResult, len(ns))
	if f.insertNotificationFn != nil {
		for i, n := range ns {
			dup, err := f.insertNotificationFn(ctx, n)
			if err != nil {
				return nil, err
			}
			results[i].Dup = dup
		}
		return results, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, n := range ns {
		for _, e := range f.notifications {
			if e.EventID == n.EventID && e.UserID == n.UserID {
				results[i].Dup = true
				break
			}
		}
		if !results[i].Dup {
			row := *n
			row.ID = bson.NewObjectID()
			f.notifications = append(f.notifications, row)
		}
	}
	return results, nil
}

func (f *fakeStore) FindNotificationsByEvent(_ context.Context, eventID string) ([]model.Notification, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []model.Notification
	for _, n := range f.notifications {
		if n.EventID == eventID {
			out = append(out, n)
		}
	}
	return out, nil
}

func (f *fakeStore) SetEmailStatus(_ context.Context, userID, eventID, status string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.emailStatusCalls = append(f.emailStatusCalls, userID+"/"+eventID+"/"+status)
	for i := range f.notifications {
		if f.notifications[i].UserID == userID && f.notifications[i].EventID == eventID {
			f.notifications[i].EmailStatus = status
		}
	}
	return nil
}

func (f *fakeStore) SetNotificationLanguages(ctx context.Context, updates []store.LanguageUpdate) error {
	if f.setLanguagesFn != nil {
		return f.setLanguagesFn(ctx, updates)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.setLanguagesCalls++
	for _, u := range updates {
		f.languageCalls = append(f.languageCalls, u.Lang)
	}
	return nil
}

func (f *fakeStore) CountUnreadNotifications(_ context.Context, _ string) (int64, error) {
	return f.unreadNotifications, nil
}

func (f *fakeStore) CountUnreadNotificationsByUsers(ctx context.Context, userIDs []string) (map[string]int64, error) {
	f.mu.Lock()
	f.unreadNotificationBatchCall++
	f.mu.Unlock()
	if f.unreadNotificationsBatchFn != nil {
		return f.unreadNotificationsBatchFn(ctx, userIDs)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[string]int64, len(userIDs))
	for _, userID := range userIDs {
		if f.unreadNotificationsByUser != nil {
			out[userID] = f.unreadNotificationsByUser[userID]
			continue
		}
		out[userID] = f.unreadNotifications
	}
	return out, nil
}

func (f *fakeStore) InsertMessage(ctx context.Context, m *model.Message) (bool, error) {
	f.mu.Lock()
	f.insertedMessages = append(f.insertedMessages, *m)
	f.mu.Unlock()
	if f.insertMessageFn != nil {
		return f.insertMessageFn(ctx, m)
	}
	return false, nil
}

func (f *fakeStore) FindMessageByClientMsgID(ctx context.Context, convID, id string) (*model.Message, error) {
	if f.findByClientMsgIDFn != nil {
		return f.findByClientMsgIDFn(ctx, convID, id)
	}
	return nil, store.ErrNotFound
}

func (f *fakeStore) NextSeq(ctx context.Context, convID string) (uint64, error) {
	f.mu.Lock()
	f.nextSeqCalls++
	f.mu.Unlock()
	if f.nextSeqFn != nil {
		return f.nextSeqFn(ctx, convID)
	}
	return 1, nil
}

func (f *fakeStore) ListMessagesAfter(ctx context.Context, convID string, after uint64, limit int) ([]model.Message, error) {
	if f.listMessagesAfterFn != nil {
		return f.listMessagesAfterFn(ctx, convID, after, limit)
	}
	return nil, nil
}

func (f *fakeStore) TouchConversation(ctx context.Context, touch store.ConversationTouch) error {
	f.mu.Lock()
	f.touchCalls = append(f.touchCalls, touchCall{touch.ConvID, touch.Summary, touch.At, touch.SenderID, touch.Seq})
	f.mu.Unlock()
	if f.touchConversationFn != nil {
		return f.touchConversationFn(ctx, touch.ConvID, touch.Summary, touch.At, touch.SenderID, touch.Seq)
	}
	return nil
}

func (f *fakeStore) GetOrCreateConversation(ctx context.Context, customerID, salesID string) (*model.Conversation, bool, error) {
	if f.getOrCreateConvFn != nil {
		return f.getOrCreateConvFn(ctx, customerID, salesID)
	}
	return &model.Conversation{ID: "conv-1", CustomerID: customerID, SalesID: salesID}, true, nil
}

func (f *fakeStore) GetConversation(ctx context.Context, convID string) (*model.Conversation, error) {
	if f.getConversationFn != nil {
		return f.getConversationFn(ctx, convID)
	}
	return nil, store.ErrNotFound
}

func (f *fakeStore) AdvanceReadSeq(ctx context.Context, convID, userID string, seq uint64) error {
	f.mu.Lock()
	f.advanceReadSeqCalls = append(f.advanceReadSeqCalls, seq)
	f.mu.Unlock()
	if f.advanceReadSeqFn != nil {
		return f.advanceReadSeqFn(ctx, convID, userID, seq)
	}
	return nil
}

func (f *fakeStore) RebindSales(ctx context.Context, customerID, newSalesID string) (bool, error) {
	f.mu.Lock()
	f.rebindCalls = append(f.rebindCalls, [2]string{customerID, newSalesID})
	f.mu.Unlock()
	if f.rebindSalesFn != nil {
		return f.rebindSalesFn(ctx, customerID, newSalesID)
	}
	return false, nil
}

func (f *fakeStore) ListConversations(ctx context.Context, userID, cursor string, limit int) ([]model.Conversation, string, error) {
	if f.listConversationsFn != nil {
		return f.listConversationsFn(ctx, userID, cursor, limit)
	}
	return nil, "", nil
}

func (f *fakeStore) LatestMessages(ctx context.Context, ids []string) (map[string]model.Message, error) {
	if f.latestMessagesFn != nil {
		return f.latestMessagesFn(ctx, ids)
	}
	return map[string]model.Message{}, nil
}

func (f *fakeStore) UnreadCounts(ctx context.Context, userID string, ids []string) (map[string]int64, error) {
	f.mu.Lock()
	f.unreadCountsCalls = append(f.unreadCountsCalls, ids)
	f.mu.Unlock()
	if f.unreadCountsFn != nil {
		return f.unreadCountsFn(ctx, userID, ids)
	}
	return map[string]int64{}, nil
}

func (f *fakeStore) ConversationUnread(ctx context.Context, userID string) (int64, error) {
	f.mu.Lock()
	f.conversationUnreadN++
	f.mu.Unlock()
	if f.conversationUnreadFn != nil {
		return f.conversationUnreadFn(ctx, userID)
	}
	return 0, nil
}

func (f *fakeStore) ListNotifications(ctx context.Context, userID string, flt store.NotificationFilter, cursor string, limit int) ([]model.Notification, string, error) {
	if f.listNotificationsFn != nil {
		return f.listNotificationsFn(ctx, userID, flt, cursor, limit)
	}
	return nil, "", nil
}

func (f *fakeStore) MarkNotificationRead(ctx context.Context, userID, id string) (bool, error) {
	if f.markReadFn != nil {
		return f.markReadFn(ctx, userID, id)
	}
	return false, nil
}

func (f *fakeStore) MarkAllNotificationsRead(ctx context.Context, userID string) (int64, error) {
	if f.markAllReadFn != nil {
		return f.markAllReadFn(ctx, userID)
	}
	return 0, nil
}

func (f *fakeStore) GetDeadLetter(ctx context.Context, id string) (*model.DeadLetter, error) {
	if f.getDeadLetterFn != nil {
		return f.getDeadLetterFn(ctx, id)
	}
	return nil, store.ErrNotFound
}

func (f *fakeStore) ListDeadLetters(ctx context.Context, group, cursor string, limit int) ([]model.DeadLetter, string, error) {
	if f.listDeadLettersFn != nil {
		return f.listDeadLettersFn(ctx, group, cursor, limit)
	}
	return nil, "", nil
}

func (f *fakeStore) snapshot() ([]model.Notification, []string, []touchCall, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]model.Notification(nil), f.inserted...),
		append([]string(nil), f.emailStatusCalls...),
		append([]touchCall(nil), f.touchCalls...),
		f.nextSeqCalls
}

// fakeDir 是 UserDirectory 替身。
type fakeDir struct {
	mu        sync.Mutex
	userFn    func(context.Context, string) (client.DirectoryUser, error)
	roleFn    func(context.Context, string, uint32) ([]string, error)
	contactFn func(context.Context, []string) ([]client.Contact, error)
	userCalls int
	roleCalls int
}

func (d *fakeDir) User(ctx context.Context, id string) (client.DirectoryUser, error) {
	d.mu.Lock()
	d.userCalls++
	d.mu.Unlock()
	if d.userFn != nil {
		return d.userFn(ctx, id)
	}
	return client.DirectoryUser{ID: id, Role: "customer"}, nil
}

func (d *fakeDir) RoleMembers(ctx context.Context, role string, region uint32) ([]string, error) {
	d.mu.Lock()
	d.roleCalls++
	d.mu.Unlock()
	if d.roleFn != nil {
		return d.roleFn(ctx, role, region)
	}
	return nil, nil
}

func (d *fakeDir) Contacts(ctx context.Context, ids []string) ([]client.Contact, error) {
	if d.contactFn != nil {
		return d.contactFn(ctx, ids)
	}
	out := make([]client.Contact, 0, len(ids))
	for _, id := range ids {
		out = append(out, client.Contact{UserID: id, Email: id + "@example.com", Name: "n-" + id, Language: "en"})
	}
	return out, nil
}

// fakeMailer 记录型 Mailer。
type fakeMailer struct {
	mu     sync.Mutex
	mails  []client.Mail
	sendFn func(context.Context, client.Mail) error
}

func (m *fakeMailer) Send(ctx context.Context, mail client.Mail) error {
	m.mu.Lock()
	m.mails = append(m.mails, mail)
	m.mu.Unlock()
	if m.sendFn != nil {
		return m.sendFn(ctx, mail)
	}
	return nil
}

func (m *fakeMailer) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.mails)
}

func (m *fakeMailer) last() client.Mail {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.mails) == 0 {
		return client.Mail{}
	}
	return m.mails[len(m.mails)-1]
}

// tos 返回各次投递的收件人地址（按调用序）。
func (m *fakeMailer) tos() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, 0, len(m.mails))
	for _, mail := range m.mails {
		out = append(out, mail.To)
	}
	return out
}

// attachments 返回各次投递携带的附件字节（nil = 无附件），顺序同调用序。
func (m *fakeMailer) attachments() [][]byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([][]byte, 0, len(m.mails))
	for _, mail := range m.mails {
		if mail.Attachment != nil {
			out = append(out, mail.Attachment.Data)
			continue
		}
		out = append(out, nil)
	}
	return out
}

// pushCall 是一次 Pusher.Push 的记录。
type pushCall struct {
	targets []string
	frame   OutboundFrame
}

// fakePusher 记录型 Pusher。
type fakePusher struct {
	mu     sync.Mutex
	calls  []pushCall
	pushFn func([]string, OutboundFrame) error
}

func (p *fakePusher) Push(targets []string, frame OutboundFrame) error {
	p.mu.Lock()
	p.calls = append(p.calls, pushCall{append([]string(nil), targets...), frame})
	p.mu.Unlock()
	if p.pushFn != nil {
		return p.pushFn(targets, frame)
	}
	return nil
}

func (p *fakePusher) snapshot() []pushCall {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]pushCall(nil), p.calls...)
}

// errBoom 是通用失败注入。
var errBoom = errors.New("boom")

// codeUserSvc 是只回指定 gRPC code 的假 user-svc。
type codeUserSvc struct {
	userv1.UnimplementedUserServiceServer
	code codes.Code
}

// 三个 RPC 一律回同一 code：只覆写其一会让另外两个落到 Unimplemented——
// 而 Unimplemented 是**已登记**码（fellBack=false），会把兜底断言静默变成假绿。
func (c *codeUserSvc) ListUsersByIDs(context.Context, *userv1.ListUsersByIDsRequest) (*userv1.ListUsersByIDsResponse, error) {
	return nil, status.Error(c.code, "injected")
}

func (c *codeUserSvc) ListUserIDsByRole(context.Context, *userv1.ListUserIDsByRoleRequest) (*userv1.ListUserIDsByRoleResponse, error) {
	return nil, status.Error(c.code, "injected")
}

func (c *codeUserSvc) GetUser(context.Context, *userv1.GetUserRequest) (*userv1.GetUserResponse, error) {
	return nil, status.Error(c.code, "injected")
}

// newDirWithCode 用**真实出站适配器** + 进程内假 user-svc 构造目录替身：
// client.FellBack 的信号来自真实映射链，而不是测试自造的错误形状
// （fallbackError 在 client 包内不可导出，service 侧无法也不应伪造）。
func newDirWithCode(t *testing.T, code codes.Code) client.UserDirectory {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	validator, err := grpcx.NewValidator()
	require.NoError(t, err)
	srv := grpc.NewServer(grpc.ChainUnaryInterceptor(
		grpcx.NewServerUnaryInterceptors([]string{"notify-svc"}, validator)...))
	userv1.RegisterUserServiceServer(srv, &codeUserSvc{code: code})
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(func() { srv.Stop(); _ = lis.Close() })

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithChainUnaryInterceptor(grpcx.NewClientUnaryInterceptors(grpcx.ClientChainOpt{
			CallerService: "notify-svc", Downstream: "user-svc",
			Timeout: 3 * time.Second, MaxRetries: 2,
		})...))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return client.NewUserDirectory(conn)
}

// notifyEvent 构造一条通知事件（本包测试共享）。
func notifyEvent(eventType, eventID string, targets []string, extra map[string]any) Event {
	p := map[string]any{"event_id": eventID, "target_user_ids": targets}
	for k, v := range extra {
		p[k] = v
	}
	raw, err := json.Marshal(p)
	if err != nil {
		panic(err)
	}
	return Event{ID: eventID, Type: eventType, Topic: "topic-x", Group: "notify-svc-order", Payload: raw}
}

// auditBy 过滤 observer 中指定 action 的审计条目（本包测试共享）。
func auditBy(obs *observer.ObservedLogs, action string) []observer.LoggedEntry {
	var out []observer.LoggedEntry
	for _, e := range obs.All() {
		if e.ContextMap()["action"] == action {
			out = append(out, e)
		}
	}
	return out
}

// fieldOf 读审计条目的附加字段（本包测试共享）。
func fieldOf(e observer.LoggedEntry, key string) any { return e.ContextMap()[key] }
