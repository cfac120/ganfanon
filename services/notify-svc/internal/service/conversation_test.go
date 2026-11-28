package service

import (
	"context"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/v2/bson"
	"google.golang.org/grpc/codes"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/client"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/model"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/store"
)

func convSvc(t *testing.T, st *fakeStore, dir UserDirectory) *service {
	t.Helper()
	return New(Deps{
		Store: st, Dir: dir, Mailer: &fakeMailer{}, Pusher: &fakePusher{},
		Metrics: NewMetrics(prometheus.NewRegistry()), Now: time.Now,
	}).(*service)
}

// TestConversationAndInbox — N39 / N40 / N42 ③：角色范围、目录失败 503、
// 跨会话未读聚合、位点三错误码。
func TestConversationAndInbox(t *testing.T) {
	t.Run("non_customer_sales_gets_empty_page", func(t *testing.T) {
		testutil.ObserverLogger(t)
		st := &fakeStore{}
		s := convSvc(t, st, &fakeDir{})
		for _, role := range []string{jwtx.RoleSupplier, jwtx.RoleAdmin, jwtx.RoleSeniorAdmin, jwtx.RoleInspector} {
			page, err := s.ListConversations(context.Background(), "u", role, "", 20)
			require.NoError(t, err)
			require.Empty(t, page.Items, "%s 无会话", role)
			require.Empty(t, page.NextCursor)
		}
		require.Empty(t, st.unreadCountsCalls, "空角色范围不得打库")
	})

	t.Run("rows_use_actual_latest_message", func(t *testing.T) {
		testutil.ObserverLogger(t)
		at := time.UnixMilli(1764115200000).UTC()
		stale := "stale cache"
		staleAt := time.UnixMilli(1700000000000).UTC()
		conv := &model.Conversation{
			ID: testConvID, CustomerID: testCustomer, SalesID: testSales,
			Participants: [2]model.Participant{
				{UserID: testCustomer, Role: jwtx.RoleCustomer},
				{UserID: testSales, Role: jwtx.RoleSales, LastReadSeq: 1},
			},
			LastSeq: 5, LastMessage: &stale, LastMessageAt: &staleAt,
		}
		st := &fakeStore{
			listConversationsFn: func(context.Context, string, string, int) ([]model.Conversation, string, error) {
				return []model.Conversation{*conv}, "", nil
			},
			latestMessagesFn: func(context.Context, []string) (map[string]model.Message, error) {
				return map[string]model.Message{testConvID: {
					ConversationID: testConvID, Seq: 5, Kind: model.KindText, Payload: "actual latest", SentAt: at,
				}}, nil
			},
			unreadCountsFn: func(context.Context, string, []string) (map[string]int64, error) {
				return map[string]int64{testConvID: 3}, nil
			},
		}
		s := convSvc(t, st, &fakeDir{})
		page, err := s.ListConversations(context.Background(), testSales, jwtx.RoleSales, "", 20)
		require.NoError(t, err)
		require.Len(t, page.Items, 1)
		row := page.Items[0]
		require.Equal(t, testConvID, row.ConversationID)
		require.Equal(t, testCustomer, row.PeerUserID)
		require.Equal(t, jwtx.RoleCustomer, row.PeerRole)
		require.Equal(t, "n-"+testCustomer, row.PeerName, "对方姓名经目录解析")
		require.NotNil(t, row.LastMessage)
		require.Equal(t, "actual latest", *row.LastMessage, "缓存不得覆盖真实消息")
		require.NotNil(t, row.LastMessageAt)
		require.True(t, row.LastMessageAt.Equal(at))
		require.Equal(t, int64(3), row.UnreadCount)
	})

	t.Run("ttl_cleared_conversation_still_listed", func(t *testing.T) {
		testutil.ObserverLogger(t)
		conv := twoPartyConv()
		st := &fakeStore{
			listConversationsFn: func(context.Context, string, string, int) ([]model.Conversation, string, error) {
				return []model.Conversation{*conv}, "", nil
			},
			latestMessagesFn: func(context.Context, []string) (map[string]model.Message, error) {
				return map[string]model.Message{}, nil
			},
			unreadCountsFn: func(context.Context, string, []string) (map[string]int64, error) {
				return map[string]int64{testConvID: 0}, nil
			},
		}
		s := convSvc(t, st, &fakeDir{})
		page, err := s.ListConversations(context.Background(), testSales, jwtx.RoleSales, "", 20)
		require.NoError(t, err)
		require.Len(t, page.Items, 1, "TTL 清空后会话仍返回")
		require.Nil(t, page.Items[0].LastMessage)
		require.Nil(t, page.Items[0].LastMessageAt)
		require.Equal(t, int64(0), page.Items[0].UnreadCount)
	})

	t.Run("directory_failure_returns_503", func(t *testing.T) {
		obs := testutil.ObserverLogger(t)
		conv := twoPartyConv()
		st := &fakeStore{
			listConversationsFn: func(context.Context, string, string, int) ([]model.Conversation, string, error) {
				return []model.Conversation{*conv}, "", nil
			},
		}
		s := convSvc(t, st, newDirWithCode(t, codes.Unknown))
		_, err := s.ListConversations(context.Background(), testSales, jwtx.RoleSales, "", 20)
		require.ErrorIs(t, err, apperr.ErrServiceUnavailable, "E7 的 N39 例外：不返回缺姓名的半成品列表")
		audits := auditBy(obs, "user_directory_fallback")
		require.Len(t, audits, 1, "fellBack=true 须先落兜底审计")
		require.Equal(t, testSales, fieldOf(audits[0], "user_id"), "由用户发起 → 取该用户 UUID")
		require.Equal(t, "-", fieldOf(audits[0], "resource"))
		require.Equal(t, "audit_failure", audits[0].Message)
	})

	t.Run("directory_registered_failure_no_fallback_audit", func(t *testing.T) {
		obs := testutil.ObserverLogger(t)
		conv := twoPartyConv()
		st := &fakeStore{
			listConversationsFn: func(context.Context, string, string, int) ([]model.Conversation, string, error) {
				return []model.Conversation{*conv}, "", nil
			},
		}
		s := convSvc(t, st, newDirWithCode(t, codes.Unavailable))
		_, err := s.ListConversations(context.Background(), testSales, jwtx.RoleSales, "", 20)
		require.ErrorIs(t, err, apperr.ErrServiceUnavailable)
		require.Empty(t, auditBy(obs, "user_directory_fallback"), "已登记码不落兜底审计")
	})

	t.Run("unread_uses_cross_conversation_aggregate", func(t *testing.T) {
		testutil.ObserverLogger(t)
		st := &fakeStore{conversationUnreadFn: func(context.Context, string) (int64, error) { return 42, nil }}
		s := convSvc(t, st, &fakeDir{})
		got, err := s.ConversationUnread(context.Background(), testSales)
		require.NoError(t, err)
		require.Equal(t, int64(42), got)
		require.Equal(t, 1, st.conversationUnreadN, "必须调跨会话聚合")
		require.Empty(t, st.unreadCountsCalls, "不得用当前页 UnreadCounts 代替")
	})

	t.Run("mark_read_error_codes", func(t *testing.T) {
		testutil.ObserverLogger(t)
		conv := twoPartyConv()
		cases := []struct {
			name    string
			st      *fakeStore
			userID  string
			seq     uint64
			wantErr error
		}{
			{"not_found", &fakeStore{}, testSales, 1, apperr.ErrNotFound},
			{"not_participant", &fakeStore{getConversationFn: func(context.Context, string) (*model.Conversation, error) { return conv, nil }},
				"outsider", 1, apperr.ErrForbidden},
			{"out_of_range", &fakeStore{getConversationFn: func(context.Context, string) (*model.Conversation, error) { return conv, nil }},
				testSales, 6, apperr.ErrInvalidParam},
			{"ok_at_upper_bound", &fakeStore{getConversationFn: func(context.Context, string) (*model.Conversation, error) { return conv, nil }},
				testSales, 5, nil},
			{"ok_zero", &fakeStore{getConversationFn: func(context.Context, string) (*model.Conversation, error) { return conv, nil }},
				testSales, 0, nil},
		}
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				s := convSvc(t, c.st, &fakeDir{})
				err := s.MarkConversationRead(context.Background(), c.userID, testConvID, c.seq)
				if c.wantErr == nil {
					require.NoError(t, err)
					require.Equal(t, []uint64{c.seq}, c.st.advanceReadSeqCalls)
					return
				}
				require.ErrorIs(t, err, c.wantErr)
				require.Empty(t, c.st.advanceReadSeqCalls, "越界 / 非参与者 / 不存在不得写任何 participant")
			})
		}
	})

	t.Run("history_participant_and_cursor", func(t *testing.T) {
		testutil.ObserverLogger(t)
		conv := twoPartyConv()
		rows := []model.Message{
			{ConversationID: testConvID, Seq: 1, Kind: model.KindText, Payload: "a"},
			{ConversationID: testConvID, Seq: 2, Kind: model.KindText, Payload: "b"},
			{ConversationID: testConvID, Seq: 3, Kind: model.KindText, Payload: "c"},
		}
		st := &fakeStore{
			getConversationFn:   func(context.Context, string) (*model.Conversation, error) { return conv, nil },
			listMessagesAfterFn: func(context.Context, string, uint64, int) ([]model.Message, error) { return rows, nil },
		}
		s := convSvc(t, st, &fakeDir{})
		page, err := s.ConversationHistory(context.Background(), testSales, testConvID, "", 2)
		require.NoError(t, err)
		require.Len(t, page.Items, 2, "limit+1 判据后截断")
		require.Equal(t, "2", page.NextCursor, "cursor = 上一页末条 seq")

		_, err = s.ConversationHistory(context.Background(), "outsider", testConvID, "", 2)
		require.ErrorIs(t, err, apperr.ErrForbidden)
		_, err = s.ConversationHistory(context.Background(), testSales, testConvID, "not-a-seq", 2)
		require.ErrorIs(t, err, apperr.ErrInvalidParam)
	})
}

