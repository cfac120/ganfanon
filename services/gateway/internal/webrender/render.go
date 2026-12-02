package webrender

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"sync"

	"github.com/cfac120/ganfanon/pkg/apperr"
)

// ErrPageNotRegistered 表示 (端, 路径模板) 不在页面总览内：按 GW12③ 不得渲染。
var ErrPageNotRegistered = errors.New("webrender: page is not registered for this portal")

// ErrNoTemplates 表示未注入模板文件系统（装配错误）。
var ErrNoTemplates = errors.New("webrender: PageContext.Templates is nil")

// templateCache 只对生产 embed.FS 生效（可比较、进程内唯一）；
// 测试注入的 fstest.MapFS 每次重新解析，避免跨用例污染。
var templateCache sync.Map

type cacheKey struct {
	portal Portal
	name   string
}

// RenderPage 渲染完整页：对应端 base + 页面模板。
// pc.Error != nil 时只渲染登记的错误页，跳过公共与页面主动取数。
func RenderPage(ctx context.Context, w io.Writer, pc PageContext) error {
	return render(ctx, w, pc, false)
}

// RenderPartial 只执行同一模板的主内容 define，或 §9.6 登记的专属片段。
// HX-Target 不能选择未登记模板：片段名一律来自 registry，不接受请求头取值。
func RenderPartial(ctx context.Context, w io.Writer, pc PageContext) error {
	return render(ctx, w, pc, true)
}

func render(ctx context.Context, w io.Writer, pc PageContext, partial bool) error {
	if pc.Templates == nil {
		return ErrNoTemplates
	}
	portal := PortalForRole(pc.Role)

	// 错误页优先于页面登记判定：它是 gateway 自有表示，不是业务页面。
	// 角色不符时用户的端与被访问页的端可能不同（如 customer 访问 admin 页），
	// 此时仍按用户所属端渲染登记的错误模板；cmd 的完整导航角色适配走同一路径。
	if pc.Error != nil {
		return execute(w, pc, portal, "error", "content", partial)
	}

	// 登录引导占位同样先于页面登记判定（GW9：不取数、不跳转）。
	if pc.LoginRequired {
		if partial {
			return apperr.ErrUnauthorized
		}
		return execute(w, pc, portal, "login_required", "content", partial)
	}

	spec, ok := lookupPage(portal, pc.Pattern)
	if !ok {
		return fmt.Errorf("%w: portal=%s pattern=%s", ErrPageNotRegistered, portal, pc.Pattern)
	}

	// 合同独立原文（GW9a③）：不套 base、无 partial、逐字节输出上游 html。
	if spec.rawContract {
		if err := prepare(ctx, &pc, spec, false); err != nil {
			return renderFetchError(ctx, w, pc, portal, partial, err)
		}
		if data, ok := pc.Page.(ContractData); ok {
			_, err := io.WriteString(w, data.HTML)
			return err
		}
		return errors.New("webrender: contract page data missing")
	}

	// 受保护页完整导航无有效身份 → 登录引导占位，不取数、不跳转。
	if !spec.public && pc.AccessToken == "" {
		if partial {
			return apperr.ErrUnauthorized // HTMX/JSON 由 cmd 映射 401 envelope
		}
		return execute(w, pc, portal, "login_required", "content", partial)
	}

	if err := prepare(ctx, &pc, spec, true); err != nil {
		return renderFetchError(ctx, w, pc, portal, partial, err)
	}

	name := "content"
	if partial {
		name = defaultPartial
		if spec.partial != "" {
			name = spec.partial
		}
	}
	return execute(w, pc, portal, spec.template, name, partial)
}

// prepare 执行公共 CurrentUser 与页面主动取数，全部共享入站页面 ctx 的剩余预算。
func prepare(ctx context.Context, pc *PageContext, spec pageSpec, withCurrentUser bool) error {
	if withCurrentUser && needsCurrentUser(pc, spec) {
		if err := fetchCurrentUser(ctx, pc); err != nil {
			return err
		}
	}
	if spec.fetch != nil {
		if err := spec.fetch(ctx, pc); err != nil {
			return err
		}
	}
	return nil
}

