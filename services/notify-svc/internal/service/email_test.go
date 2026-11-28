package service

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/prometheus/client_golang/prometheus"
	promtest "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest/observer"

	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/client"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/model"
)

// blTestNow 是注入的固定时钟（过期判定不得依赖真实时钟）。
var blTestNow = time.UnixMilli(1764115200000).UTC()

const emailTestSignQuery = "X-Amz-Signature=supersecret-token"

type emailDeliveryCase struct {
	name           string
	replay         bool
	expired        bool
	status         int
	wantDegraded   bool
	wantErr        bool
	wantReason     string
	wantMail       int
	wantAttachment bool
	wantHits       int64
	wantEmailState string
}

type emailDeliveryObservation struct {
	obs         *observer.ObservedLogs
	metrics     *Metrics
	err         error
	downloadURL string
	serverURL   string
}

// TestEmailDelivery — N19 / N20：#16 附件三态 + 重放降级。
// 过期判定用 Deps.Now；**两个过期分支都不得调用 FetchAttachment**（用本地服务器命中数证明）。
// 全部分支的日志与审计条目均不得含下载 URL 及其查询串。
func TestEmailDelivery(t *testing.T) {
	cases := []emailDeliveryCase{
		{name: "valid_url_success", status: http.StatusOK, wantMail: 1, wantAttachment: true, wantHits: 1, wantEmailState: model.EmailSent},
		{name: "expired_first_consume", expired: true, status: http.StatusOK, wantErr: true, wantReason: ReasonURLExpired, wantMail: 0, wantAttachment: false, wantHits: 0, wantEmailState: model.EmailPending},
		{name: "expired_replay_degrades", replay: true, expired: true, status: http.StatusOK, wantDegraded: true, wantMail: 1, wantAttachment: false, wantHits: 0, wantEmailState: model.EmailSent},
		{name: "download_failed", status: http.StatusForbidden, wantErr: true, wantReason: ReasonDownloadFailed, wantMail: 0, wantAttachment: false, wantHits: 1, wantEmailState: model.EmailPending},
		// 非过期失败即使重放也不降级（只有 url_expires_at 已过才允许无附件发送）
		{name: "download_failed_replay", replay: true, status: http.StatusForbidden, wantErr: true, wantReason: ReasonDownloadFailed, wantMail: 0, wantAttachment: false, wantHits: 1, wantEmailState: model.EmailPending},
	}
	for _, c := range cases {
		testEmailDeliveryCase(t, c)
	}
}

