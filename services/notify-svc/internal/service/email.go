package service

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/client"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/model"
)

// blRedownloadHint 是 #16 的「到订单详情页重新获取下载链接」指引（N43 / FF8）：
// inbox 正文与邮件正文均须附（本服务两处共用同一 body 字符串）。
// 预签名 URL 一律 1h 过期、不得当持久链接；bl_download_url 的 24h 是唯一例外且不入前端与日志。
const blRedownloadHint = "To download it again, open the order detail page."

// blDegradedBody 是重放降级（url_expires_at 已过）时的邮件正文：此路径**没有附件**，
// 不得沿用 inbox 正文里 "The bill of lading is attached." 的措辞——N20 的「与 inbox 同款」
// 指重新获取指引同款，降级邮件只保留该指引并如实说明无附件。
const blDegradedBody = "The bill of lading download link has expired, so this email has no attachment. " + blRedownloadHint

// errAttachmentExpired 是「URL 已过期且非重放」的失败（N20）：不得发无附件邮件。
var errAttachmentExpired = errors.New("service: bill of lading download url expired")

// notificationCopy 拟定 inbox 标题正文与邮件主题 / 正文（N43）。
//
// MVP 单一语言英文下发——language 仅随 inbox 行留存备查，不因 LO3 的 13 语言白名单
// 出 13 套模板。#25 / #26 直接渲染载荷的 coupon_name / discount_rate / valid_to，
// 不反查 product-svc。出库不做服务端过滤（GC38 登记例外，防线为渲染端转义 + N30 入站校验）。
func notificationCopy(typeID string, p commonPayload) (title, body string) {
	switch typeID {
	case model.NtfDepositPaid:
		return "Deposit payment received", "Your deposit payment has been received and the order is confirmed."
	case model.NtfContractSigned:
		return "Contract signed", "The sales contract has been signed."
	case model.NtfSourcingPublished:
		return "New sourcing request published", "A sourcing request matching your materials is open for quotes."
	case model.NtfQuoteDeadline:
		return "Quote deadline approaching", "The quoting window is closing soon. Submit your quote now."
	case model.NtfSupplierSelected:
		return "Supplier selected", "A supplier has been selected for the sourcing request."
	case model.NtfProductionStarted:
		return "Production started", "The production order has been released to the factory."
	case model.NtfProgressUpdated:
		return "Production progress updated", "New production progress has been recorded for your order."
	case model.NtfQCRecorded:
		if p.Result == "failed" {
			return "Quality check recorded", truncateRunes("Quality check failed. "+p.ReworkReason, model.MaxSummaryRunes)
		}
		return "Quality check recorded", "A quality check result has been recorded for your order."
	case model.NtfBLGenerated:
		return "Bill of lading generated", truncateRunes("The bill of lading is attached. "+blRedownloadHint, model.MaxSummaryRunes)
	case model.NtfShipped:
		return "Order shipped", "Your order has been shipped. Track it from the order detail page."
	case model.NtfCompleted:
		return "Order completed", "Your order has been completed. Thank you for your business."
	case model.NtfReviewStarted:
		return "Supplier selection pending", "A sourcing request is under review and awaits supplier selection."
	case model.NtfCouponExpiring:
		return "Coupon expiring soon", truncateRunes(fmt.Sprintf("Coupon %s (%s off) expires on %s. Use it before it expires.",
			p.CouponName, p.DiscountRate, p.ValidTo), model.MaxSummaryRunes)
	case model.NtfCouponIssued:
		return "New coupon issued", truncateRunes(fmt.Sprintf("You received coupon %s (%s off), valid until %s.",
			p.CouponName, p.DiscountRate, p.ValidTo), model.MaxSummaryRunes)
	case model.NtfOrderCancelled:
		return "Order cancelled", "Your order has been cancelled. Any eligible payment will be refunded."
	case model.NtfSupplierRegistrationSubmitted:
		return "Supplier registration pending review", "A new supplier registration has been submitted and awaits review."
	case model.NtfSupplierReviewCompleted:
		if p.Result != "" {
			return "Supplier review completed", truncateRunes("Supplier registration review result: "+p.Result+".", model.MaxSummaryRunes)
		}
		return "Supplier review completed", "The supplier registration review has been completed."
	case model.NtfSourcingCancelled:
		return "Sourcing cancelled", "The sourcing request has been cancelled. Stop quoting."
	default:
		// 路由表外的编号不应到达；给中性文案而非空串，避免下发空通知。
		return "Notification", "You have a new notification."
	}
}

// truncateRunes 按字符（非字节）截断到上限，保证中文等多字节文案不被截半（N43）。
func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