// needsCurrentUser 实现 FE12 的公共取数义务与登记豁免：
// 已认证 + 使用三端 base 的完整页/partial 恰调一次 GET /api/v1/users/me；
// 匿名公开页、/login /register /cart、合同原文豁免；/api/v1/users/me 页面直接复用不重调。
func needsCurrentUser(pc *PageContext, spec pageSpec) bool {
	if spec.skipCurrentUser || pc.AccessToken == "" {
		return false
	}
	if pc.CurrentUser != nil {
		return false // 同一请求不得重复调用
	}
	return true
}

// renderFetchError 把主动取数失败按 GW9 渲染错误页（不静默省略 Header）。
func renderFetchError(ctx context.Context, w io.Writer, pc PageContext, portal Portal, partial bool, cause error) error {
	appErr := apperr.ErrInternal
	// fetchJSON 的业务 envelope 走 *AppError，RESTClient 的连接/预算分类走 AppError 值，
	// 两种形态都要识别，否则业务码会被吞成 50000。
	if ae, ok := errors.AsType[*apperr.AppError](cause); ok && ae != nil {
		appErr = *ae
	} else if ae, ok := errors.AsType[apperr.AppError](cause); ok {
		appErr = ae
	}
	resp := apperr.NewErrorResponse(&appErr, apperr.TraceIDFromCtx(ctx))
	pc.Error = &ErrorPageData{Code: resp.Code, Message: resp.Message, TraceID: resp.TraceID}
	return execute(w, pc, portal, "error", "content", partial)
}

// execute 解析并执行模板。完整页执行 base（其内部引用 content）；partial 只执行登记片段。
func execute(w io.Writer, pc PageContext, portal Portal, page, block string, partial bool) error {
	tmpl, err := parseTemplates(pc.Templates, portal, page)
	if err != nil {
		return err
	}
	data := struct {
		CurrentUser       *CurrentUserPageData
		Error             *ErrorPageData
		Dashboard         *DashboardPageData
		SupplierDashboard *SupplierPageData
		Audit             *AuditPageData
		Page              any
		Role              string
		UserID            string
		Pattern           string
		Query             map[string][]string
		Authenticated     bool
		Portal            Portal
	}{
		CurrentUser: pc.CurrentUser, Error: pc.Error, Dashboard: pc.Dashboard,
		SupplierDashboard: pc.SupplierDashboard, Audit: pc.Audit, Page: pc.Page,
		Role: pc.Role, UserID: pc.UserID, Pattern: pc.Pattern, Query: pc.Query,
		Authenticated: pc.AccessToken != "", Portal: portal,
	}
	name := "base"
	if partial {
		name = block
	}
	if tmpl.Lookup(name) == nil {
		return fmt.Errorf("webrender: template block %q not defined for %s/%s", name, portal, page)
	}
	return tmpl.ExecuteTemplate(w, name, data)
}

func parseTemplates(fsys fs.FS, portal Portal, page string) (*template.Template, error) {
	if _, ok := fsys.(embed.FS); ok {
		key := cacheKey{portal: portal, name: page}
		if cached, found := templateCache.Load(key); found {
			return cached.(*template.Template), nil
		}
		tmpl, err := doParse(fsys, portal, page)
		if err != nil {
			return nil, err
		}
		templateCache.Store(key, tmpl)
		return tmpl, nil
	}
	return doParse(fsys, portal, page)
}

func doParse(fsys fs.FS, portal Portal, page string) (*template.Template, error) {
	base := string(portal) + "/base.gohtml"
	tmpl, err := template.ParseFS(fsys, base)
	if err != nil {
		return nil, fmt.Errorf("webrender: parse base %s: %w", base, err)
	}
	pagePath := string(portal) + "/" + page + ".gohtml"
	if _, err := tmpl.ParseFS(fsys, pagePath); err != nil {
		return nil, fmt.Errorf("webrender: parse page %s: %w", pagePath, err)
	}
	return tmpl, nil
}