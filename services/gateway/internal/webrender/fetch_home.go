package webrender

import (
	"context"
	"net/url"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"golang.org/x/sync/errgroup"
)

func fetchHome(ctx context.Context, pc *PageContext) error {
	data := HomeData{Authenticated: pc.AccessToken != ""}
	g, gctx := errgroup.WithContext(ctx)

	var products struct {
		Items []productRowJSON `json:"items"`
	}
	g.Go(func() error {
		return fetchJSON(gctx, pc, "product-svc", "/api/v1/products", url.Values{"sort": {"newest"}, "limit": {"8"}}, &products)
	})

	var promos struct {
		Items []PromotionItem `json:"items"`
	}
	g.Go(func() error {
		return fetchJSON(gctx, pc, "product-svc", "/api/v1/promotions", nil, &promos)
	})

	var coupons []CouponView
	var inbox struct {
		Items []NotificationItem `json:"items"`
	}
	var inboxUnread, sessionUnread struct {
		UnreadCount int64 `json:"unread_count"`
	}
	// 有效 customer 身份才追加认证区块；匿名整块省略。
	authedCustomer := pc.Role == jwtx.RoleCustomer && pc.AccessToken != ""
	if authedCustomer {
		g.Go(func() error {
			return fetchJSON(gctx, pc, "product-svc", "/api/v1/coupons/available", nil, &coupons)
		})
		g.Go(func() error {
			return fetchJSON(gctx, pc, "notify-svc", "/api/v1/notifications", url.Values{"limit": {"5"}}, &inbox)
		})
		g.Go(func() error {
			return fetchJSON(gctx, pc, "notify-svc", "/api/v1/notifications/unread-count", nil, &inboxUnread)
		})
		g.Go(func() error {
			return fetchJSON(gctx, pc, "notify-svc", "/api/v1/conversations/unread-count", nil, &sessionUnread)
		})
	}
	if err := g.Wait(); err != nil {
		return err
	}
	for _, it := range products.Items {
		data.Products = append(data.Products, it.view())
	}
	data.Promotions = promos.Items
	if authedCustomer {
		data.Coupons = coupons
		data.Notifications = inbox.Items
		data.InboxUnread, data.SessionUnread = inboxUnread.UnreadCount, sessionUnread.UnreadCount
	}
	pc.Page = data
	return nil
}
