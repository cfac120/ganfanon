package service

import (
	"context"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.uber.org/zap/zapcore"
	"google.golang.org/grpc/codes"

	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/client"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/model"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/store"
)

// TestEventRoutes — N12 / N13 / N14 / N15 / N23：18 条 Kafka 通知的路由矩阵逐项锁定
// （编号非连续、缺号不复用；通道集与 ref_type 取键、email_status 初值）。
// #1 为 WS 直传不经 Kafka，故不在 routes 内。
func TestEventRoutes(t *testing.T) {
	cases := []struct {
		event   string
		typ     string
		chans   chanSet
		refType string
	}{
		{"order.deposit.paid", model.NtfDepositPaid, chanInbox, model.RefTypeOrder},
		{"contract.signed", model.NtfContractSigned, chanInbox, model.RefTypeOrder},
		{"sourcing.published", model.NtfSourcingPublished, chanInbox | chanEmail, model.RefTypeSourcing},
		{"sourcing.quote.deadline", model.NtfQuoteDeadline, chanInbox | chanWS, model.RefTypeSourcing},
		{"sourcing.supplier.selected", model.NtfSupplierSelected, chanInbox | chanWS, model.RefTypeSourcing},
		{"order.production.started", model.NtfProductionStarted, chanInbox, model.RefTypeOrder},
		{"order.progress.updated", model.NtfProgressUpdated, chanInbox, model.RefTypeOrder},
		{"order.qc.recorded", model.NtfQCRecorded, chanInbox, model.RefTypeOrder},
		{"order.bl.generated", model.NtfBLGenerated, chanInbox | chanEmail, model.RefTypeOrder},
		{"order.shipped", model.NtfShipped, chanInbox | chanEmail, model.RefTypeOrder},
		{"order.completed", model.NtfCompleted, chanInbox, model.RefTypeOrder},
		{"sourcing.review.started", model.NtfReviewStarted, chanInbox | chanWS, model.RefTypeSourcing},
		{"coupon.expiring", model.NtfCouponExpiring, chanInbox | chanEmail, model.RefTypeCouponInstance},
		{"coupon.issued", model.NtfCouponIssued, chanInbox | chanEmail, model.RefTypeCouponInstance},
		{"order.cancelled.notified", model.NtfOrderCancelled, chanInbox | chanEmail, model.RefTypeOrder},
		{"user.supplier_registration.submitted", model.NtfSupplierRegistrationSubmitted, chanInbox, model.RefTypeSupplier},
		{"user.supplier_review.completed", model.NtfSupplierReviewCompleted, chanInbox, model.RefTypeSupplier},
		{"sourcing.cancelled", model.NtfSourcingCancelled, chanInbox | chanWS, model.RefTypeSourcing},
	}
	require.Len(t, routes, 18, "恰 18 条 Kafka 通知（#1 不经 Kafka）")
	require.Len(t, cases, 18)

	wsCount, emailCount, inboxOnly := 0, 0, 0
	for _, c := range cases {
		t.Run(c.event, func(t *testing.T) {
			r, ok := routes[c.event]
			require.True(t, ok, "事件必须在路由表内")
			require.Equal(t, c.typ, r.Type, "通知编号")
			require.Equal(t, c.chans, r.Channels, "通道集")
			require.Equal(t, c.refType, r.RefType, "ref_type 取键")
			require.True(t, r.Channels.has(chanInbox), "除 #1 外全部 inbox 先行（N22）")

			// email_status 初值：邮件 6 条 pending、其余 none（N32）。
			wantEmail := model.EmailNone
			if r.Channels.has(chanEmail) {
				wantEmail = model.EmailPending
				emailCount++
			}
			require.Equal(t, wantEmail, initialEmailStatus(r))
			if r.Channels.has(chanWS) {
				wsCount++
				require.False(t, r.Channels.has(chanEmail), "WS 与邮件通道互斥（N13 / N14）")
			}
			if r.Channels == chanInbox {
				inboxOnly++
			}
		})
	}
	require.Equal(t, 4, wsCount, "N13：inbox + WS 恰 4 条")
	require.Equal(t, 6, emailCount, "N14：inbox + 邮件恰 6 条")
	require.Equal(t, 8, inboxOnly, "N15：仅 inbox 恰 8 条")
}