// attachmentFor 取本事件的邮件附件（N19 / N20）。#16 三态（过期判定用注入的 Deps.Now，不在此处比较真实时钟）：
//   - url_expires_at 已过且 Replay=false → 审计 + 指标 url_expired + error（**不得发无附件邮件**）
//   - 已过且 Replay=true → 不下载、降级为无附件邮件、degraded=true（记为成功、不再进死信）
//   - 未过 → 下载；失败即 download_failed + 审计 + 指标 + error（不得误记为 URL 过期）
//
// 附件整事件只下载一次，各收件人的邮件复用同一份字节；指标与审计按事件落一次
// （auditAttachmentFailed 的 resource 是 order:{order_id}，不带收件人）。
// 上述 error / WARN / 审计 cause 一律不含 bl_download_url（client 已剥离 URL）。
// 发送失败 → email_status 保持 pending，交 OB7 重试；不阻塞 inbox 已写入的可达性。
func (s *service) attachmentFor(ctx context.Context, ev Event, p commonPayload, typ string) (*client.Attachment, bool, error) {
	if typ != model.NtfBLGenerated {
		return nil, false, nil
	}
	expired := s.blURLExpired(ctx, ev, p)
	switch {
	case expired && !ev.Replay:
		s.metrics.EmailAttachmentFailed.WithLabelValues(ReasonURLExpired).Inc()
		auditAttachmentFailed(ctx, p.OrderID, ev.ID, ReasonURLExpired, errAttachmentExpired)
		return nil, false, errAttachmentExpired
	case expired:
		// 只有人工重放允许降级（N20）：不下载、不引「重放时向 order-svc 换新 URL」的同步依赖。
		// 正文换成无附件措辞（见 blDegradedBody）。
		logger.LFromContext(ctx).Warn("notify: replay degraded to email without attachment",
			zap.String("event_id", ev.ID), zap.String("event_type", ev.Type))
		return nil, true, nil
	}
	data, err := client.FetchAttachment(ctx, p.BLDownloadURL)
	if err != nil {
		s.metrics.EmailAttachmentFailed.WithLabelValues(ReasonDownloadFailed).Inc()
		auditAttachmentFailed(ctx, p.OrderID, ev.ID, ReasonDownloadFailed, err)
		return nil, false, fmt.Errorf("service: fetch bill of lading: %w", err)
	}
	return &client.Attachment{Filename: "bill-of-lading.pdf", ContentType: "application/pdf", Data: data}, false, nil
}

// emailWorkers 是单事件内邮件投递的并发上限。逐收件人串行时，SMTP 慢而不报错（如 tarpit）会让一次
// 事件拖到 N×(拨号 + 会话) 的时长：经 REST 重放时撞 WriteTimeout，Kafka 消费侧则长时间占住分区。
const emailWorkers = 4

// emailJob 是一个待发收件人：已 sent 的跳过（N22），目录未命中 / 无邮箱的跳过（已置 sent）。
type emailJob struct {
	n       *model.Notification
	contact client.Contact
}

// emailDelivery 是一次事件的邮件投递参数；degraded 为事件级常量，各 worker 只读。
type emailDelivery struct {
	eventID  string
	jobs     []emailJob
	att      *client.Attachment
	degraded bool
}

// sendEmails 以有界并发投递各收件人的邮件：并发上限 emailWorkers；任一收件人失败即停止派发余下的
// （已派发的等其结束），返回该错误交 OB7 重试——已发成功的收件人由 sent 判据保护，不会重复发信。
func (s *service) sendEmails(ctx context.Context, d emailDelivery) (bool, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var (
		mu       sync.Mutex
		next     int
		firstErr error
	)
	worker := func() {
		for {
			mu.Lock()
			if firstErr != nil || next >= len(d.jobs) {
				mu.Unlock()
				return
			}
			j := d.jobs[next]
			next++
			mu.Unlock()

			err := s.deliverEmail(ctx, d, j)
			if err != nil {
				auditDeliver(ctx, deliveryAudit{EventID: d.eventID, TargetUserID: j.n.UserID, Type: j.n.Type,
					Channel: channelEmail, Result: resultFailed, Cause: err})
			} else {
				auditDeliver(ctx, deliveryAudit{EventID: d.eventID, TargetUserID: j.n.UserID, Type: j.n.Type,
					Channel: channelEmail, Result: resultSuccess})
			}

			mu.Lock()
			if err != nil && firstErr == nil {
				firstErr = err
				cancel()
			}
			mu.Unlock()
		}
	}
	var wg sync.WaitGroup
	for range min(emailWorkers, len(d.jobs)) {
		wg.Go(worker)
	}
	wg.Wait()
	return d.degraded, firstErr
}

// deliverEmail 投递一封业务邮件；附件为 nil 即无附件，降级时正文换为无附件措辞（N20）。
func (s *service) deliverEmail(ctx context.Context, d emailDelivery, j emailJob) error {
	mail := client.Mail{To: j.contact.Email, Subject: j.n.Title, Body: j.n.Body, Attachment: d.att}
	if d.degraded {
		mail.Body = blDegradedBody
	}
	if err := s.mailer.Send(ctx, mail); err != nil {
		return fmt.Errorf("service: send email: %w", err)
	}
	if err := s.store.SetEmailStatus(ctx, j.n.UserID, d.eventID, model.EmailSent); err != nil {
		return fmt.Errorf("service: mark email sent: %w", err)
	}
	return nil
}

// blURLExpired 按 payload url_expires_at 与注入时钟判定是否过期。
// 缺失 / 不可解析 → 按未过期处理并 WARN，让下载失败自然落 download_failed（不误记为过期）。
func (s *service) blURLExpired(ctx context.Context, ev Event, p commonPayload) bool {
	if p.URLExpiresAt == "" {
		return false
	}
	at, err := time.Parse(time.RFC3339Nano, p.URLExpiresAt)
	if err != nil {
		logger.LFromContext(ctx).Warn("notify: url_expires_at not parseable",
			zap.String("event_id", ev.ID), zap.String("event_type", ev.Type), zap.String("error_kind", "time_parse"))
		return false
	}
	return !at.After(s.now())
}
