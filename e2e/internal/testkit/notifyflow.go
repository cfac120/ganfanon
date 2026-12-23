package testkit

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

// 通知 / inbox / 会话只读与已读 helper（阶段 7 §7.6）。inbox 先行异步写入（N22），
// 断言用 Eventually 有界轮询；按 recipient（当前 Actor）+ type + ref_id 过滤（纪律 3，禁全局计数）。

// InboxItem 是 GET /notifications 响应行（N32 去内部列）。
type InboxItem struct {
	ID        string  `json:"id"`
	Type      string  `json:"type"`
	Title     string  `json:"title"`
	Body      string  `json:"body"`
	Read      bool    `json:"read"`
	RefType   string  `json:"ref_type"`
	RefID     *string `json:"ref_id"`
	CreatedAt string  `json:"created_at"`
}

// ListNotifications 拉取当前 Actor 的 inbox（可选 type 过滤，游标分页）。返回行与 next_cursor。
func ListNotifications(ctx context.Context, actor *Actor, typeFilter, cursor string, limit int) ([]InboxItem, string, error) {
	path := fmt.Sprintf("/api/v1/notifications?limit=%d", limit)
	if typeFilter != "" {
		path += "&type=" + url.QueryEscape(typeFilter)
	}
	if cursor != "" {
		path += "&cursor=" + url.QueryEscape(cursor)
	}
	resp, err := actor.Do(ctx, RequestSpec{Method: http.MethodGet, Path: path})
	if err != nil {
		return nil, "", err
	}
	if err := CheckStatus(resp, http.StatusOK); err != nil {
		return nil, "", fmt.Errorf("inbox 列表: %w", err)
	}
	var out struct {
		Items      []InboxItem `json:"items"`
		NextCursor string      `json:"next_cursor"`
	}
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		return nil, "", fmt.Errorf("解码 inbox: %w", err)
	}
	for _, item := range out.Items {
		if err := CheckISO8601UTC(item.CreatedAt); err != nil {
			return nil, "", fmt.Errorf("inbox created_at: %w", err)
		}
	}
	return out.Items, out.NextCursor, nil
}

// WaitInbox 有界轮询至当前 Actor 收到 ≥min 条 type 匹配且 ref_id 匹配（refID 空则不过滤）的 inbox。
// 返回命中行。用于「每条通知 ≥1 真实触发 + recipient/type/ref_id 过滤」断言。
func WaitInbox(ctx context.Context, kit *Kit, actor *Actor, typeID, refID string, min int, budget time.Duration) ([]InboxItem, error) {
	var matched []InboxItem
	err := kit.Eventually(ctx, "inbox "+typeID, actor.UserID, budget, func() (bool, string, error) {
		items, _, err := ListNotifications(ctx, actor, typeID, "", 100)
		if err != nil {
			return false, "", err
		}
		matched = matched[:0]
		for _, it := range items {
			if it.Type != typeID {
				continue
			}
			if refID != "" && (it.RefID == nil || *it.RefID != refID) {
				continue
			}
			matched = append(matched, it)
		}
		if len(matched) >= min {
			return true, fmt.Sprintf("matched=%d", len(matched)), nil
		}
		return false, fmt.Sprintf("matched=%d want>=%d", len(matched), min), nil
	})
	if err != nil {
		return matched, err
	}
	return matched, nil
}

// NotificationUnreadCount 取 inbox 未读数（GET /notifications/unread-count，免角色限流）。
func NotificationUnreadCount(ctx context.Context, actor *Actor) (int64, error) {
	resp, err := actor.Do(ctx, RequestSpec{Method: http.MethodGet, Path: "/api/v1/notifications/unread-count", GlobalRateLimitOnly: true})
	if err != nil {
		return 0, err
	}
	if err := CheckStatus(resp, http.StatusOK); err != nil {
		return 0, fmt.Errorf("inbox 未读数: %w", err)
	}
	var out struct {
		UnreadCount int64 `json:"unread_count"`
	}
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		return 0, err
	}
	return out.UnreadCount, nil
}

// MarkNotificationRead 单条置已读（204 无体）。
func MarkNotificationRead(ctx context.Context, actor *Actor, id string) error {
	resp, err := actor.Do(ctx, RequestSpec{Method: http.MethodPost, Path: "/api/v1/notifications/" + id + "/read", BusinessID: id})
	if err != nil {
		return err
	}
	if err := CheckStatus(resp, http.StatusNoContent); err != nil {
		return err
	}
	return CheckNoBody(resp)
}

// MarkAllNotificationsRead 全部置已读（204 无体）。
func MarkAllNotificationsRead(ctx context.Context, actor *Actor) error {
	resp, err := actor.Do(ctx, RequestSpec{Method: http.MethodPost, Path: "/api/v1/notifications/read-all"})
	if err != nil {
		return err
	}
	if err := CheckStatus(resp, http.StatusNoContent); err != nil {
		return err
	}
	return CheckNoBody(resp)
}