// TestEventRoutes_WSOnlyFour — N23 收窄判据：WS 帧只服务 #8 / #10 / #22 / #33，
// #31 / #32 不得升级为 WS 或邮件通道。
func TestEventRoutes_WSOnlyFour(t *testing.T) {
	want := map[string]bool{
		model.NtfQuoteDeadline: true, model.NtfSupplierSelected: true,
		model.NtfReviewStarted: true, model.NtfSourcingCancelled: true,
	}
	got := map[string]bool{}
	for _, r := range routes {
		if r.Channels.has(chanWS) {
			got[r.Type] = true
		}
	}
	require.Equal(t, want, got)
	require.False(t, routes["user.supplier_registration.submitted"].Channels.has(chanWS))
	require.False(t, routes["user.supplier_review.completed"].Channels.has(chanWS))
	require.False(t, routes["user.supplier_registration.submitted"].Channels.has(chanEmail))
	require.False(t, routes["user.supplier_review.completed"].Channels.has(chanEmail))
}

// TestEventRoutes_NoPaymentEvents — N41 / PAY13：不订阅 payment-events，
// 路由表不得含支付类事件；user-events 只有 #31 / #32。
func TestEventRoutes_NoPaymentEvents(t *testing.T) {
	for name := range routes {
		require.NotContains(t, name, "payment.", "不得路由支付事件")
	}
	require.NotContains(t, routes, "user.name.changed")
	require.NotContains(t, routes, "user.supplier.changed")
	require.NotContains(t, routes, "user.supplier_tag.changed")
}

// ---- N22 幂等命中分支矩阵 ----

// TestNotifyIdempotentMatrix — N22 权威口径：插入撞 {event_id,target_user_id} 唯一索引
// 即判「已写过」，必须逐通道处置、不得整条提前 return。
// 邮件按既有行 email_status（sent 不重发 / pending 续发）；WS 不重推；仅 inbox 无后续动作。
func TestNotifyIdempotentMatrix(t *testing.T) {
	const eventID, target = "ev-1", "u-1"
	cases := []struct {
		name         string
		event        string
		dup          bool
		storedStatus string
		wantMail     int
		wantSetEmail int
		wantPush     int
	}{
		// 邮件通道（#17）：首次写入 → 发信并置 sent
		{"email_first_write", "order.shipped", false, "", 1, 1, 0},
		// 幂等命中：sent 不重发（否则重放成功后再次重放会重复发信）
		{"email_dup_sent", "order.shipped", true, model.EmailSent, 0, 0, 0},
		// 幂等命中：pending 续发（死信人工重放必经此分支，整条 return 会死信循环）
		{"email_dup_pending", "order.shipped", true, model.EmailPending, 1, 1, 0},
		// 幂等命中：none 属异常态（邮件通道不该为 none），按「非 sent 即续发」兜底
		{"email_dup_none", "order.shipped", true, model.EmailNone, 1, 1, 0},
		// WS 通道（#8）：首次推 notification + unread_count 两帧
		{"ws_first_write", "sourcing.quote.deadline", false, "", 0, 0, 2},
		// WS 幂等命中：不重推（notification 不在补投范围，由 N25 轮询兜底）
		{"ws_dup", "sourcing.quote.deadline", true, model.EmailNone, 0, 0, 0},
		// 仅 inbox（#4）：无后续动作
		{"inbox_first_write", "order.deposit.paid", false, "", 0, 0, 0},
		{"inbox_dup", "order.deposit.paid", true, model.EmailNone, 0, 0, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			obs := testutil.ObserverLogger(t)
			r := routes[c.event]
			existing := model.Notification{
				ID: bson.NewObjectID(), UserID: target, Type: r.Type, EventID: eventID,
				TargetUserID: target, RefType: r.RefType, EmailStatus: c.storedStatus,
				CreatedAt: time.UnixMilli(1764115200000).UTC(),
			}
			st := &fakeStore{
				insertNotificationFn: func(context.Context, *model.Notification) (bool, error) { return c.dup, nil },
			}
			if c.dup {
				st.notifications = []model.Notification{existing}
			}
			mailer, pusher := &fakeMailer{}, &fakePusher{}
			svc := New(Deps{
				Store: st, Dir: &fakeDir{}, Mailer: mailer, Pusher: pusher,
				Metrics: NewMetrics(prometheus.NewRegistry()),
				Now:     func() time.Time { return time.UnixMilli(1764115200000).UTC() },
			})
			ev := notifyEvent(c.event, eventID, []string{target}, map[string]any{
				"order_id": "ord-1", "sourcing_id": "src-1",
			})
			degraded, err := svc.HandleEvent(context.Background(), ev)
			require.NoError(t, err)
			require.False(t, degraded)

			require.Equal(t, c.wantMail, mailer.count(), "mailer 调用次数")
			inserted, setEmail, _, _ := st.snapshot()
			require.Len(t, setEmail, c.wantSetEmail, "SetEmailStatus 次数")
			require.Len(t, pusher.snapshot(), c.wantPush, "Pusher 调用次数")
			require.Len(t, inserted, 1, "inbox 先行：逐人写一行（N22）")
			require.Equal(t, initialEmailStatus(r), inserted[0].EmailStatus, "email_status 初值")
			require.Equal(t, target, inserted[0].TargetUserID)
			require.Equal(t, eventID, inserted[0].EventID)

			// inbox 通道审计恒有一条（成功），user_id 恒 "-"（Kafka 链路无发起人）。
			inboxAudits := auditBy(obs, "notify_deliver")
			require.NotEmpty(t, inboxAudits)
			for _, a := range inboxAudits {
				require.Equal(t, "-", fieldOf(a, "user_id"), "Kafka 链路审计 user_id 恒 -")
				require.Equal(t, "notify:"+eventID, fieldOf(a, "resource"))
			}
			var sawInbox bool
			for _, a := range inboxAudits {
				if fieldOf(a, "channel") == "inbox" {
					sawInbox = true
					require.Equal(t, "success", fieldOf(a, "result"))
					require.Equal(t, r.Type, fieldOf(a, "type"))
					require.Equal(t, target, fieldOf(a, "target_user_id"))
				}
			}
			require.True(t, sawInbox, "inbox 通道必须落审计")
		})
	}
}

