package webrender

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/locale"
	"github.com/cfac120/ganfanon/pkg/logger"
	"go.uber.org/zap"
)

// maxUpstreamBodyBytes 限制 SSR 主动取数单次上游响应体上限（16MiB），防止异常超大响应耗尽网关堆内存。
const maxUpstreamBodyBytes = 16 << 20

// fetchJSON 是所有主动取数的共用出口：沿用调用方传入的页面 ctx（含 UPSTREAM_TIMEOUT
// 剩余预算与入口取消），检查业务状态、关闭 body，再解码到页面 DTO。
// 业务错误保留其 envelope 的 code/message，不伪装成网络错误（GW9）。
func fetchJSON(ctx context.Context, pc *PageContext, service, path string, query url.Values, out any) error {
	if pc.Fetch == nil {
		return fmt.Errorf("webrender: PageContext.Fetch is nil")
	}
	resp, err := pc.Fetch.Fetch(ctx, service, http.MethodGet, path, pc.AccessToken, query)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxUpstreamBodyBytes+1))
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("%w: %w", apperr.ErrStatusGatewayTimeout, err)
		}
		return fmt.Errorf("webrender: read %s body: %w", service, err)
	}
	if int64(len(body)) > maxUpstreamBodyBytes {
		return fmt.Errorf("webrender: %s response body exceeds limit", service)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		var env apperr.ErrorResponse
		if json.Unmarshal(body, &env) == nil && env.Code != 0 {
			return &apperr.AppError{Code: env.Code, Message: env.Message, HTTPStatus: apperr.HTTPStatus(env.Code)}
		}
		e := apperr.ErrServiceUnavailable
		return &e
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("webrender: decode %s response: %w", service, err)
	}
	return nil
}

// pathParam 取实际请求路径的最后一段（详情页的 {id} / {payment_no}）。
func pathParam(pc *PageContext) string {
	if pc.Request == nil {
		return ""
	}
	segs := strings.Split(strings.Trim(pc.Request.URL.Path, "/"), "/")
	return segs[len(segs)-1]
}

// listEnvelope 是 GC23 分页信封。
type listEnvelope struct {
	Total    int64 `json:"total"`
	Page     int   `json:"page"`
	PageSize int   `json:"page_size"`
}

func (e listEnvelope) view() PaginationView {
	return PaginationView(e)
}

// fetchCurrentUser 是 FE12 的公共取数：U23 全 15 字段，每请求恰一次。
func fetchCurrentUser(ctx context.Context, pc *PageContext) error {
	var raw struct {
		UserID             string `json:"user_id"`
		Email              string `json:"email"`
		Name               string `json:"name"`
		Role               string `json:"role"`
		Language           string `json:"language"`
		Country            string `json:"country"`
		RegionID           int    `json:"region_id"`
		RegionName         string `json:"region_name"`
		Status             string `json:"status"`
		MustChangePassword bool   `json:"must_change_password"`
		SalesID            string `json:"sales_id"`
		CertID             string `json:"cert_id"`
		CertStatus         string `json:"cert_status"`
		CertIssuedAt       string `json:"cert_issued_at"`
		CreatedAt          string `json:"created_at"`
	}
	if err := fetchJSON(ctx, pc, "user-svc", "/api/v1/users/me", nil, &raw); err != nil {
		return err
	}
	regionName := raw.RegionName
	if regionName == "" {
		if name, err := locale.RegionNameInt(raw.RegionID); err == nil {
			regionName = name
		}
	}
	pc.CurrentUser = &CurrentUserPageData{
		UserID: raw.UserID, Email: raw.Email, Name: raw.Name, Role: raw.Role,
		Language: raw.Language, Country: raw.Country, RegionID: raw.RegionID, RegionName: regionName,
		Status: raw.Status, MustChangePassword: raw.MustChangePassword, SalesID: raw.SalesID,
		CertID: raw.CertID, CertStatus: raw.CertStatus, CertIssuedAt: raw.CertIssuedAt, CreatedAt: raw.CreatedAt,
	}
	return nil
}

func fetchCategories(ctx context.Context, pc *PageContext) []CategoryOption {
	var items []CategoryOption
	// 材质名录失败不拖垮整页：记录 WARN 后下拉退化为空，模板按 code 显示。
	if err := fetchJSON(ctx, pc, "product-svc", "/api/v1/categories", nil, &items); err != nil {
		logger.LFromContext(ctx).Warn("webrender: fetch categories failed, falling back to empty", zap.Error(err))
		return nil
	}
	return items
}

// fetchWithCategories 让材质名录与主数据并行取数：名录失败只 WARN、下拉退化为空，不影响主数据；
// 主数据失败则原样返回错误（由渲染错误页承接）。返回的 categories 在 main 返回后读取是安全的。
func fetchWithCategories(ctx context.Context, pc *PageContext, main func() error) ([]CategoryOption, error) {
	var categories []CategoryOption
	var wg sync.WaitGroup
	wg.Go(func() { categories = fetchCategories(ctx, pc) })
	err := main()
	wg.Wait()
	return categories, err
}

func isInternalRole(role string) bool {
	switch role {
	case jwtx.RoleSales, jwtx.RoleInspector, jwtx.RoleAdmin, jwtx.RoleSeniorAdmin:
		return true
	}
	return false
}