// TestConversationAndInbox_Inbox — N32 / N33 / N36：type 与时间筛选校验、
// 响应字段白名单、单条已读不存在 → 404。
func TestConversationAndInbox_Inbox(t *testing.T) {
	t.Run("filter_validation", func(t *testing.T) {
		testutil.ObserverLogger(t)
		s := convSvc(t, &fakeStore{}, &fakeDir{})
		cases := []struct {
			name string
			q    InboxQuery
		}{
			{"type_not_in_matrix", InboxQuery{Type: "#99"}},
			{"type_no_hash", InboxQuery{Type: "4"}},
			{"type_foo", InboxQuery{Type: "foo"}},
			{"type_gap_number_reused", InboxQuery{Type: "#2"}},
			{"from_not_rfc3339", InboxQuery{CreatedFrom: "26-11-2026"}},
			{"to_not_rfc3339", InboxQuery{CreatedTo: "yesterday"}},
			{"from_after_to", InboxQuery{CreatedFrom: "2026-11-27T00:00:00Z", CreatedTo: "2026-11-26T00:00:00Z"}},
		}
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				_, err := s.ListInbox(context.Background(), "u", c.q)
				require.ErrorIs(t, err, apperr.ErrInvalidParam)
			})
		}
		for _, typ := range []string{model.NtfOnlineInquiry, model.NtfDepositPaid, model.NtfBLGenerated, model.NtfSourcingCancelled} {
			_, err := s.ListInbox(context.Background(), "u", InboxQuery{Type: typ})
			require.NoError(t, err, "矩阵内编号 %s 须放行", typ)
		}
		_, err := s.ListInbox(context.Background(), "u", InboxQuery{
			CreatedFrom: "2026-11-26T00:00:00Z", CreatedTo: "2026-11-26T00:00:00Z",
		})
		require.NoError(t, err, "from == to 合法")
	})

	t.Run("row_field_whitelist", func(t *testing.T) {
		testutil.ObserverLogger(t)
		refID := "ord-1"
		lang := "en"
		st := &fakeStore{
			listNotificationsFn: func(context.Context, string, store.NotificationFilter, string, int) ([]model.Notification, string, error) {
				return []model.Notification{{
					ID: bson.NewObjectID(), UserID: "u", Type: model.NtfShipped,
					Title: "t", Body: "b", Read: true, EventID: "e", TargetUserID: "u",
					RefType: model.RefTypeOrder, RefID: &refID, Language: &lang,
					EmailStatus: model.EmailSent, CreatedAt: time.UnixMilli(1764115200000).UTC(),
				}}, "next-cursor", nil
			},
		}
		s := convSvc(t, st, &fakeDir{})
		page, err := s.ListInbox(context.Background(), "u", InboxQuery{})
		require.NoError(t, err)
		require.Len(t, page.Items, 1)
		require.Equal(t, "next-cursor", page.NextCursor)
		row := page.Items[0]
		require.Equal(t, model.NtfShipped, row.Type)
		require.True(t, row.Read)
		require.Equal(t, &refID, row.RefID)
		// 内部字段不得出现在响应行结构里（编译期即由 InboxRow 字段集保证）。
		require.NotEmpty(t, row.ID)
	})

	t.Run("mark_read_not_found", func(t *testing.T) {
		testutil.ObserverLogger(t)
		st := &fakeStore{markReadFn: func(context.Context, string, string) (bool, error) { return false, nil }}
		s := convSvc(t, st, &fakeDir{})
		err := s.MarkInboxRead(context.Background(), "u", "674a1b2c3d4e5f60718293a4")
		require.ErrorIs(t, err, apperr.ErrNotFound, "不存在 / 非本人 → 404 防枚举")
	})

	t.Run("unread_and_mark_all", func(t *testing.T) {
		testutil.ObserverLogger(t)
		st := &fakeStore{
			unreadNotifications: 5,
			markAllReadFn:       func(context.Context, string) (int64, error) { return 5, nil },
		}
		s := convSvc(t, st, &fakeDir{})
		got, err := s.UnreadInbox(context.Background(), "u")
		require.NoError(t, err)
		require.Equal(t, int64(5), got)
		n, err := s.MarkAllInboxRead(context.Background(), "u")
		require.NoError(t, err)
		require.Equal(t, int64(5), n)
	})
}

// TestConversationAndInbox_DirectoryContactBatching — N39：对方姓名每页一次目录调用。
func TestConversationAndInbox_DirectoryContactBatching(t *testing.T) {
	testutil.ObserverLogger(t)
	convs := []model.Conversation{*twoPartyConv()}
	var contactCalls int
	dir := &fakeDir{contactFn: func(_ context.Context, ids []string) ([]client.Contact, error) {
		contactCalls++
		require.Len(t, ids, 1, "当页参与者去重后一次解析")
		return []client.Contact{{UserID: ids[0], Name: "peer"}}, nil
	}}
	st := &fakeStore{
		listConversationsFn: func(context.Context, string, string, int) ([]model.Conversation, string, error) {
			return convs, "", nil
		},
	}
	s := convSvc(t, st, dir)
	_, err := s.ListConversations(context.Background(), testSales, jwtx.RoleSales, "", 20)
	require.NoError(t, err)
	require.Equal(t, 1, contactCalls, "每页一次，不得逐行调用")
}