// TestNotifyIdempotentMatrix_Frames — N44 / N6：WS 帧字段与目标、unread_count 与端点同值。
func TestNotifyIdempotentMatrix_Frames(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	const eventID, target = "ev-2", "u-9"
	st := &fakeStore{unreadNotifications: 7}
	pusher := &fakePusher{}
	svc := New(Deps{
		Store: st, Dir: &fakeDir{}, Mailer: &fakeMailer{}, Pusher: pusher,
		Metrics: NewMetrics(prometheus.NewRegistry()), Now: time.Now,
	})
	ev := notifyEvent("sourcing.quote.deadline", eventID, []string{target}, map[string]any{"sourcing_id": "src-9"})
	_, err := svc.HandleEvent(context.Background(), ev)
	require.NoError(t, err)

	calls := pusher.snapshot()
	require.Len(t, calls, 2)
	require.Equal(t, FrameNotification, calls[0].frame.FrameType)
	require.Equal(t, []string{target}, calls[0].targets, "目标恰为解析后的 target_user_ids")
	nf, ok := calls[0].frame.Payload.(NotificationFrame)
	require.True(t, ok, "notification payload 类型")
	require.Equal(t, model.NtfQuoteDeadline, nf.Type)
	require.Equal(t, model.RefTypeSourcing, nf.RefType)
	require.NotNil(t, nf.RefID)
	require.Equal(t, "src-9", *nf.RefID)
	require.NotEmpty(t, nf.Title)
	require.NotEmpty(t, nf.Body)
	require.LessOrEqual(t, len([]rune(nf.Body)), model.MaxSummaryRunes)

	require.Equal(t, FrameUnreadCount, calls[1].frame.FrameType)
	uf, ok := calls[1].frame.Payload.(UnreadCountFrame)
	require.True(t, ok)
	require.Equal(t, int64(7), uf.UnreadCount, "与 CountUnreadNotifications 同值")

	require.NotEmpty(t, auditBy(obs, "notify_deliver"))
}