func testEmailDeliveryCase(t *testing.T, c emailDeliveryCase) {
	t.Run(c.name, func(t *testing.T) {
		obs := testutil.ObserverLogger(t)
		var hits atomic.Int64
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			w.WriteHeader(c.status)
			if c.status == http.StatusOK {
				_, _ = w.Write([]byte("%PDF-1.4 bl"))
			}
		}))
		defer srv.Close()
		downloadURL := srv.URL + "/bl.pdf?" + emailTestSignQuery

		expires := blTestNow.Add(time.Hour)
		if c.expired {
			expires = blTestNow.Add(-time.Hour)
		}
		st := &fakeStore{}
		mailer := &fakeMailer{}
		reg := prometheus.NewRegistry()
		m := NewMetrics(reg)
		svc := New(Deps{
			Store: st, Dir: &fakeDir{}, Mailer: mailer, Pusher: &fakePusher{},
			Metrics: m, Now: func() time.Time { return blTestNow },
		}).(*service)

		n := &model.Notification{
			UserID: "u-1", Type: model.NtfBLGenerated, EventID: "ev-bl",
			Title: "Bill of lading generated", Body: "The bill of lading is attached. " + blRedownloadHint,
			EmailStatus: model.EmailPending,
		}
		p := commonPayload{OrderID: "ord-1", BLDownloadURL: downloadURL, URLExpiresAt: expires.Format(time.RFC3339Nano)}
		ev := Event{ID: "ev-bl", Type: "order.bl.generated", Replay: c.replay}

		contacts := map[string]client.Contact{"u-1": {UserID: "u-1", Email: "u@example.com"}}
		degraded, err := svc.deliverEmails(context.Background(), ev, p, []recipient{{n: n, emailStatus: model.EmailPending}}, contacts)
		require.Equal(t, c.wantDegraded, degraded, "degraded")
		if c.wantErr {
			require.Error(t, err)
		} else {
			require.NoError(t, err)
		}
		require.Equal(t, c.wantMail, mailer.count(), "mailer 调用次数")
		require.Equal(t, c.wantHits, hits.Load(), "附件下载命中数（过期分支不得下载）")

		if c.wantMail > 0 {
			mail := mailer.last()
			require.Equal(t, c.wantAttachment, mail.Attachment != nil, "附件有无")
			require.Equal(t, "u@example.com", mail.To)
			require.Contains(t, mail.Body, blRedownloadHint, "#16 邮件正文须附重新获取指引")
			if c.wantDegraded {
				// N20 降级：无附件的邮件不得声称"已附提单"，只保留指引。
				require.Equal(t, blDegradedBody, mail.Body, "降级邮件用无附件措辞的正文")
				require.NotContains(t, mail.Body, "is attached")
			} else {
				require.Equal(t, n.Body, mail.Body, "非降级：邮件正文与 inbox 正文同款")
			}
		}
		_, setEmail, _, _ := st.snapshot()
		if c.wantEmailState == model.EmailSent {
			require.Contains(t, setEmail, "u-1/ev-bl/sent")
		} else {
			require.Empty(t, setEmail, "失败须保留 pending 交 OB7 重试")
		}

		assertEmailDeliveryObservation(t, c, emailDeliveryObservation{
			obs: obs, metrics: m, err: err, downloadURL: downloadURL, serverURL: srv.URL,
		})
	})
}

func assertEmailDeliveryObservation(t *testing.T, c emailDeliveryCase, o emailDeliveryObservation) {
	obs, m, err := o.obs, o.metrics, o.err
	if c.wantReason != "" {
		require.Equal(t, float64(1), promtest.ToFloat64(m.EmailAttachmentFailed.WithLabelValues(c.wantReason)))
		audits := auditBy(obs, "email_attachment_failed")
		require.Len(t, audits, 1)
		require.Equal(t, c.wantReason, fieldOf(audits[0], "result"))
		require.Equal(t, "order:ord-1", fieldOf(audits[0], "resource"))
		require.Equal(t, "ev-bl", fieldOf(audits[0], "event_id"))
		require.Equal(t, "-", fieldOf(audits[0], "user_id"))
		require.Equal(t, "audit_failure", audits[0].Message)
	} else {
		require.Equal(t, float64(0), promtest.ToFloat64(m.EmailAttachmentFailed.WithLabelValues(ReasonURLExpired)))
		require.Equal(t, float64(0), promtest.ToFloat64(m.EmailAttachmentFailed.WithLabelValues(ReasonDownloadFailed)))
	}

	// N19：全部日志与审计条目不得含下载 URL / 主机 / 路径 / 签名查询串。
	for _, e := range obs.All() {
		text := e.Message
		for k, v := range e.ContextMap() {
			text += " " + k + "=" + stringify(v)
		}
		require.NotContains(t, text, o.downloadURL, "日志/审计含完整下载 URL")
		require.NotContains(t, text, emailTestSignQuery, "日志/审计含预签名查询串")
		require.NotContains(t, text, "supersecret-token")
		require.NotContains(t, text, "/bl.pdf")
		require.NotContains(t, text, o.serverURL)
	}
	if err != nil {
		require.NotContains(t, err.Error(), o.downloadURL)
		require.NotContains(t, err.Error(), emailTestSignQuery)
		require.NotContains(t, err.Error(), "/bl.pdf")
	}

	// 附件失败按事件落一次审计（resource 是 order:{order_id}，不带收件人）。
	if c.wantReason != "" {
		require.Len(t, auditBy(obs, "email_attachment_failed"), 1)
	}
	// 邮件通道的逐收件人投递审计照常，结果须可追溯。
	var emailResults []string
	for _, a := range auditBy(obs, "notify_deliver") {
		if fieldOf(a, "channel") == "email" {
			emailResults = append(emailResults, fmt.Sprint(fieldOf(a, "result")))
		}
	}
	if c.wantErr {
		require.Equal(t, []string{"failed"}, emailResults)
	} else {
		require.Equal(t, []string{"success"}, emailResults)
	}
}

