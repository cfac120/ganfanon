package webrender

import (
	"context"
	"net/url"

	"github.com/cfac120/ganfanon/pkg/jwtx"
)

// sourcingRowJSON 覆盖内部视角与 supplier 白名单两种形态。
type sourcingRowJSON struct {
	ID              string   `json:"id"`
	Status          string   `json:"status"`
	Deadline        string   `json:"deadline"`
	Categories      []string `json:"categories"`
	QualityStandard int64    `json:"quality_standard"`
	BidSubmitted    bool     `json:"bid_submitted"`
	SelectedAt      string   `json:"selected_at"`
	SupplierID      string   `json:"supplier_id"`
	CreatedAt       string   `json:"created_at"`
	OrderID         string   `json:"order_id"`
	SalesID         string   `json:"sales_id"`
	QuoteCount      int64    `json:"quote_count"`
}

func (r sourcingRowJSON) view(internal bool) SourcingListItem {
	item := SourcingListItem{
		ID: r.ID, Status: r.Status, Deadline: r.Deadline, Categories: r.Categories,
		QualityStandard: r.QualityStandard, BidSubmitted: r.BidSubmitted,
		SelectedAt: r.SelectedAt, SupplierID: r.SupplierID, InternalView: internal,
	}
	if internal {
		item.CreatedAt, item.OrderID, item.SalesID, item.QuoteCount = r.CreatedAt, r.OrderID, r.SalesID, r.QuoteCount
	}
	return item
}

func fetchSourcingList(ctx context.Context, pc *PageContext) error {
	var raw struct {
		listEnvelope
		Items []sourcingRowJSON `json:"items"`
	}
	if err := fetchJSON(ctx, pc, "sourcing-svc", "/api/v1/sourcing", pc.Query, &raw); err != nil {
		return err
	}
	internal := isInternalRole(pc.Role)
	data := SourcingListData{Pagination: raw.view(), Items: make([]SourcingListItem, 0, len(raw.Items))}
	for _, it := range raw.Items {
		data.Items = append(data.Items, it.view(internal))
	}
	pc.Page = data
	return nil
}

func fetchSourcingDetail(ctx context.Context, pc *PageContext) error {
	var raw struct {
		sourcingRowJSON
		Items []SourcingItemView `json:"items"`
		Bids  []BidView          `json:"bids"`
		Top3  []BidView          `json:"top3"`
		Bid   *BidView           `json:"bid"`
	}
	if err := fetchJSON(ctx, pc, "sourcing-svc", pc.Request.URL.Path, nil, &raw); err != nil {
		return err
	}
	internal := isInternalRole(pc.Role)
	data := SourcingDetailData{
		SourcingListItem: raw.view(internal),
		Items:            raw.Items, Bids: raw.Bids, Top3: raw.Top3, Bid: raw.Bid,
		QuoteCount: raw.QuoteCount, InternalView: internal,
	}
	// 仅 SA 可取 manual 候选名录；销售与 admin 的只读详情不得触发 SA 端点。
	if pc.Role == jwtx.RoleSeniorAdmin && raw.QuoteCount < 3 {
		var roster struct {
			Items []SupplierOption `json:"items"`
		}
		if err := fetchJSON(ctx, pc, "sourcing-svc", "/api/v1/sourcing/suppliers", url.Values{"page_size": {"100"}}, &roster); err != nil {
			return err
		}
		data.ManualRoster = roster.Items
	}
	pc.Page = data
	return nil
}

func fetchBidList(ctx context.Context, pc *PageContext) error {
	var raw struct {
		listEnvelope
		Items []BidView `json:"items"`
	}
	if err := fetchJSON(ctx, pc, "sourcing-svc", "/api/v1/sourcing/bids", pc.Query, &raw); err != nil {
		return err
	}
	pc.Page = BidListData{Items: raw.Items, Pagination: raw.view()}
	return nil
}