// TestNotifyIdempotentMatrix_MultiTarget — 写扩散：多收件人各一行；
// unread_count 是本人 inbox 未读总数，必须逐人取自己的值（不得共用一个数）。
func TestNotifyIdempotentMatrix_MultiTarget(t *testing.T) {
	testutil.ObserverLogger(t)
	st := &fakeStore{unreadNotificationsByUser: map[string]int64{"a": 3, "b": 5}}
	pusher := &fakePusher{}
	svc := New(Deps{
		Store: st, Dir: &fakeDir{}, Mailer: &fakeMailer{}, Pusher: pusher,
		Metrics: NewMetrics(prometheus.NewRegistry()), Now: time.Now,
	})
	ev := notifyEvent("sourcing.supplier.selected", "ev-3", []string{"a", "b"}, map[string]any{"sourcing_id": "s"})
	_, err := svc.HandleEvent(context.Background(), ev)
	require.NoError(t, err)
	inserted, _, _, _ := st.snapshot()
	require.Len(t, inserted, 2, "逐人写一行")
	calls := pusher.snapshot()
	require.Len(t, calls, 3, "notification 批量一帧 + 每人一帧 unread_count")
	require.Equal(t, []string{"a", "b"}, calls[0].targets)
	require.Equal(t, []string{"a"}, calls[1].targets)
	require.Equal(t, []string{"b"}, calls[2].targets)
	require.Equal(t, UnreadCountFrame{UnreadCount: 3}, calls[1].frame.Payload)
	require.Equal(t, UnreadCountFrame{UnreadCount: 5}, calls[2].frame.Payload)
	require.Equal(t, 1, st.unreadNotificationBatchCall, "多收件人只聚合查询一次未读数")
}

// TestNotifyIdempotentMatrix_EmptyTargets — N21：解析结果为空 → WARN 不报错、不阻塞。
func TestNotifyIdempotentMatrix_EmptyTargets(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	st := &fakeStore{}
	svc := New(Deps{
		Store: st, Dir: &fakeDir{}, Mailer: &fakeMailer{}, Pusher: &fakePusher{},
		Metrics: NewMetrics(prometheus.NewRegistry()), Now: time.Now,
	})
	_, err := svc.HandleEvent(context.Background(), notifyEvent("order.deposit.paid", "ev-4", nil, nil))
	require.NoError(t, err, "空目标不得报错")
	inserted, _, _, _ := st.snapshot()
	require.Empty(t, inserted)
	require.NotEmpty(t, obs.FilterLevelExact(zapcore.WarnLevel).All(), "须记 WARN")
}

// TestNotifyIdempotentMatrix_UnknownEvent — 路由表外的事件不得静默成功。
func TestNotifyIdempotentMatrix_UnknownEvent(t *testing.T) {
	testutil.ObserverLogger(t)
	svc := New(Deps{
		Store: &fakeStore{}, Dir: &fakeDir{}, Mailer: &fakeMailer{}, Pusher: &fakePusher{},
		Metrics: NewMetrics(prometheus.NewRegistry()), Now: time.Now,
	})
	_, err := svc.HandleEvent(context.Background(), notifyEvent("payment.succeeded", "ev-5", []string{"u"}, nil))
	require.Error(t, err)
}

// TestNotifyIdempotentMatrix_DirectoryFallback — N21 / N38 / E11：目录解析失败按通道分流。
// 邮件 6 条 → 返回 error 进 OB7 重试（不得静默跳过）；WS / 仅 inbox 12 条 → WARN 继续、
// language 置 NULL、inbox 与 WS 照常、事件处理成功（不写消费死信）。
func TestNotifyIdempotentMatrix_DirectoryFallback(t *testing.T) {
	cases := []struct {
		name      string
		event     string
		dirCode   codes.Code
		wantErr   bool
		wantAudit bool
		wantPush  bool
	}{
		{"email_fallback", "order.shipped", codes.Unknown, true, true, false},
		{"email_registered", "order.shipped", codes.Unavailable, true, true, false},
		{"ws_fallback", "sourcing.quote.deadline", codes.Unknown, false, true, true},
		{"ws_registered", "sourcing.quote.deadline", codes.Unavailable, false, false, true},
		{"inbox_fallback", "order.deposit.paid", codes.Unknown, false, true, false},
		{"inbox_registered", "order.deposit.paid", codes.Unavailable, false, false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			obs := testutil.ObserverLogger(t)
			st := &fakeStore{}
			pusher := &fakePusher{}
			mailer := &fakeMailer{}
			dir := newDirWithCode(t, c.dirCode)
			svc := New(Deps{
				Store: st, Dir: dir, Mailer: mailer, Pusher: pusher,
				Metrics: NewMetrics(prometheus.NewRegistry()), Now: time.Now,
			})
			ev := notifyEvent(c.event, "ev-6", []string{"u-1"}, map[string]any{"order_id": "o", "sourcing_id": "s"})
			_, err := svc.HandleEvent(context.Background(), ev)
			if c.wantErr {
				require.Error(t, err, "邮件类目录失败须进 OB7 重试")
			} else {
				require.NoError(t, err, "无邮件通道不得因目录失败阻断")
			}
			// inbox 已写入（inbox 先行，推送失败不影响可达性）。
			inserted, _, _, _ := st.snapshot()
			require.Len(t, inserted, 1)
			require.Nil(t, inserted[0].Language, "未解析到语言 → NULL")
			require.Equal(t, c.wantPush, len(pusher.snapshot()) > 0)
			require.Zero(t, mailer.count())

			failed := auditBy(obs, "notify_deliver")
			var sawFailed bool
			for _, a := range failed {
				if fieldOf(a, "result") == "failed" {
					sawFailed = true
					require.Equal(t, "-", fieldOf(a, "user_id"))
					require.Equal(t, "audit_failure", a.Message, "失败审计不得以 Info 级代替")
				}
			}
			require.Equal(t, c.wantAudit, sawFailed, "邮件目录失败均审计；其余通道仅 fellBack=true 审计")
		})
	}
}