func stringify(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case error:
		return t.Error()
	default:
		return ""
	}
}

// TestEmailDelivery_NonBL — 非 #16 邮件事件不走附件逻辑，正文即 inbox 正文。
func TestEmailDelivery_NonBL(t *testing.T) {
	testutil.ObserverLogger(t)
	st := &fakeStore{}
	mailer := &fakeMailer{}
	svc := New(Deps{
		Store: st, Dir: &fakeDir{}, Mailer: mailer, Pusher: &fakePusher{},
		Metrics: NewMetrics(prometheus.NewRegistry()), Now: func() time.Time { return blTestNow },
	}).(*service)
	n := &model.Notification{UserID: "u", Type: model.NtfShipped, EventID: "e", Title: "Order shipped", Body: "Shipped."}
	// contacts 的键是 user_id：本用例收件人 UserID 为 "u"。
	degraded, err := svc.deliverEmails(context.Background(), Event{ID: "e", Type: "order.shipped"}, commonPayload{},
		[]recipient{{n: n, emailStatus: model.EmailPending}}, map[string]client.Contact{"u": {Email: "u@example.com"}})
	require.NoError(t, err)
	require.False(t, degraded)
	require.Equal(t, 1, mailer.count())
	require.Nil(t, mailer.last().Attachment)
	require.Equal(t, "Order shipped", mailer.last().Subject)
}

// TestEmailDelivery_SendFailureKeepsPending — N20：发送失败不置 sent、
// 不阻塞 inbox 可达性，返回 error 交 OB7 重试。
func TestEmailDelivery_SendFailureKeepsPending(t *testing.T) {
	testutil.ObserverLogger(t)
	st := &fakeStore{}
	mailer := &fakeMailer{sendFn: func(context.Context, client.Mail) error { return errBoom }}
	svc := New(Deps{
		Store: st, Dir: &fakeDir{}, Mailer: mailer, Pusher: &fakePusher{},
		Metrics: NewMetrics(prometheus.NewRegistry()), Now: time.Now,
	}).(*service)
	n := &model.Notification{UserID: "u", Type: model.NtfShipped, EventID: "e", EmailStatus: model.EmailPending}
	_, err := svc.deliverEmails(context.Background(), Event{ID: "e", Type: "order.shipped"}, commonPayload{},
		[]recipient{{n: n, emailStatus: model.EmailPending}}, map[string]client.Contact{"u": {Email: "u@example.com"}})
	require.Error(t, err)
	_, setEmail, _, _ := st.snapshot()
	require.Empty(t, setEmail, "失败须保留 pending")
}

type emailStatusErrorStore struct {
	fakeStore
	err error
}

func (s *emailStatusErrorStore) SetEmailStatus(context.Context, string, string, string) error {
	return s.err
}

func TestEmailDelivery_MarkSentFailureReturnsError(t *testing.T) {
	testutil.ObserverLogger(t)
	st := &emailStatusErrorStore{err: errBoom}
	mailer := &fakeMailer{}
	svc := New(Deps{
		Store: st, Dir: &fakeDir{}, Mailer: mailer, Pusher: &fakePusher{},
		Metrics: NewMetrics(prometheus.NewRegistry()), Now: time.Now,
	}).(*service)
	n := &model.Notification{UserID: "u", Type: model.NtfShipped, EventID: "e", EmailStatus: model.EmailPending}
	_, err := svc.deliverEmails(context.Background(), Event{ID: "e", Type: "order.shipped"}, commonPayload{},
		[]recipient{{n: n, emailStatus: model.EmailPending}}, map[string]client.Contact{"u": {Email: "u@example.com"}})
	require.ErrorIs(t, err, errBoom, "状态未持久化不得按成功提交")
	require.Equal(t, 1, mailer.count(), "故障注入点位于 SMTP 成功之后")
}

