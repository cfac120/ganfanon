package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"go.uber.org/zap"

	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/client"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/model"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/store"
)

// errPayloadParse 是载荷不可解析的静态错误：**不携 payload 原文**——
// #16 载荷含 24h 预签名 bl_download_url，入错误文本即入日志（N19）。
var errPayloadParse = errors.New("service: event payload not parseable")

// recipient 是一个收件人的投递状态。dup 来自 inbox 唯一索引命中（N22 幂等判据），
// emailStatus 在 dup 时取既有行的值（sent 不重发 / pending 续发）。
type recipient struct {
	n           *model.Notification
	dup         bool
	emailStatus string
}

// HandleEvent 是通知事件的唯一编排入口，顺序固定（N22：inbox 先行、推送后置）：
// 校验 → 解析载荷 → 目标解析 → inbox 逐人写入 → 目录解析（失败按通道分流）→
// 语言回填 / 无邮箱置 sent → WS（dup 不重推）→ 邮件（按 email_status 分支）→ 每通道审计。
func (s *service) HandleEvent(ctx context.Context, ev Event) (bool, error) {
	if ev.ID == "" || ev.Type == "" {
		return false, errors.New("service: event id and type are required")
	}
	r, ok := routes[ev.Type]
	if !ok {
		return false, fmt.Errorf("service: no route for event type %q", ev.Type)
	}
	var p commonPayload
	if err := json.Unmarshal(ev.Payload, &p); err != nil {
		logger.LFromContext(ctx).Warn("notify: payload parse failed",
			zap.String("event_id", ev.ID), zap.String("event_type", ev.Type),
			zap.String("error_kind", "json_parse"))
		return false, fmt.Errorf("service: %s: %w", ev.Type, errPayloadParse)
	}

	targets, err := s.resolveTargets(ctx, ev, p)
	if err != nil {
		return false, err
	}
	if len(targets) == 0 {
		logger.LFromContext(ctx).Warn("notify: no targets resolved, nothing to deliver",
			zap.String("event_id", ev.ID), zap.String("event_type", ev.Type))
		return false, nil
	}

	recips, err := s.writeInbox(ctx, ev, r, p, targets)
	if err != nil {
		return false, err
	}
	if err := s.loadExistingEmailStatus(ctx, ev, recips); err != nil {
		return false, err
	}

	contacts, dirErr := s.resolveContacts(ctx, ev, r, targets)
	if dirErr != nil && r.Channels.has(chanEmail) {
		// N14 六类：目录失败按邮件失败路径处理（重试 + 死信 + 审计），不得静默跳过。
		return false, dirErr
	}

	degraded, err := s.deliverChannels(ctx, ev, r, p, channelDelivery{
		Recips: recips, Contacts: contacts, DirErr: dirErr,
	})
	return degraded, err
}

// writeInbox 逐人写一行 notifications（写扩散，N32）；撞唯一索引即 dup，
// 不重写 inbox 但**不得整条提前 return**（N22）。各行一次批量写入（逐人 InsertOne 是 N 次 Mongo 往返）。
func (s *service) writeInbox(ctx context.Context, ev Event, r route, p commonPayload, targets []string) ([]recipient, error) {
	title, body := notificationCopy(r.Type, p)
	ref := resolveRef(p, r.RefType)
	now := s.now().UTC().Truncate(time.Millisecond)
	status := initialEmailStatus(r)

	ns := make([]*model.Notification, len(targets))
	for i, uid := range targets {
		ns[i] = &model.Notification{
			UserID: uid, Type: r.Type, Title: title, Body: body,
			EventID: ev.ID, TargetUserID: uid, RefType: r.RefType, RefID: ref,
			EmailStatus: status, CreatedAt: now,
		}
	}
	results, err := s.store.InsertNotifications(ctx, ns)
	if err != nil && len(results) != len(ns) {
		// 连逐行结果都没拿到：全部按失败落审计。
		results = make([]store.NotificationInsertResult, len(ns))
		for i := range results {
			results[i].Failed = true
		}
	}
	for i, res := range results {
		if res.Failed {
			auditDeliver(ctx, deliveryAudit{EventID: ev.ID, TargetUserID: targets[i], Type: r.Type,
				Channel: channelInbox, Result: resultFailed, Cause: err})
			continue
		}
		auditDeliver(ctx, deliveryAudit{EventID: ev.ID, TargetUserID: targets[i], Type: r.Type,
			Channel: channelInbox, Result: resultSuccess})
	}
	if err != nil {
		return nil, fmt.Errorf("service: write inbox: %w", err)
	}
	out := make([]recipient, 0, len(ns))
	for i, n := range ns {
		out = append(out, recipient{n: n, dup: results[i].Dup, emailStatus: status})
	}
	return out, nil
}