// TestNotifyIdempotentMatrix_MissingEmail — N32：目录未命中的收件人无邮箱可发 →
// WARN 后置 email_status=sent、不重试（不得让事件进死信循环）。
func TestNotifyIdempotentMatrix_MissingEmail(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	st := &fakeStore{}
	mailer := &fakeMailer{}
	dir := &fakeDir{contactFn: func(context.Context, []string) ([]client.Contact, error) {
		return []client.Contact{{UserID: "u-1", Email: "", Name: "n", Language: "en"}}, nil
	}}
	svc := New(Deps{
		Store: st, Dir: dir, Mailer: mailer, Pusher: &fakePusher{},
		Metrics: NewMetrics(prometheus.NewRegistry()), Now: time.Now,
	})
	_, err := svc.HandleEvent(context.Background(), notifyEvent("order.shipped", "ev-7", []string{"u-1"}, map[string]any{"order_id": "o"}))
	require.NoError(t, err)
	require.Zero(t, mailer.count(), "无邮箱不得发信")
	_, setEmail, _, _ := st.snapshot()
	require.Contains(t, setEmail, "u-1/ev-7/sent", "无邮箱 → 置 sent 不重试")
	require.NotEmpty(t, obs.FilterLevelExact(zapcore.WarnLevel).All())
}

func TestNotifyIdempotentMatrix_MissingEmailStatusFailure(t *testing.T) {
	testutil.ObserverLogger(t)
	st := &emailStatusErrorStore{err: errBoom}
	mailer := &fakeMailer{}
	dir := &fakeDir{contactFn: func(context.Context, []string) ([]client.Contact, error) {
		return []client.Contact{{UserID: "u-1", Email: "", Name: "n", Language: "en"}}, nil
	}}
	svc := New(Deps{
		Store: st, Dir: dir, Mailer: mailer, Pusher: &fakePusher{},
		Metrics: NewMetrics(prometheus.NewRegistry()), Now: time.Now,
	})
	_, err := svc.HandleEvent(context.Background(), notifyEvent("order.shipped", "ev-8", []string{"u-1"}, map[string]any{"order_id": "o"}))
	require.ErrorIs(t, err, errBoom, "无邮箱状态未落库不得提交成功")
	require.Zero(t, mailer.count())
}

// languageCallsOf 返回替身记录的语言回填（持锁拷贝）。
func languageCallsOf(st *fakeStore) []*string {
	st.mu.Lock()
	defer st.mu.Unlock()
	return append([]*string(nil), st.languageCalls...)
}

// TestNotify_LanguageBackfilledInOneBatch — 语言回填逐人一次 UpdateOne 是 N 次 Mongo 往返：同一事件的
// 回填合并为一次批量写入，且只针对本次新写入的收件人（dup 行保留既有值）。
func TestNotify_LanguageBackfilledInOneBatch(t *testing.T) {
	testutil.ObserverLogger(t)
	st := &fakeStore{}
	svc := New(Deps{
		Store: st, Dir: &fakeDir{}, Mailer: &fakeMailer{}, Pusher: &fakePusher{},
		Metrics: NewMetrics(prometheus.NewRegistry()), Now: time.Now,
	})
	ev := notifyEvent("order.shipped", "ev-lang", []string{"a", "b", "c"}, map[string]any{"order_id": "o"})
	_, err := svc.HandleEvent(context.Background(), ev)
	require.NoError(t, err)
	st.mu.Lock()
	calls := st.setLanguagesCalls
	st.mu.Unlock()
	langs := languageCallsOf(st)
	require.Equal(t, 1, calls, "一次批量写入")
	require.Len(t, langs, 3)
	for _, lang := range langs {
		require.NotNil(t, lang)
		require.Equal(t, "en", *lang)
	}

	// 重试（幂等命中）：dup 行不再回填。
	_, err = svc.HandleEvent(context.Background(), ev)
	require.NoError(t, err)
	st.mu.Lock()
	calls = st.setLanguagesCalls
	st.mu.Unlock()
	require.Equal(t, 1, calls, "dup 行保留既有 language，不再回填")
}

