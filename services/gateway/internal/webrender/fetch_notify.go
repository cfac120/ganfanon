package webrender

import (
	"context"
)

func fetchNotifications(ctx context.Context, pc *PageContext) error {
	var raw struct {
		Items      []NotificationItem `json:"items"`
		NextCursor string             `json:"next_cursor"`
	}
	if err := fetchJSON(ctx, pc, "notify-svc", "/api/v1/notifications", pc.Query, &raw); err != nil {
		return err
	}
	pc.Page = NotificationListData{
		Items: raw.Items, NextCursor: raw.NextCursor,
		Type: pc.Query.Get("type"), CreatedFrom: pc.Query.Get("created_from"), CreatedTo: pc.Query.Get("created_to"),
	}
	return nil
}

func fetchConversations(ctx context.Context, pc *PageContext) error {
	var raw struct {
		Items      []ConversationItem `json:"items"`
		NextCursor string             `json:"next_cursor"`
	}
	if err := fetchJSON(ctx, pc, "notify-svc", "/api/v1/conversations", pc.Query, &raw); err != nil {
		return err
	}
	pc.Page = ConversationListData{Items: raw.Items, NextCursor: raw.NextCursor}
	return nil
}
