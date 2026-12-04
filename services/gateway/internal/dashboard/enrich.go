package dashboard

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"

	"github.com/cfac120/ganfanon/pkg/locale"
	"github.com/cfac120/ganfanon/pkg/logger"
	orderv1 "github.com/cfac120/ganfanon/proto/gen/go/order/v1"
	productv1 "github.com/cfac120/ganfanon/proto/gen/go/product/v1"
	"go.uber.org/zap"
	"google.golang.org/protobuf/encoding/protojson"
)

// EnrichForSSR 只产出展示增量，**不改写 JSON 原始卡片**（GW6 渲染附带两项取数义务）：
//
//	① by_region[].region_id 以上游 uint32 原值做值域校验后取区域名（LO1：禁先窄化 int8，
//	   否则 264 会被截断成 8 而蒙混过关）；脏值 WARN 跳过该行，不致整卡失败。
//	② 品类 code 经 product-svc GET /api/v1/categories 映射显示名，沿用调用方传入的页面
//	   ctx 及其剩余预算；取数失败回退 code，不把整卡置失败。
//
// User 的 region_distribution 上游已按区域名返回，不二次映射。
func (a *Aggregator) EnrichForSSR(ctx context.Context, bearer string, cards CardSet) AdminView {
	view := AdminView{Cards: cards, Degraded: make(map[string]bool, len(CardEntries))}
	for _, card := range CardEntries {
		view.Degraded[card.Name] = card.Error(cards) != nil
	}

	view.Regions, view.OrderCategories = enrichOrderCard(ctx, cards.Order)
	view.ProductCategories = enrichProductCard(ctx, cards.Product)

	names := a.fetchCategoryNames(ctx, bearer)
	for i := range view.OrderCategories {
		if name, ok := names[view.OrderCategories[i].Code]; ok {
			view.OrderCategories[i].Name = name
		}
	}
	for i := range view.ProductCategories {
		if name, ok := names[view.ProductCategories[i].Code]; ok {
			view.ProductCategories[i].Name = name
		}
	}
	return view
}

// enrichOrderCard 解出订单卡的 by_region 与 by_category 展示行。
// 空卡或解码失败只 WARN 并返回空行集（不致整卡失败）；region_id 先按 int 值域校验 uint32
// 原值再取名（LO1：禁先窄化 int8，否则 264 会被截断成 8 而蒙混过关），脏值行 WARN 跳过。
func enrichOrderCard(ctx context.Context, raw json.RawMessage) ([]RegionRow, []CategoryRow) {
	if len(raw) == 0 {
		return nil, nil
	}
	var resp orderv1.GetOrderStatsResponse
	if err := protojson.Unmarshal(raw, &resp); err != nil {
		logger.LFromContext(ctx).Warn("dashboard: decode order card for SSR failed", zap.Error(err))
		return nil, nil
	}
	var regions []RegionRow
	for _, row := range resp.GetByRegion() {
		// 先按 int 值域校验 uint32 原值，再取名——绝不先转 int8。
		id := int(row.GetRegionId())
		regionName, err := locale.RegionNameInt(id)
		if err != nil {
			logger.LFromContext(ctx).Warn("dashboard: skip dirty region_id in order stats",
				zap.Uint32("region_id", row.GetRegionId()), zap.Error(err))
			continue
		}
		regions = append(regions, RegionRow{
			RegionID: row.GetRegionId(), RegionName: regionName, OrderCount: row.GetOrderCount(),
			TotalAmount: row.GetTotalAmount().GetAmount(), CurrencyCode: row.GetTotalAmount().GetCurrencyCode(),
		})
	}
	var categories []CategoryRow
	for _, row := range resp.GetByCategory() {
		categories = append(categories, CategoryRow{
			Code: row.GetCategory(), Name: row.GetCategory(), OrderCount: row.GetOrderCount(),
			TotalAmount: row.GetTotalAmount().GetAmount(), CurrencyCode: row.GetTotalAmount().GetCurrencyCode(),
		})
	}
	return regions, categories
}

// enrichProductCard 解出商品卡的品类分布，并按 code 排序保证 SSR 输出确定（map 遍历无序）。
// 空卡或解码失败只 WARN 并返回空。
func enrichProductCard(ctx context.Context, raw json.RawMessage) []CategoryCount {
	if len(raw) == 0 {
		return nil
	}
	var resp productv1.GetProductStatsResponse
	if err := protojson.Unmarshal(raw, &resp); err != nil {
		logger.LFromContext(ctx).Warn("dashboard: decode product card for SSR failed", zap.Error(err))
		return nil
	}
	var counts []CategoryCount
	for code, count := range resp.GetCategoryDistribution() {
		counts = append(counts, CategoryCount{Code: code, Name: code, Count: count})
	}
	slices.SortFunc(counts, func(x, y CategoryCount) int {
		if x.Code < y.Code {
			return -1
		}
		if x.Code > y.Code {
			return 1
		}
		return 0
	})
	return counts
}

const (
	maxDashboardBodyBytes = 16 << 20
	drainErrorCapBytes    = 4096
)

// fetchCategoryNames 以终端用户 JWT 调 product-svc 材质名录（该端点 name 按登录者 language 选取）。
// 失败只 WARN 并返回空表，调用方回退 code——品类名缺失不得让整卡降级。
func (a *Aggregator) fetchCategoryNames(ctx context.Context, bearer string) map[string]string {
	resp, err := a.rest.Fetch(ctx, "product-svc", http.MethodGet, "/api/v1/categories", bearer, nil)
	if err != nil {
		logger.LFromContext(ctx).Warn("dashboard: fetch categories failed, falling back to code", zap.Error(err))
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, drainErrorCapBytes))
		logger.LFromContext(ctx).Warn("dashboard: categories returned non-2xx", zap.Int("status", resp.StatusCode))
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxDashboardBodyBytes+1))
	if err != nil {
		logger.LFromContext(ctx).Warn("dashboard: read categories body failed", zap.Error(err))
		return nil
	}
	if int64(len(body)) > maxDashboardBodyBytes {
		logger.LFromContext(ctx).Warn("dashboard: categories body exceeds limit")
		return nil
	}
	// §9.2：响应为扁平 {id, code, name} 列表，无 children / level。
	var items []struct {
		Code string `json:"code"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal(body, &items); err != nil {
		logger.LFromContext(ctx).Warn("dashboard: decode categories failed", zap.Error(err))
		return nil
	}
	names := make(map[string]string, len(items))
	for _, it := range items {
		if it.Code != "" && it.Name != "" {
			names[it.Code] = it.Name
		}
	}
	return names
}