// TestNotificationCopy — N43 四项约束：18 编号均出英文 title/body、
// body ≤120 字符、title ≤255、#16 两处指引、#25/#26 渲染三专属字段。
func TestNotificationCopy(t *testing.T) {
	longName := strings.Repeat("券", 200)
	p := commonPayload{
		CouponName: longName, DiscountRate: "10.00", ValidTo: "2026-12-31T00:00:00Z",
		Result: "failed", ReworkReason: strings.Repeat("x", 300),
	}
	seen := map[string]bool{}
	for _, r := range routes {
		seen[r.Type] = true
		title, body := notificationCopy(r.Type, p)
		require.NotEmpty(t, title, "%s title", r.Type)
		require.NotEmpty(t, body, "%s body", r.Type)
		require.LessOrEqual(t, len([]rune(title)), model.MaxTitleRunes, "%s title 长度", r.Type)
		require.LessOrEqual(t, len([]rune(body)), model.MaxSummaryRunes, "%s body 长度", r.Type)
		require.True(t, isASCII(title), "%s title 须为英文（MVP 单一语言）", r.Type)
		require.NotContains(t, body, "\x00")
	}
	require.Len(t, seen, 18)

	t.Run("bl_hint_in_body", func(t *testing.T) {
		_, body := notificationCopy(model.NtfBLGenerated, commonPayload{})
		require.Contains(t, body, blRedownloadHint)
		require.Contains(t, body, "order detail page")
	})
	t.Run("coupon_fields_rendered", func(t *testing.T) {
		cp := commonPayload{CouponName: "Spring Sale", DiscountRate: "15.00", ValidTo: "2026-12-31"}
		for _, typ := range []string{model.NtfCouponExpiring, model.NtfCouponIssued} {
			_, body := notificationCopy(typ, cp)
			require.Contains(t, body, "Spring Sale")
			require.Contains(t, body, "15.00")
			require.Contains(t, body, "2026-12-31")
		}
	})
	t.Run("long_coupon_name_truncated_by_runes", func(t *testing.T) {
		_, body := notificationCopy(model.NtfCouponIssued, p)
		require.LessOrEqual(t, len([]rune(body)), model.MaxSummaryRunes)
		require.True(t, utf8.ValidString(body), "截断不得产生半个多字节字符")
	})
	t.Run("no_server_side_output_filtering", func(t *testing.T) {
		// GC38 登记例外：原样下发，不做服务端出库过滤（防线在渲染端转义 + N30 入站校验）。
		raw := "<script>alert(1)</script>"
		_, body := notificationCopy(model.NtfQCRecorded, commonPayload{Result: "failed", ReworkReason: raw})
		require.Contains(t, body, raw)
	})
}

func isASCII(s string) bool {
	for _, r := range s {
		if r > 127 {
			return false
		}
	}
	return true
}

// TestEmailDelivery_AttachmentFetchedOncePerEvent — #16 的提单附件整事件只下载一次，各收件人的邮件复用
// 同一份字节（此前逐收件人各下载一次）。
func TestEmailDelivery_AttachmentFetchedOncePerEvent(t *testing.T) {
	testutil.ObserverLogger(t)
	var hits atomic.Int64
	payload := []byte("%PDF-1.4 bl")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	mailer := &fakeMailer{}
	svc := New(Deps{
		Store: &fakeStore{}, Dir: &fakeDir{}, Mailer: mailer, Pusher: &fakePusher{},
		Metrics: NewMetrics(prometheus.NewRegistry()), Now: func() time.Time { return blTestNow },
	}).(*service)
	ev := notifyEvent("order.bl.generated", "ev-bl-fanout", []string{"u1", "u2", "u3"}, map[string]any{
		"order_id":        "ord-1",
		"bl_download_url": srv.URL + "/bl.pdf?X-Amz-Signature=supersecret",
		"url_expires_at":  blTestNow.Add(time.Hour).Format(time.RFC3339Nano),
	})
	_, err := svc.HandleEvent(context.Background(), ev)
	require.NoError(t, err)
	require.Equal(t, int64(1), hits.Load(), "同一事件只下载一次附件")

	atts := mailer.attachments()
	require.Len(t, atts, 3, "三个收件人各一封")
	for _, got := range atts {
		require.Equal(t, payload, got, "各收件人复用同一份附件字节")
	}
}

