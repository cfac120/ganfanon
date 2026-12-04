package webrender

import (
	"context"
	"net/url"
	"strconv"
	"sync"

	"golang.org/x/sync/errgroup"
)

func fetchAdminCustomers(ctx context.Context, pc *PageContext) error {
	var raw struct {
		listEnvelope
		Items []CustomerRow `json:"items"`
	}
	if err := fetchJSON(ctx, pc, "user-svc", "/api/v1/admin/customers", pc.Query, &raw); err != nil {
		return err
	}
	pc.Page = CustomerListData{Items: raw.Items, Pagination: raw.view()}
	return nil
}

// orderStatuses 是 OR1 的十态（AD52：客户详情逐状态读 total，不新增统计端点）。
var orderStatuses = []string{
	"PENDING", "CONFIRMED", "SOURCING", "SOURCING_REVIEW", "SUPPLIER_SELECTED",
	"IN_PRODUCTION", "QC_PASSED", "SHIPPED", "COMPLETED", "CANCELLED",
}

func fetchAdminCustomerDetail(ctx context.Context, pc *PageContext) error {
	id := pathParam(pc)
	var customer CustomerRow
	counts := make([]OrderStatusCount, len(orderStatuses))

	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(5)
	g.Go(func() error {
		return fetchJSON(gctx, pc, "user-svc", pc.Request.URL.Path, nil, &customer)
	})
	for i, status := range orderStatuses {
		g.Go(func() error {
			var env listEnvelope
			q := url.Values{"customer_id": {id}, "status": {status}, "page_size": {"1"}}
			if err := fetchJSON(gctx, pc, "order-svc", "/api/v1/orders", q, &env); err != nil {
				return err
			}
			counts[i] = OrderStatusCount{Status: status, Total: env.Total}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return err
	}
	pc.Page = CustomerDetailData{CustomerRow: customer, StatusCounts: counts}
	return nil
}

func fetchAdminSuppliers(ctx context.Context, pc *PageContext) error {
	var raw struct {
		listEnvelope
		Items []SupplierRow `json:"items"`
	}
	// 按 supplier_id 归并竞标统计；缺行补全零，只有 stats 请求失败才显示加载失败。
	var stats struct {
		Items []struct {
			SupplierID string  `json:"supplier_id"`
			TotalBids  int64   `json:"total_bids"`
			Wins       int64   `json:"wins"`
			WinRate    float64 `json:"win_rate"`
		} `json:"items"`
	}
	var statsErr error
	var wg sync.WaitGroup
	wg.Go(func() {
		statsErr = fetchJSON(ctx, pc, "sourcing-svc", "/api/v1/sourcing/suppliers/stats", nil, &stats)
	})
	err := fetchJSON(ctx, pc, "user-svc", "/api/v1/admin/suppliers", pc.Query, &raw)
	wg.Wait()
	if err != nil {
		return err
	}
	data := SupplierListData{Pagination: raw.view(), Items: raw.Items}
	byID := make(map[string]int, len(stats.Items))
	for i, s := range stats.Items {
		byID[s.SupplierID] = i
	}
	for i := range data.Items {
		if statsErr != nil {
			data.Items[i].StatsFailed = true
			continue
		}
		if idx, ok := byID[data.Items[i].UserID]; ok {
			s := stats.Items[idx]
			data.Items[i].TotalBids, data.Items[i].Wins = s.TotalBids, s.Wins
			data.Items[i].WinRate = strconv.FormatFloat(s.WinRate, 'f', -1, 64)
		}
	}
	pc.Page = data
	return nil
}

func fetchAdminSupplierDetail(ctx context.Context, pc *PageContext) error {
	var raw SupplierRow
	categories, err := fetchWithCategories(ctx, pc, func() error {
		return fetchJSON(ctx, pc, "user-svc", pc.Request.URL.Path, nil, &raw)
	})
	if err != nil {
		return err
	}
	pc.Page = SupplierDetailData{SupplierRow: raw, Categories: categories}
	return nil
}

func fetchAdminCoupons(ctx context.Context, pc *PageContext) error {
	g, gctx := errgroup.WithContext(ctx)
	var raw struct {
		listEnvelope
		Items []CouponTemplateRow `json:"items"`
	}
	var stats struct {
		Items []CouponStatsRow `json:"items"`
	}
	var usages struct {
		Items []CouponUsageRow `json:"items"`
	}
	g.Go(func() error {
		return fetchJSON(gctx, pc, "product-svc", "/api/v1/admin/coupon-templates", pc.Query, &raw)
	})
	g.Go(func() error {
		return fetchJSON(gctx, pc, "product-svc", "/api/v1/admin/coupons/stats", nil, &stats)
	})
	g.Go(func() error {
		return fetchJSON(gctx, pc, "product-svc", "/api/v1/admin/coupons/usages", nil, &usages)
	})
	if err := g.Wait(); err != nil {
		return err
	}
	pc.Page = CouponTemplateListData{Items: raw.Items, Pagination: raw.view(), Stats: stats.Items, Usages: usages.Items}
	return nil
}

func fetchAdminEmployees(ctx context.Context, pc *PageContext) error {
	g, gctx := errgroup.WithContext(ctx)
	var raw struct {
		listEnvelope
		Items []EmployeeRow `json:"items"`
	}
	// U18：员工选项响应为 {user_id,name,employee_no}[] 裸数组（非 items 信封）。
	var options []EmployeeOption
	g.Go(func() error {
		return fetchJSON(gctx, pc, "user-svc", "/api/v1/admin/employees", pc.Query, &raw)
	})
	g.Go(func() error {
		return fetchJSON(gctx, pc, "user-svc", "/api/v1/admin/employees/options", url.Values{"role": {"inspector"}}, &options)
	})
	if err := g.Wait(); err != nil {
		return err
	}
	pc.Page = EmployeeListData{Items: raw.Items, Pagination: raw.view(), Inspectors: options}
	return nil
}

func fetchAdminCertificates(ctx context.Context, pc *PageContext) error {
	var raw struct {
		listEnvelope
		Items []CertificateRow `json:"items"`
	}
	if err := fetchJSON(ctx, pc, "user-svc", "/api/v1/admin/certificates", pc.Query, &raw); err != nil {
		return err
	}
	data := CertificateListData{Pagination: raw.view(), Items: make([]CertificateRow, 0, len(raw.Items))}
	for _, it := range raw.Items {
		// active 映射「有效」，不展示吊销时间、不渲染补发按钮（U21①）。
		if it.CertStatus == "active" {
			it.StatusLabel = "有效"
		} else {
			it.StatusLabel = it.CertStatus
		}
		data.Items = append(data.Items, it)
	}
	pc.Page = data
	return nil
}

// fetchAdminOps 取运维页的四组数据；其中死信按 pc.DeadLetterServices（§九 通用约定 ⑥ 的
// {service} 白名单，由组合根注入）逐服务分别拉取。
func fetchAdminOps(ctx context.Context, pc *PageContext) error {
	g, gctx := errgroup.WithContext(ctx)

	var saga struct {
		listEnvelope
		Items []OpsRow `json:"items"`
	}
	var reopen struct {
		Items []OpsRow `json:"items"`
	}
	var stuck struct {
		Items []OpsRow `json:"items"`
	}
	g.Go(func() error {
		return fetchJSON(gctx, pc, "order-svc", "/api/v1/admin/ops/saga-compensations", pc.Query, &saga)
	})
	g.Go(func() error {
		return fetchJSON(gctx, pc, "order-svc", "/api/v1/admin/ops/payment-reopen-exhausted", nil, &reopen)
	})
	g.Go(func() error {
		return fetchJSON(gctx, pc, "order-svc", "/api/v1/admin/ops/stuck-orders", nil, &stuck)
	})

	dlItems := make([][]OpsRow, len(pc.DeadLetterServices))
	dlCursors := make([]string, len(pc.DeadLetterServices))
	for i, svc := range pc.DeadLetterServices {
		g.Go(func() error {
			var raw struct {
				Items      []OpsRow `json:"items"`
				NextCursor string   `json:"next_cursor"`
			}
			// MySQL 四服务用 page/page_size，notify-svc 用 cursor/limit（N34/N37）。
			q := url.Values{"page_size": {"20"}}
			if svc == "notify-svc" {
				q = url.Values{"limit": {"20"}}
			}
			if err := fetchJSON(gctx, pc, svc, "/api/v1/admin/ops/"+svc+"/dead-letters", q, &raw); err != nil {
				return err
			}
			dlItems[i] = raw.Items
			dlCursors[i] = raw.NextCursor
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return err
	}

	data := OpsListData{
		SagaCompensations:      saga.Items,
		SagaPagination:         saga.view(),
		PaymentReopenExhausted: reopen.Items,
		StuckOrders:            stuck.Items,
		DeadLetters:            make(map[string][]OpsRow, len(pc.DeadLetterServices)),
		DeadLetterCursor:       make(map[string]string, len(pc.DeadLetterServices)),
	}
	for i, svc := range pc.DeadLetterServices {
		data.DeadLetters[svc] = dlItems[i]
		data.DeadLetterCursor[svc] = dlCursors[i]
	}
	pc.Page = data
	return nil
}