// ConversationItem 是 GET /conversations 响应行（N39）。
type ConversationItem struct {
	ConversationID string  `json:"conversation_id"`
	PeerUserID     string  `json:"peer_user_id"`
	PeerName       string  `json:"peer_name"`
	PeerRole       string  `json:"peer_role"`
	LastMessage    *string `json:"last_message"`
	LastMessageAt  *string `json:"last_message_at"`
	UnreadCount    int64   `json:"unread_count"`
}

// ListConversations 拉取当前 Actor 会话列表（游标分页）。
func ListConversations(ctx context.Context, actor *Actor, cursor string, limit int) ([]ConversationItem, string, error) {
	path := fmt.Sprintf("/api/v1/conversations?limit=%d", limit)
	if cursor != "" {
		path += "&cursor=" + url.QueryEscape(cursor)
	}
	resp, err := actor.Do(ctx, RequestSpec{Method: http.MethodGet, Path: path})
	if err != nil {
		return nil, "", err
	}
	if err := CheckStatus(resp, http.StatusOK); err != nil {
		return nil, "", fmt.Errorf("会话列表: %w", err)
	}
	var out struct {
		Items      []ConversationItem `json:"items"`
		NextCursor string             `json:"next_cursor"`
	}
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		return nil, "", fmt.Errorf("解码会话列表: %w", err)
	}
	for _, item := range out.Items {
		if err := validateOptionalUTCField("conversation last_message_at", item.LastMessageAt); err != nil {
			return nil, "", err
		}
	}
	return out.Items, out.NextCursor, nil
}

// ConversationMessage 是会话历史行（N26）。
type ConversationMessage struct {
	ConversationID string `json:"conversation_id"`
	Seq            uint64 `json:"seq"`
	Kind           string `json:"kind"`
	Payload        any    `json:"payload"`
	ClientMsgID    string `json:"client_msg_id"`
	SenderID       string `json:"sender_id"`
	SentAt         string `json:"sent_at"`
}

// ConversationMessages 拉取会话历史（seq 升序，游标=上页末 seq）。
func ConversationMessages(ctx context.Context, actor *Actor, convID, cursor string, limit int) ([]ConversationMessage, string, error) {
	path := fmt.Sprintf("/api/v1/conversations/%s/messages?limit=%d", convID, limit)
	if cursor != "" {
		path += "&cursor=" + url.QueryEscape(cursor)
	}
	resp, err := actor.Do(ctx, RequestSpec{Method: http.MethodGet, Path: path, BusinessID: convID})
	if err != nil {
		return nil, "", err
	}
	if err := CheckStatus(resp, http.StatusOK); err != nil {
		return nil, "", fmt.Errorf("会话历史: %w", err)
	}
	var out struct {
		Items      []ConversationMessage `json:"items"`
		NextCursor string                `json:"next_cursor"`
	}
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		return nil, "", fmt.Errorf("解码会话历史: %w", err)
	}
	for _, item := range out.Items {
		if err := CheckISO8601UTC(item.SentAt); err != nil {
			return nil, "", fmt.Errorf("message sent_at: %w", err)
		}
	}
	return out.Items, out.NextCursor, nil
}

// ConversationUnreadCount 取会话维度未读数（GET /conversations/unread-count，免角色限流）。
func ConversationUnreadCount(ctx context.Context, actor *Actor) (int64, error) {
	resp, err := actor.Do(ctx, RequestSpec{Method: http.MethodGet, Path: "/api/v1/conversations/unread-count", GlobalRateLimitOnly: true})
	if err != nil {
		return 0, err
	}
	if err := CheckStatus(resp, http.StatusOK); err != nil {
		return 0, fmt.Errorf("会话未读数: %w", err)
	}
	var out struct {
		UnreadCount int64 `json:"unread_count"`
	}
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		return 0, err
	}
	return out.UnreadCount, nil
}

// ConversationRead 上报会话已读位点（204 无体，N42 单调推进）。
func ConversationRead(ctx context.Context, actor *Actor, convID string, lastReadSeq uint64) error {
	body, _ := json.Marshal(map[string]uint64{"last_read_seq": lastReadSeq})
	resp, err := actor.Do(ctx, RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/conversations/" + convID + "/read", Body: body,
		Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: convID,
	})
	if err != nil {
		return err
	}
	if err := CheckStatus(resp, http.StatusNoContent); err != nil {
		return err
	}
	return CheckNoBody(resp)
}

func FindNotificationByRef(items []InboxItem, typeID, refID string) *InboxItem {
	for i := range items {
		if items[i].Type == typeID && items[i].RefID != nil && *items[i].RefID == refID {
			return &items[i]
		}
	}
	return nil
}

// FindConversation 在会话列表中按 conversation_id 精确定位（不做全局计数）。
func FindConversation(items []ConversationItem, convID string) *ConversationItem {
	for i := range items {
		if items[i].ConversationID == convID {
			return &items[i]
		}
	}
	return nil
}