// loadExistingEmailStatus 为 dup 收件人取既有 inbox 行的 email_status——
// 这是 N22 邮件分支的持久化判据（无它则重放后邮件仍发不出、死信循环）。
func (s *service) loadExistingEmailStatus(ctx context.Context, ev Event, recips []recipient) error {
	anyDup := false
	for _, rc := range recips {
		if rc.dup {
			anyDup = true
			break
		}
	}
	if !anyDup {
		return nil
	}
	rows, err := s.store.FindNotificationsByEvent(ctx, ev.ID)
	if err != nil {
		return fmt.Errorf("service: load existing inbox rows: %w", err)
	}
	byUser := make(map[string]string, len(rows))
	for _, row := range rows {
		byUser[row.UserID] = row.EmailStatus
	}
	for i := range recips {
		if !recips[i].dup {
			continue
		}
		if st, ok := byUser[recips[i].n.UserID]; ok {
			recips[i].emailStatus = st
		}
	}
	return nil
}

// resolveContacts 批量解析邮箱 / 姓名 / 语言（N32）。邮件类目录失败均落通道审计；
// 其余通道仅在 fellBack=true 时按 E11 落兜底审计，再按通道分流。
func (s *service) resolveContacts(ctx context.Context, ev Event, r route, targets []string) (map[string]client.Contact, error) {
	contacts, err := s.dir.Contacts(ctx, targets)
	if err == nil {
		byUser := make(map[string]client.Contact, len(contacts))
		for _, c := range contacts {
			byUser[c.UserID] = c
		}
		return byUser, nil
	}
	if client.FellBack(err) || r.Channels.has(chanEmail) {
		auditDeliver(ctx, deliveryAudit{EventID: ev.ID, TargetUserID: auditUserSystem, Type: r.Type,
			Channel: deliveryChannel(r), Result: resultFailed, Cause: err})
	}
	logger.LFromContext(ctx).Warn("notify: user directory unavailable",
		zap.String("event_id", ev.ID), zap.String("event_type", ev.Type), zap.Error(err))
	if r.Channels.has(chanEmail) {
		return nil, fmt.Errorf("service: resolve contacts: %w", err)
	}
	// N13 / N15：language 置 NULL、inbox 与 WS 照常、事件处理成功（不写消费死信）。
	return map[string]client.Contact{}, nil
}

// deliveryChannel 取目录失败时受影响的投递通道（审计 channel 字段取值）。
func deliveryChannel(r route) string {
	switch {
	case r.Channels.has(chanEmail):
		return channelEmail
	case r.Channels.has(chanWS):
		return channelWS
	default:
		return channelInbox
	}
}

// channelDelivery 是逐通道投递的输入：Recips 为收件人，Contacts 为目录解析结果，
// DirErr 非空表示目录不可用（此时跳过语言回填）。
type channelDelivery struct {
	Recips   []recipient
	Contacts map[string]client.Contact
	DirErr   error
}

// deliverChannels 依次做语言回填、WS 推送与邮件投递（N22 逐通道处置）。
func (s *service) deliverChannels(ctx context.Context, ev Event, r route, p commonPayload, d channelDelivery) (bool, error) {
	if d.DirErr == nil {
		if err := s.backfillLanguage(ctx, ev, r, d.Recips, d.Contacts); err != nil {
			return false, err
		}
	}
	if r.Channels.has(chanWS) {
		s.pushWS(ctx, ev, r, d.Recips)
	}
	if !r.Channels.has(chanEmail) {
		return false, nil
	}
	return s.deliverEmails(ctx, ev, p, d.Recips, d.Contacts)
}

// backfillLanguage 回填 language（N32 / N43），并把无邮箱可发的收件人置 sent（不重试）。
// 语言回填一次批量写入（逐人 UpdateOne 是 N 次 Mongo 往返）。
func (s *service) backfillLanguage(ctx context.Context, ev Event, r route, recips []recipient,
	contacts map[string]client.Contact) error {
	updates := make([]store.LanguageUpdate, 0, len(recips))
	for i := range recips {
		rc := &recips[i]
		c, found := contacts[rc.n.UserID]
		if !rc.dup {
			var lang *string
			if found && c.Language != "" {
				v := c.Language
				lang = &v
			}
			updates = append(updates, store.LanguageUpdate{UserID: rc.n.UserID, EventID: ev.ID, Lang: lang})
		}
		if r.Channels.has(chanEmail) && (!found || c.Email == "") {
			logger.LFromContext(ctx).Warn("notify: recipient has no email, marking sent without retry",
				zap.String("event_id", ev.ID), zap.String("target_user_id", rc.n.UserID))
			if err := s.store.SetEmailStatus(ctx, rc.n.UserID, ev.ID, model.EmailSent); err != nil {
				return fmt.Errorf("service: mark recipient without email sent: %w", err)
			}
			rc.emailStatus = model.EmailSent
		}
	}
	if len(updates) > 0 {
		if err := s.store.SetNotificationLanguages(ctx, updates); err != nil {
			// language 仅随 inbox 行留存备查（N43）：回填失败只 WARN，不影响投递。
			logger.LFromContext(ctx).Warn("notify: backfill language failed",
				zap.String("event_id", ev.ID), zap.Int("recipients", len(updates)), zap.Error(err))
		}
	}
	return nil
}