// TestNotify_LanguageBackfillFailureOnlyWarns — language 仅随 inbox 行留存备查（N43）：
// 回填失败只 WARN，邮件投递与事件成败不受影响。
func TestNotify_LanguageBackfillFailureOnlyWarns(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	st := &fakeStore{setLanguagesFn: func(context.Context, []store.LanguageUpdate) error { return errBoom }}
	mailer := &fakeMailer{}
	svc := New(Deps{
		Store: st, Dir: &fakeDir{}, Mailer: mailer, Pusher: &fakePusher{},
		Metrics: NewMetrics(prometheus.NewRegistry()), Now: time.Now,
	})
	_, err := svc.HandleEvent(context.Background(),
		notifyEvent("order.shipped", "ev-lang-fail", []string{"a"}, map[string]any{"order_id": "o"}))
	require.NoError(t, err)
	require.Equal(t, 1, mailer.count(), "回填失败不影响投递")
	var warned bool
	for _, e := range obs.FilterLevelExact(zapcore.WarnLevel).All() {
		if e.Message == "notify: backfill language failed" {
			warned = true
		}
	}
	require.True(t, warned, "回填失败须告警")
}

// TestNotify_InboxWriteFailureAuditsAllTargets — 批量写入失败（非重复键）：逐人落 inbox failed 审计并返回
// error 交 OB7 重试；不推送、不发邮件。
func TestNotify_InboxWriteFailureAuditsAllTargets(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	st := &fakeStore{insertNotificationFn: func(context.Context, *model.Notification) (bool, error) { return false, errBoom }}
	mailer, pusher := &fakeMailer{}, &fakePusher{}
	svc := New(Deps{
		Store: st, Dir: &fakeDir{}, Mailer: mailer, Pusher: pusher,
		Metrics: NewMetrics(prometheus.NewRegistry()), Now: time.Now,
	})
	_, err := svc.HandleEvent(context.Background(),
		notifyEvent("order.shipped", "ev-inbox-fail", []string{"a", "b"}, map[string]any{"order_id": "o"}))
	require.ErrorIs(t, err, errBoom)
	require.Zero(t, mailer.count())
	require.Empty(t, pusher.snapshot())

	var failed, succeeded int
	for _, a := range auditBy(obs, "notify_deliver") {
		if fieldOf(a, "channel") != "inbox" {
			continue
		}
		if fieldOf(a, "result") == "failed" {
			failed++
		} else {
			succeeded++
		}
	}
	require.Equal(t, 2, failed, "逐人落 inbox failed 审计")
	require.Zero(t, succeeded)
}

func TestNotify_UnreadBatchFailureKeepsNotificationDelivery(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	st := &fakeStore{unreadNotificationsBatchFn: func(context.Context, []string) (map[string]int64, error) {
		return nil, errBoom
	}}
	pusher := &fakePusher{}
	svc := New(Deps{
		Store: st, Dir: &fakeDir{}, Mailer: &fakeMailer{}, Pusher: pusher,
		Metrics: NewMetrics(prometheus.NewRegistry()), Now: time.Now,
	})

	_, err := svc.HandleEvent(context.Background(), notifyEvent(
		"sourcing.quote.deadline", "ev-unread-batch", []string{"a", "b"}, map[string]any{"sourcing_id": "s"}))
	require.NoError(t, err)
	calls := pusher.snapshot()
	require.Len(t, calls, 1, "计数失败不阻断已成功的 notification 帧")
	require.Equal(t, FrameNotification, calls[0].frame.FrameType)
	require.Equal(t, 1, st.unreadNotificationBatchCall)
	require.NotEmpty(t, obs.FilterMessage("notify: batch count unread for frames failed").All())
}
