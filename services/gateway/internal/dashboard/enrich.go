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

// cardNames 是五个卡片的固定键名，与 CardSet 的 JSON tag 逐字一致。
var cardNames = []string{"order", "user", "product", "payment", "sourcing"}

// EnrichForSSR 只产出展示增量，**不改写 JSON 原始卡片**（GW6 渲染附带两项取数义务）：
//
//	① by_region[].region_id 以上游 uint32 原值做值域校验后取区域名（LO1：禁先窄化 int8，
//	   否则 264 会被截断成 8 而蒙混过关）；脏值 WARN 跳过该行，不致整卡失败。
//	② 品类 code 经 product-svc GET /api/v1/categories 映射显示名，沿用调用方传入的页面
//	   ctx 及其剩余预算；取数失败回退 code，不把整卡置失败。
//
// User 的 region_distribution 上游已按区域名返回，不二次映射。
func (a *Aggregator) EnrichForSSR(ctx context.Context, bearer string, cards CardSet) AdminView {
	view := AdminView{Cards: cards, Degraded: make(map[string]bool, len(cardNames))}
	for i, name := range cardNames {
		view.Degraded[name] = cardErrorAt(cards, i) != nil
	}

	if len(cards.Order) > 0 {
		var resp orderv1.GetOrderStatsResponse
		if err := protojson.Unmarshal(cards.Order, &resp); err != nil {
			logger.LFromContext(ctx).Warn("dashboard: decode order card for SSR failed", zap.Error(err))
		} else {
			for _, row := range resp.GetByRegion() {
				// 先按 int 值域校验 uint32 原值，再取名——绝不先转 int8。
				id := int(row.GetRegionId())
				regionName, err := locale.RegionNameInt(id)
				if err != nil {
					logger.LFromContext(ctx).Warn("dashboard: skip dirty region_id in order stats",
						zap.Uint32("region_id", row.GetRegionId()), zap.Error(err))
					continue
				}
				view.Regions = append(view.Regions, RegionRow{
					RegionID: row.GetRegionId(), RegionName: regionName, OrderCount: row.GetOrderCount(),
					TotalAmount: row.GetTotalAmount().GetAmount(), CurrencyCode: row.GetTotalAmount().GetCurrencyCode(),
				})
			}
			for _, row := range resp.GetByCategory() {
				view.OrderCategories = append(view.OrderCategories, CategoryRow{
					Code: row.GetCategory(), Name: row.GetCategory(), OrderCount: row.GetOrderCount(),
					TotalAmount: row.GetTotalAmount().GetAmount(), CurrencyCode: row.GetTotalAmount().GetCurrencyCode(),
				})
			}
		}
	}

	if len(cards.Product) > 0 {
		var resp productv1.GetProductStatsResponse
		if err := protojson.Unmarshal(cards.Product, &resp); err != nil {
			logger.LFromContext(ctx).Warn("dashboard: decode product card for SSR failed", zap.Error(err))
		} else {
			for code, count := range resp.GetCategoryDistribution() {
				view.ProductCategories = append(view.ProductCategories, CategoryCount{Code: code, Name: code, Count: count})
			}
			// map 遍历无序：按 code 排序保证 SSR 输出确定。
			slices.SortFunc(view.ProductCategories, func(x, y CategoryCount) int {
				if x.Code < y.Code {
					return -1
				}
				if x.Code > y.Code {
					return 1
				}
				return 0
			})
		}
	}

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

func cardErrorAt(cards CardSet, i int) *CardError {
	return []*CardError{cards.OrderError, cards.UserError, cards.ProductError, cards.PaymentError, cards.SourcingError}[i]
}

// fetchCategoryNames 以终端用户 JWT 调 product-svc 材质名录（该端点 name 按登录者 language 选取）。
// 失败只 WARN 并返回空表，调用方回退 code——品类名缺失不得让整卡降级。
func (a *Aggregator) fetchCategoryNames(ctx context.Context, bearer string) map[string]string {
	resp, err := a.rest.Fetch(ctx, "product-svc", http.MethodGet, "/api/v1/categories", bearer, nil)
	if err != nil {
		logger.LFromContext(ctx).Warn("dashboard: fetch categories failed, falling back to code", zap.Error(err))
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		logger.LFromContext(ctx).Warn("dashboard: read categories body failed", zap.Error(err))
		return nil
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		logger.LFromContext(ctx).Warn("dashboard: categories returned non-2xx", zap.Int("status", resp.StatusCode))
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