// pushWS 推 notification 帧（仅 N13 四条）+ 逐人 unread_count 帧。
// dup 收件人不重推（notification 不在补投范围，由 N25 轮询兜底，N22）。
// unread_count 是**本人** inbox 未读总数，必须逐人取自己的值。
func (s *service) pushWS(ctx context.Context, ev Event, r route, recips []recipient) {
	fresh := make([]string, 0, len(recips))
	var frame NotificationFrame
	for _, rc := range recips {
		if rc.dup {
			continue
		}
		fresh = append(fresh, rc.n.UserID)
		frame = NotificationFrame{
			Type: rc.n.Type, Title: rc.n.Title, Body: rc.n.Body,
			RefType: rc.n.RefType, RefID: rc.n.RefID,
		}
	}
	if len(fresh) == 0 {
		return
	}
	if err := s.pusher.Push(fresh, OutboundFrame{FrameType: FrameNotification, Payload: frame}); err != nil {
		logger.LFromContext(ctx).Warn("notify: push notification frame failed",
			zap.String("event_id", ev.ID), zap.Error(err))
		for _, uid := range fresh {
			auditDeliver(ctx, deliveryAudit{EventID: ev.ID, TargetUserID: uid, Type: r.Type,
				Channel: channelWS, Result: resultFailed, Cause: err})
		}
		return
	}
	counts, countErr := s.store.CountUnreadNotificationsByUsers(ctx, fresh)
	if countErr != nil {
		logger.LFromContext(ctx).Warn("notify: batch count unread for frames failed",
			zap.String("event_id", ev.ID), zap.Int("recipients", len(fresh)), zap.Error(countErr))
	}
	for _, uid := range fresh {
		auditDeliver(ctx, deliveryAudit{EventID: ev.ID, TargetUserID: uid, Type: r.Type,
			Channel: channelWS, Result: resultSuccess})
		if countErr != nil {
			continue
		}
		if err := s.pusher.Push([]string{uid}, OutboundFrame{
			FrameType: FrameUnreadCount, Payload: UnreadCountFrame{UnreadCount: counts[uid]},
		}); err != nil {
			logger.LFromContext(ctx).Warn("notify: push unread_count frame failed",
				zap.String("event_id", ev.ID), zap.String("target_user_id", uid), zap.Error(err))
		}
	}
}

// deliverEmails 逐收件人按 email_status 处置（N22）：sent 不重发、其余续发。
// 任一收件人失败即停止派发余下的（已派发的等其结束），返回 error 交 OB7 重试——
// 已发成功的收件人由 sent 判据保护，不会重复发信。#16 的附件整事件只下载一次。
func (s *service) deliverEmails(ctx context.Context, ev Event, p commonPayload,
	recips []recipient, contacts map[string]client.Contact) (bool, error) {
	jobs := make([]emailJob, 0, len(recips))
	for _, rc := range recips {
		if rc.emailStatus == model.EmailSent {
			continue
		}
		c, ok := contacts[rc.n.UserID]
		if !ok || c.Email == "" {
			continue // 无邮箱已在 backfillLanguage 置 sent
		}
		jobs = append(jobs, emailJob{n: rc.n, contact: c})
	}
	if len(jobs) == 0 {
		return false, nil
	}
	att, degraded, err := s.attachmentFor(ctx, ev, p, jobs[0].n.Type)
	if err != nil {
		for _, j := range jobs {
			auditDeliver(ctx, deliveryAudit{EventID: ev.ID, TargetUserID: j.n.UserID, Type: j.n.Type,
				Channel: channelEmail, Result: resultFailed, Cause: err})
		}
		return false, err
	}
	return s.sendEmails(ctx, emailDelivery{eventID: ev.ID, jobs: jobs, att: att, degraded: degraded})
}
