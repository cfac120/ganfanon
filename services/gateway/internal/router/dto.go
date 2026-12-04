package router

import (
	"encoding/json"
	"maps"
	"slices"

	"github.com/cfac120/ganfanon/services/gateway/internal/auditlog"
	"github.com/cfac120/ganfanon/services/gateway/internal/dashboard"
	"github.com/cfac120/ganfanon/services/gateway/internal/webrender"
)

// AdminViewToDTO 是管理后台 Dashboard 展示适配（不搬业务逻辑）。
func AdminViewToDTO(v dashboard.AdminView) *webrender.DashboardPageData {
	out := &webrender.DashboardPageData{
		Cards:      make([]webrender.DashboardCard, 0, 5),
		Regions:    make([]webrender.DashboardRegionRow, 0, len(v.Regions)),
		Categories: make([]webrender.DashboardCategoryRow, 0, len(v.OrderCategories)+len(v.ProductCategories)),
	}
	for _, card := range dashboard.CardEntries {
		out.Cards = append(out.Cards, webrender.DashboardCard{
			Name: card.Name, Degraded: v.Degraded[card.Name], Fields: dashboardCardFields(card.Raw(v.Cards)),
		})
	}
	for _, r := range v.Regions {
		out.Regions = append(out.Regions, webrender.DashboardRegionRow{
			RegionID: r.RegionID, RegionName: r.RegionName, OrderCount: r.OrderCount,
			TotalAmount: r.TotalAmount, Currency: r.CurrencyCode,
		})
	}
	for _, c := range v.OrderCategories {
		out.Categories = append(out.Categories, webrender.DashboardCategoryRow{
			Code: c.Code, Name: c.Name, OrderCount: c.OrderCount, TotalAmount: c.TotalAmount, Currency: c.CurrencyCode,
		})
	}
	for _, c := range v.ProductCategories {
		out.Categories = append(out.Categories, webrender.DashboardCategoryRow{Code: c.Code, Name: c.Name, Count: c.Count})
	}
	return out
}

func dashboardCardFields(raw json.RawMessage) []webrender.DashboardField {
	var values map[string]json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &values) != nil {
		return nil
	}
	fields := make([]webrender.DashboardField, 0, len(values))
	for _, key := range slices.Sorted(maps.Keys(values)) {
		value := string(values[key])
		var text string
		if json.Unmarshal(values[key], &text) == nil {
			value = text
		}
		fields = append(fields, webrender.DashboardField{Label: key, Value: value})
	}
	return fields
}

// AuditPageToDTO 是审计查询页展示适配。
func AuditPageToDTO(p auditlog.Page) *webrender.AuditPageData {
	out := &webrender.AuditPageData{
		Total: p.Total, Page: p.Page, PageSize: p.PageSize,
		Items: make([]webrender.AuditRow, 0, len(p.Items)),
	}
	for _, it := range p.Items {
		out.Items = append(out.Items, webrender.AuditRow{
			Timestamp: it.Timestamp, Service: it.Service, UserID: it.UserID, Action: it.Action,
			Resource: it.Resource, Result: it.Result, TraceID: it.TraceID,
		})
	}
	return out
}