// TestEmailDelivery_FanOutBoundedConcurrency — 多收件人的邮件以有界并发投递：同时在途的发送数不超过
// emailWorkers（逐收件人串行时，SMTP 慢而不报错会让一次事件拖到 N×会话时长）；全部送达并置 sent。
func TestEmailDelivery_FanOutBoundedConcurrency(t *testing.T) {
	testutil.ObserverLogger(t)
	const recipients = 12
	st := &fakeStore{}
	mailer := &fakeMailer{}
	var inFlight, maxInFlight atomic.Int64
	mailer.sendFn = func(context.Context, client.Mail) error {
		n := inFlight.Add(1)
		for {
			m := maxInFlight.Load()
			if n <= m || maxInFlight.CompareAndSwap(m, n) {
				break
			}
		}
		time.Sleep(5 * time.Millisecond)
		inFlight.Add(-1)
		return nil
	}
	svc := New(Deps{
		Store: st, Dir: &fakeDir{}, Mailer: mailer, Pusher: &fakePusher{},
		Metrics: NewMetrics(prometheus.NewRegistry()), Now: time.Now,
	}).(*service)

	ids := make([]string, 0, recipients)
	for i := range recipients {
		ids = append(ids, fmt.Sprintf("fan-%d", i))
	}
	_, err := svc.HandleEvent(context.Background(), notifyEvent("order.shipped", "ev-fanout", ids, map[string]any{"order_id": "o"}))
	require.NoError(t, err)
	require.Equal(t, recipients, mailer.count(), "全部送达")
	_, setEmail, _, _ := st.snapshot()
	require.Len(t, setEmail, recipients, "逐人置 sent")
	require.LessOrEqual(t, maxInFlight.Load(), int64(emailWorkers), "在途发送数受 emailWorkers 约束")
	require.Positive(t, maxInFlight.Load())
}

// TestEmailDelivery_FanOutFailureResumesWithoutDuplicates — 多收件人中一人失败：事件返回 error 交 OB7 重试；
// 已发成功者已置 sent，重试只续发失败的那一人，不重复发信（N22 的持久化判据在有界并发下同样成立）。
func TestEmailDelivery_FanOutFailureResumesWithoutDuplicates(t *testing.T) {
	testutil.ObserverLogger(t)
	st := &fakeStore{}
	mailer := &fakeMailer{}
	const failing = "fan-3@example.com"
	var fail atomic.Bool
	fail.Store(true)
	mailer.sendFn = func(_ context.Context, m client.Mail) error {
		if m.To == failing && fail.Load() {
			time.Sleep(10 * time.Millisecond) // 让其余收件人的发送先完成
			return errBoom
		}
		return nil
	}
	svc := New(Deps{
		Store: st, Dir: &fakeDir{}, Mailer: mailer, Pusher: &fakePusher{},
		Metrics: NewMetrics(prometheus.NewRegistry()), Now: time.Now,
	}).(*service)

	ids := []string{"fan-0", "fan-1", "fan-2", "fan-3", "fan-4", "fan-5"}
	ev := notifyEvent("order.shipped", "ev-resume", ids, map[string]any{"order_id": "o"})

	_, err := svc.HandleEvent(context.Background(), ev)
	require.ErrorIs(t, err, errBoom, "任一收件人失败即返回 error")

	fail.Store(false) // SMTP 恢复：重试（OB7 / 人工重放走同一路径）
	_, err = svc.HandleEvent(context.Background(), ev)
	require.NoError(t, err)

	counts := map[string]int{}
	for _, to := range mailer.tos() {
		counts[to]++
	}
	for _, id := range ids {
		want := 1
		if id+"@example.com" == failing {
			want = 2 // 一次失败 + 一次成功
		}
		require.Equal(t, want, counts[id+"@example.com"], "收件人 %s 的投递次数", id)
	}
	require.Equal(t, len(ids)+1, mailer.count(), "重试只续发失败的那一人")
}
