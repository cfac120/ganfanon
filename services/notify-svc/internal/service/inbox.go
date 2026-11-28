package service

import (
	"context"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/model"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/store"
)

// notificationTypes 是 N12 全矩阵筛选集合：#1 + routes 的 18 条 Kafka 通知。
// 缺号封存不复用，故 #2 / #3 / #5 等空号一律非法。
var notificationTypes = func() map[string]struct{} {
	out := make(map[string]struct{}, len(routes)+1)
	out[model.NtfOnlineInquiry] = struct{}{}
	for _, r := range routes {
		out[r.Type] = struct{}{}
	}
	return out
}()

// ListInbox 是站内消息列表（N32 / N34 / AD71）。
// type 须为矩阵内 #N；created_from / created_to 须 RFC 3339 且 from ≤ to，否则 400。
// 响应行只出 §9.5 白名单字段——user_id / event_id / target_user_id / language /
// email_status 属内部字段，由 InboxRow 的字段集在编译期排除。
func (s *service) ListInbox(ctx context.Context, userID string, q InboxQuery) (InboxPage, error) {
	flt, err := parseInboxFilter(q)
	if err != nil {
		return InboxPage{}, err
	}
	rows, next, err := s.store.ListNotifications(ctx, userID, flt, q.Cursor, normalizeLimit(q.Limit))
	if err != nil {
		return InboxPage{}, mapStoreError(err)
	}
	items := make([]InboxRow, 0, len(rows))
	for _, n := range rows {
		items = append(items, InboxRow{
			ID: n.ID.Hex(), Type: n.Type, Title: n.Title, Body: n.Body,
			Read: n.Read, RefType: n.RefType, RefID: n.RefID, CreatedAt: n.CreatedAt,
		})
	}
	return InboxPage{Items: items, NextCursor: next}, nil
}

func parseInboxFilter(q InboxQuery) (store.NotificationFilter, error) {
	var flt store.NotificationFilter
	if q.Type != "" {
		if _, ok := notificationTypes[q.Type]; !ok {
			return flt, invalidParam("type must be a notification number in the matrix")
		}
		flt.Type = q.Type
	}
	var err error
	if q.CreatedFrom != "" {
		flt.From, err = time.Parse(time.RFC3339, q.CreatedFrom)
		if err != nil {
			return flt, invalidParam("created_from must be RFC 3339")
		}
	}
	if q.CreatedTo != "" {
		flt.To, err = time.Parse(time.RFC3339, q.CreatedTo)
		if err != nil {
			return flt, invalidParam("created_to must be RFC 3339")
		}
	}
	if !flt.From.IsZero() && !flt.To.IsZero() && flt.From.After(flt.To) {
		return flt, invalidParam("created_from must not be after created_to")
	}
	return flt, nil
}

// UnreadInbox 是本人 read=false 计数（N25 轮询端点，走 MongoDB 索引）。
func (s *service) UnreadInbox(ctx context.Context, userID string) (int64, error) {
	n, err := s.store.CountUnreadNotifications(ctx, userID)
	if err != nil {
		return 0, mapStoreError(err)
	}
	return n, nil
}

// MarkInboxRead 单条置已读（N33）：不存在 / 非本人一律 404 防枚举。
// {id} 的 ObjectId hex 形态由 handler 前置校验（非 hex → 400）。
func (s *service) MarkInboxRead(ctx context.Context, userID, id string) error {
	ok, err := s.store.MarkNotificationRead(ctx, userID, id)
	if err != nil {
		return mapStoreError(err)
	}
	if !ok {
		return apperr.ErrNotFound
	}
	return nil
}

// MarkAllInboxRead 全部置已读（N33：一律按 user_id 过滤，禁止跨用户改已读）。
func (s *service) MarkAllInboxRead(ctx context.Context, userID string) (int64, error) {
	n, err := s.store.MarkAllNotificationsRead(ctx, userID)
	if err != nil {
		return 0, mapStoreError(err)
	}
	return n, nil
}
