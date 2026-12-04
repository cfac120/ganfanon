package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"golang.org/x/sync/errgroup"
)

// upstreamCardError 承载下游业务 envelope 的 code/message：业务错误不得被伪装成
// 网络错误（GW9：连接类归 50200、预算到期归 50400，业务错误保留其 envelope）。
type upstreamCardError struct {
	code    int
	message string
}

func (e *upstreamCardError) Error() string {
	return fmt.Sprintf("dashboard: upstream business error [%d] %s", e.code, e.message)
}

// Supplier 渲染供应商 Portal Dashboard（GW7 / SP4–SP7），走 REST、不经管理后台 gRPC 路径。
//
// 全部调用共享调用方为整个入站 SSR 页面派生的同一个 ctx（含 UPSTREAM_TIMEOUT 剩余预算
// 与入口取消），**不另开第二份总预算**。sourcing 与 order 两组并行，sourcing 组内两次
// 调用也并行；任一组失败只让该组指标显示 "—"，另一组照常。
func (a *Aggregator) Supplier(ctx context.Context, bearer string) SupplierView {
	var view SupplierView
	var g errgroup.Group

	g.Go(func() error {
		var pending, won int64
		var sg errgroup.Group
		sg.Go(func() error {
			// SP4 待报价数：status=OPEN & bid_submitted=false 的 total。
			n, err := a.fetchTotal(ctx, bearer, "sourcing-svc", "/api/v1/sourcing", url.Values{
				"status": {"OPEN"}, "bid_submitted": {"false"}, "page_size": {"1"},
			})
			if err != nil {
				return err
			}
			pending = n
			return nil
		})
		sg.Go(func() error {
			// SP5 中标数：必须带 win=true，否则会把他人中标的受邀竞价计入；
			// 以 sourcing_requests 为准，含无报价 manual 中标。
			n, err := a.fetchTotal(ctx, bearer, "sourcing-svc", "/api/v1/sourcing", url.Values{
				"status": {"SUPPLIER_SELECTED"}, "win": {"true"}, "page_size": {"1"},
			})
			if err != nil {
				return err
			}
			won = n
			return nil
		})
		if err := sg.Wait(); err != nil {
			view.SourcingError = cardErrorFrom(err)
			return nil
		}
		view.PendingQuotes, view.WonAuctions = pending, won
		return nil
	})

	g.Go(func() error {
		// SP6：三个在产/待运状态以重复 status 参数一次取 total，
		// 身份范围由 order-svc 按终端 JWT 过滤（供应商仅见自身订单）。
		n, err := a.fetchTotal(ctx, bearer, "order-svc", "/api/v1/orders", url.Values{
			"status": {"IN_PRODUCTION", "QC_PASSED", "SHIPPED"}, "page_size": {"1"},
		})
		if err != nil {
			view.OrderError = cardErrorFrom(err)
			return nil
		}
		view.ActiveOrders = n
		return nil
	})

	_ = g.Wait()
	return view
}

// fetchTotal 取列表端点分页信封的 total（GC23：total 为筛选后计数，与页大小无关）。
func (a *Aggregator) fetchTotal(ctx context.Context, bearer, service, path string, query url.Values) (int64, error) {
	resp, err := a.rest.Fetch(ctx, service, http.MethodGet, path, bearer, query)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxDashboardBodyBytes+1))
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return 0, fmt.Errorf("%w: %w", apperr.ErrStatusGatewayTimeout, err)
		}
		return 0, fmt.Errorf("dashboard: read %s body: %w", service, err)
	}
	if int64(len(body)) > maxDashboardBodyBytes {
		return 0, fmt.Errorf("dashboard: %s response body exceeds limit", service)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		var env apperr.ErrorResponse
		if json.Unmarshal(body, &env) == nil && env.Code != 0 {
			return 0, &upstreamCardError{code: env.Code, message: env.Message}
		}
		return 0, &upstreamCardError{code: apperr.ErrInternal.Code, message: apperr.ErrInternal.Message}
	}
	var payload struct {
		Total int64 `json:"total"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return 0, fmt.Errorf("dashboard: decode %s list envelope: %w", service, err)
	}
	return payload.Total, nil
}

// cardErrorFrom 把出站错误归一为卡片 _error：业务 envelope 原样保留 code/message，
// 连接类与预算到期沿用 RESTClient 已映射的 50200 / 50400。
func cardErrorFrom(err error) *CardError {
	if biz, ok := errors.AsType[*upstreamCardError](err); ok && biz != nil {
		return &CardError{Code: biz.code, Message: biz.message}
	}
	if ae, ok := apperr.As(err); ok {
		return &CardError{Code: ae.Code, Message: ae.Message}
	}
	return &CardError{Code: apperr.ErrInternal.Code, Message: apperr.ErrInternal.Message}
}
