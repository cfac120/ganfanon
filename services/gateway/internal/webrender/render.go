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

// baseTemplate 是完整页的执行入口（其内部引用各内容块）；partial 执行各页登记的内容块。
const baseTemplate = "base"

// errNoTemplates 表示未注入模板文件系统（装配错误）。
var errNoTemplates = errors.New("webrender: PageContext.Templates is nil")

// templateCache 只对生产 embed.FS 生效（可比较、进程内唯一）；
// 测试注入的 fstest.MapFS 每次重新解析，避免跨用例污染。
// 值类型是 *templateOnce：Load→doParse→Store 三步在并发冷启动下会让多个
// goroutine 各解析一次并相互覆盖，故用 sync.Once 保证每个 key 只 ParseFS 一次。
var templateCache sync.Map // cacheKey -> *templateOnce

type templateOnce struct {
	once sync.Once
	tmpl *template.Template
	err  error
}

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
		return errNoTemplates
	}
	portal := portalForRole(pc.Role)
	// 完整页执行 base；partial 执行内容块，默认为主内容区，例外表页面在 lookupPage 之后换成专属片段。
	block := baseTemplate
	if partial {
		block = defaultPartial
	}

	// 错误页优先于页面登记判定：它是 gateway 自有表示，不是业务页面。
	// 角色不符时用户的端与被访问页的端可能不同（如 customer 访问 admin 页），
	// 此时仍按用户所属端渲染登记的错误模板；internal/router 的完整导航角色适配走同一路径。
	if pc.Error != nil {
		return execute(w, pc, portal, "error", block)
	}

	// 登录引导占位同样先于页面登记判定（GW9：不取数、不跳转）。
	if pc.LoginRequired {
		if partial {
			return apperr.ErrUnauthorized
		}
		return execute(w, pc, portal, "login_required", block)
	}

	spec, ok := lookupPage(portal, pc.Pattern)
	if !ok {
		return fs.ErrNotExist
	}

	// 合同独立原文（GW9a③）：不套 base、无 partial、逐字节输出上游 html。
	if spec.rawContract {
		if err := runPageFetch(ctx, &pc, spec); err != nil {
			return renderFetchError(ctx, w, pc, portal, block, err)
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
			return apperr.ErrUnauthorized // HTMX/JSON 由 internal/router 映射 401 envelope
		}
		return execute(w, pc, portal, "login_required", block)
	}

	if err := fetchCurrentUserIfNeeded(ctx, &pc, spec); err != nil {
		return renderFetchError(ctx, w, pc, portal, block, err)
	}
	if err := runPageFetch(ctx, &pc, spec); err != nil {
		return renderFetchError(ctx, w, pc, portal, block, err)
	}

	if partial && spec.partial != "" {
		block = spec.partial
	}
	return execute(w, pc, portal, spec.template, block)
}

// 公共 CurrentUser 与页面主动取数先后执行（前者失败即止），全部共享入站页面 ctx 的剩余预算。
// fetchCurrentUserIfNeeded 按 FE12 判定是否需要公共取数；runPageFetch 执行页面登记的取数器。
func fetchCurrentUserIfNeeded(ctx context.Context, pc *PageContext, spec pageSpec) error {
	if !needsCurrentUser(pc, spec) {
		return nil
	}
	return fetchCurrentUser(ctx, pc)
}

func runPageFetch(ctx context.Context, pc *PageContext, spec pageSpec) error {
	if spec.fetch == nil {
		return nil
	}
	return spec.fetch(ctx, pc)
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
func renderFetchError(ctx context.Context, w io.Writer, pc PageContext, portal Portal, block string, cause error) error {
	// fetchJSON 的业务 envelope 走 *AppError，RESTClient 的连接/预算分类走 AppError 值，
	// 两种形态都要识别（apperr.As），否则业务码会被吞成 50000。
	appErr, ok := apperr.As(cause)
	if !ok {
		appErr = apperr.ErrInternal
	}
	resp := apperr.NewErrorResponse(&appErr, apperr.TraceIDFromCtx(ctx))
	pc.Error = &ErrorPageData{Code: resp.Code, Message: resp.Message, TraceID: resp.TraceID}
	return execute(w, pc, portal, "error", block)
}

// execute 解析并执行模板：page 是页面模板名，block 是要执行的模板块（完整页为 base，partial 为登记片段）。
func execute(w io.Writer, pc PageContext, portal Portal, page, block string) error {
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
	if tmpl.Lookup(block) == nil {
		return fmt.Errorf("webrender: template block %q not defined for %s/%s", block, portal, page)
	}
	return tmpl.ExecuteTemplate(w, block, data)
}

func parseTemplates(fsys fs.FS, portal Portal, page string) (*template.Template, error) {
	if _, ok := fsys.(embed.FS); ok {
		key := cacheKey{portal: portal, name: page}
		v, _ := templateCache.LoadOrStore(key, &templateOnce{})
		once := v.(*templateOnce)
		once.once.Do(func() {
			once.tmpl, once.err = doParse(fsys, portal, page)
		})
		if once.err != nil {
			// 解析失败不缓存，保留重试能力（与改造前语义一致）。
			templateCache.CompareAndDelete(key, v)
		}
		return once.tmpl, once.err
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
