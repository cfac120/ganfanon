package testkit

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"
)

// RequestSpec 描述一次入站请求。阶段 1 最小集；阶段 4 扩展 traceparent/tracestate 等。
type RequestSpec struct {
	Method string
	Path   string // 可含 query；证据中剥离 query
	Body   []byte
	Header http.Header
	// SensitiveValues 是本次请求特有的额外脱敏值（如 GC46 canary）。
	// 响应落证据及生成错误前按原文与 JSON 转义形态精确替换。
	SensitiveValues []string
	// BusinessID 是本请求关联的业务实体 ID（订单号、证书 ID 等），随请求步骤记入证据——
	// 失败时按业务 ID 与 trace ID 定位，不必从响应体反猜（阶段 4.1 / OBS-001）。
	BusinessID string
	// BypassRateLimit 仅供显式声明的限流契约（E10⑥/GW3）与伪造 XFF（安全基线③）用例
	// 故意击穿服务端桶时设置；其余请求一律经两层限速（纪律 2）。未声明（nil 或用例名不符）
	// 即报错、不发请求；其 429 属预期、单独登记。WaitBucketRecovery 的探针不经本字段（见 probe）。
	BypassRateLimit *RateLimitBypassCase
	// GlobalRateLimitOnly 仅用于两个 unread-count 端点：免角色桶但仍经全局限速。
	GlobalRateLimitOnly bool
	// NoFollowRedirect 保留跳转响应本身（302 的 Location 判据，GW12 / §9.6 /admin 两分支）。
	// 默认跟随重定向会把 302 变成目标页的最终响应，掩盖跳转契约。
	NoFollowRedirect bool
	// DeclaredBusiness429 声明本请求属 E10①/② 业务 429 契约用例（OTP 冷却/日上限、登录锁定）。
	// 与 BypassRateLimit 不同：它**不跳过两层限速**，只把「非 gateway 限流」的 429 单独登记
	// （总述 §7 的判据是非预期 *gateway* 429=0）。带 Retry-After 的 gateway 限流 429 不获豁免。
	DeclaredBusiness429 *Business429Case
	// Traceparent/Tracestate 显式 W3C trace 上下文；Traceparent 为空时 client 自动生成合法值注入。
	Traceparent string
	Tracestate  string

	// probe 标记 WaitBucketRecovery 的探测请求：恢复期间的 429 是被等待的状态本身，
	// 不计入预期/非预期 429。仅包内设置。
	probe bool
}

// RateLimitBypassCase 是「故意击穿服务端桶」用例的显式声明（阶段 3 第 4 条：只有显式声明为该用例时
// 才跳过两层限速）。声明须绑定当前真实用例名，且仅允许限流契约与伪造 XFF 两个登记场景。
type RateLimitBypassCase struct {
	Name string
}

var allowedRateLimitBypassTests = map[string]struct{}{
	"TestContract_RateLimitContract": {},
	"TestContract_ForgedXFF":         {},
}

// Business429Case 是「故意构造业务 429」用例的显式声明（E10① 两种 OTP 429 文案、E10② 登录/改密锁定）。
// 只登记用例名，不放宽限速；声明须与当前真实用例名一致。
type Business429Case struct {
	Name string
}

var allowedBusiness429Tests = map[string]struct{}{
	"TestContract_HorizontalE10":         {},
	"TestResilience_IdempotencyBehavior": {},
}

func (c Business429Case) validate(actualTestName string) error {
	if _, ok := allowedBusiness429Tests[c.Name]; !ok {
		return fmt.Errorf("业务 429 契约用例未登记")
	}
	if actualTestName == "" || c.Name != actualTestName {
		return fmt.Errorf("业务 429 声明与当前用例不符")
	}
	return nil
}

func (c RateLimitBypassCase) validate(actualTestName string) error {
	if _, ok := allowedRateLimitBypassTests[c.Name]; !ok {
		return fmt.Errorf("跳过两层限速的用例未登记")
	}
	if actualTestName == "" || c.Name != actualTestName {
		return fmt.Errorf("跳过两层限速的声明与当前用例不符")
	}
	return nil
}

// RawResponse 保留状态、头、体与 trace_id，供断言。非 2xx 不当 transport error。
// TraceID 取响应体 trace_id（成功响应不保证有）；Traceparent 取响应头（可能空）。
// RequestTraceID 是本请求注入的 trace ID（经 gateway 透传到下游 span 与审计日志，32 位 hex），
// 供按 trace 精确检索审计（WaitAuditLog 的 must["trace_id"]）；请求失败（transport 错误）时为空。
type RawResponse struct {
	Status         int
	Header         http.Header
	Body           []byte
	TraceID        string
	Traceparent    string
	RequestTraceID string
	Duration       time.Duration
}

// Client 是最小 HTTP 客户端：不自动重试，每请求落脱敏证据，经两层限速。
type Client struct {
	baseURL        *url.URL
	hc             *http.Client
	ev             *EvidenceWriter
	rl             *RateLimiter
	userID         string
	testName       string
	count429       *atomic.Int64 // 非预期 429（经两层限速的请求）
	expected429    *atomic.Int64 // 预期 429（BypassRateLimit 故意击穿桶的请求，单独登记）
	expectedBiz429 *atomic.Int64 // 预期业务 429（E10①/② 契约用例，单独登记；不含 gateway 限流）
}

// WithRateLimiter 绑定两层限速器与账号标识（所有 HTTP 统一经过；纪律 2）。
func (c *Client) WithRateLimiter(rl *RateLimiter, userID string) *Client {
	c.rl = rl
	c.userID = userID
	return c
}

// Unexpected429Count 返回非预期 429 计数（§7 判据：须为 0）。
func (c *Client) Unexpected429Count() int64 { return c.count429.Load() }

// ExpectedBusiness429Count 返回预期业务 429 计数（E10①/② 契约用例故意构造，单独登记）。
func (c *Client) ExpectedBusiness429Count() int64 { return c.expectedBiz429.Load() }

// Expected429Count 返回预期 429 计数（限流契约 E10⑥/GW3 与伪造 XFF 用例经 BypassRateLimit
// 故意击穿服务端桶，单独登记、不计入非预期统计）。
func (c *Client) Expected429Count() int64 { return c.expected429.Load() }

// NewClient 以 base URL 与证据写入器构造客户端。
// noFollowRedirectKey 是请求级「不跟随重定向」标记的 context key（经 req.Context 传给 CheckRedirect）。
type noFollowRedirectKey struct{}

func NewClient(baseURL string, ev *EvidenceWriter) (*Client, error) {
	u, err := url.Parse(baseURL)
	if err != nil {
		return nil, fmt.Errorf("base URL 非法")
	}
	return &Client{
		baseURL: u,
		hc: &http.Client{
			Timeout: 30 * time.Second,
			CheckRedirect: func(req *http.Request, _ []*http.Request) error {
				if req.Context().Value(noFollowRedirectKey{}) != nil {
					return http.ErrUseLastResponse
				}
				return nil
			},
		},
		ev:             ev,
		count429:       new(atomic.Int64),
		expected429:    new(atomic.Int64),
		expectedBiz429: new(atomic.Int64),
	}, nil
}

// ForAccount 创建账号级 client；限速器、证据文件与 429 计数均与原 client 共享。
func (c *Client) ForAccount(userID string) (*Client, error) {
	if userID == "" {
		return nil, fmt.Errorf("账号限速键 userID 不能为空")
	}
	return &Client{
		baseURL: c.baseURL, hc: c.hc, ev: c.ev, rl: c.rl, userID: userID, testName: c.testName,
		count429: c.count429, expected429: c.expected429, expectedBiz429: c.expectedBiz429,
	}, nil
}

// AccessTokenSubject 只读取刚由登录入口取得的 token 的 sub 作为本地限速账号键，不得用于鉴权。
func AccessTokenSubject(token string) (string, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return "", fmt.Errorf("access token 形态非法")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", fmt.Errorf("access token payload 非法")
	}
	var claims struct {
		Subject string `json:"sub"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil || claims.Subject == "" {
		return "", fmt.Errorf("access token 缺合法 sub")
	}
	return claims.Subject, nil
}

func transportErrorCause(err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return urlErr.Err
	}
	return err
}

// Do 执行请求并记录脱敏证据（method/path/status/duration/trace_id + 脱敏头与响应体副本）。
func (c *Client) Do(ctx context.Context, spec RequestSpec) (*RawResponse, error) {
	ref, err := url.Parse(spec.Path)
	if err != nil {
		return nil, fmt.Errorf("请求 path 非法")
	}
	// Path 须为相对路径：绝对 URL 会整体覆盖 base，绕过 Load 的 loopback 启动保护
	// （预签名 S3 直传走 media 入口，不经本 client）。
	if ref.IsAbs() || ref.Host != "" {
		return nil, fmt.Errorf("请求 path 须为相对路径（完整 URL 走 media 预签名入口），不得绕过 base URL 的 loopback 启动保护")
	}
	full := c.baseURL.ResolveReference(ref)

	var bodyReader io.Reader
	if len(spec.Body) > 0 {
		bodyReader = bytes.NewReader(spec.Body)
	}
	reqCtx := ctx
	if spec.NoFollowRedirect {
		reqCtx = context.WithValue(ctx, noFollowRedirectKey{}, true)
	}
	req, err := http.NewRequestWithContext(reqCtx, spec.Method, full.String(), bodyReader)
	if err != nil {
		return nil, fmt.Errorf("构造请求: %w", err)
	}
	for k, vs := range spec.Header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}

	// W3C trace 上下文：显式 traceparent 优先，否则生成合法值注入；证据记请求注入的 trace ID。
	tp := spec.Traceparent
	if tp == "" {
		tp = GenerateTraceparent()
	}
	req.Header.Set("traceparent", tp)
	if spec.Tracestate != "" {
		req.Header.Set("tracestate", spec.Tracestate)
	}
	requestTraceID := TraceIDFromTraceparent(tp)

	// 声明校验先于发请求：未声明的绕过一律拒绝，不静默放行、不发请求。
	if spec.BypassRateLimit != nil {
		if err := spec.BypassRateLimit.validate(c.testName); err != nil {
			return nil, err
		}
	}
	if spec.DeclaredBusiness429 != nil {
		if err := spec.DeclaredBusiness429.validate(c.testName); err != nil {
			return nil, err
		}
	}

	// 两层限速（全局 + 账号）；仅显式声明成立的击穿桶用例与桶恢复探针跳过（纪律 2）。
	if c.rl != nil && !spec.probe && spec.BypassRateLimit == nil {
		if spec.GlobalRateLimitOnly {
			if err := c.rl.WaitGlobalOnly(ctx); err != nil {
				return nil, fmt.Errorf("全局限速等待: %w", err)
			}
		} else if err := c.rl.Wait(ctx, c.userID); err != nil {
			return nil, fmt.Errorf("限速等待: %w", err)
		}
	}
	if gate, ok := ctx.Value(salvoGateKey{}).(*salvoGate); ok && gate != nil {
		if err := gate.wait(ctx); err != nil {
			return nil, fmt.Errorf("齐射起跑闸: %w", err)
		}
	}

	start := time.Now()
	resp, err := c.hc.Do(req)
	if err != nil {
		// *url.Error.Error() 含完整 URL（可能带 query token）；只取底层 cause + 无 query 的 path，
		// 避免 GC46 禁入的 token 经 t.Fatalf 泄漏到测试输出/CI 日志。
		cause := transportErrorCause(err)
		transportErr := fmt.Errorf("%s %s: %w", spec.Method, ref.Path, cause)
		if c.ev != nil {
			// transport 失败也留痕（status=0），保留请求轨迹。
			if recErr := c.ev.Record(RequestEvidence{
				Method: spec.Method, Path: ref.Path, BusinessID: spec.BusinessID, Status: 0,
				DurationMS: time.Since(start).Milliseconds(),
				TraceID:    requestTraceID,
			}); recErr != nil {
				return nil, errors.Join(transportErr, fmt.Errorf("记录请求证据失败: %w", recErr))
			}
		}
		return nil, transportErr
	}
	defer func() { _ = resp.Body.Close() }()
	dur := time.Since(start)
	body, err := io.ReadAll(resp.Body)
	body = RedactValues(body, spec.SensitiveValues...)
	if err != nil {
		readErr := fmt.Errorf("%s %s: 读响应体: %w", spec.Method, ref.Path, err)
		if c.ev != nil {
			if recErr := c.ev.Record(RequestEvidence{
				Method:     spec.Method,
				Path:       ref.Path,
				BusinessID: spec.BusinessID,
				Status:     resp.StatusCode,
				DurationMS: dur.Milliseconds(),
				TraceID:    requestTraceID,
			}); recErr != nil {
				return nil, errors.Join(readErr, fmt.Errorf("记录请求证据失败: %w", recErr))
			}
		}
		return nil, readErr
	}

	if resp.StatusCode == http.StatusTooManyRequests && !spec.probe {
		switch {
		case spec.BypassRateLimit != nil && isGatewayRateLimitResponse(resp, body):
			c.expected429.Add(1)
		case spec.DeclaredBusiness429 != nil && !isGatewayRateLimitResponse(resp, body):
			// 业务 429（无 Retry-After）：E10①/② 契约用例故意构造，单独登记。
			c.expectedBiz429.Add(1)
		default:
			c.count429.Add(1)
		}
	}

	traceID := extractTraceID(body)
	rr := &RawResponse{
		Status:         resp.StatusCode,
		Header:         resp.Header,
		Body:           body,
		TraceID:        traceID,
		Traceparent:    resp.Header.Get("traceparent"),
		RequestTraceID: requestTraceID, // 请求注入的 trace ID（审计按 trace 精确检索用）
		Duration:       dur,
	}

	if c.ev != nil {
		headers := redactHeaders(resp.Header)
		for k, v := range headers {
			headers[k] = string(RedactValues([]byte(v), spec.SensitiveValues...))
		}
		if recErr := c.ev.Record(RequestEvidence{
			Method:     spec.Method,
			Path:       ref.Path, // 剥离 query，避免 token 入证据
			BusinessID: spec.BusinessID,
			Status:     resp.StatusCode,
			DurationMS: dur.Milliseconds(),
			TraceID:    requestTraceID, // 请求注入的 trace ID（OBS-001 检索源）
			Headers:    headers,
			Body:       redactBody(body),
		}); recErr != nil {
			return rr, fmt.Errorf("记录请求证据失败: %w", recErr)
		}
	}
	return rr, nil
}

// 桶恢复默认参数（纪律 2 / 03 §8.3「有界轮询至连续 200」）：服务端 IP 桶 10 rps / burst 20、
// 最低角色桶 5 rps / burst 10，排空后数秒内回满；探测间隔 1s 远低于两桶速率。
// 预算是测试预算非生产 SLO；30s 内未恢复说明不是令牌桶未回满（如 IP 锁 900s），返回 BLOCKED。
const (
	bucketRecoveryConsecutive = 3
	bucketRecoveryInterval    = time.Second
	bucketRecoveryBudget      = 30 * time.Second
)

// WaitBucketRecovery 有界轮询至探测请求连续 3 次 200 才返回：
//   - 故意击穿服务端桶的用例（限流契约 E10⑥/GW3、伪造 XFF）末尾必须等 IP/角色桶恢复后才继续后续用例；
//   - 阶段 9 竞态齐射起跑前同样先等桶恢复，避免非预期 429。
//
// spec 由调用方给出：等 IP 桶用匿名公开读（如 GET /api/v1/categories），等某账号的角色桶须带该账号的
// Authorization。探测请求固定 1s 间隔、不计入预期/非预期 429（恢复期间的 429 正是被等待的状态）。
func (c *Client) WaitBucketRecovery(ctx context.Context, spec RequestSpec) error {
	return c.waitBucketRecovery(ctx, spec, bucketRecoveryConsecutive, bucketRecoveryInterval, bucketRecoveryBudget)
}

func (c *Client) waitBucketRecovery(ctx context.Context, spec RequestSpec, consecutive int, interval, budget time.Duration) error {
	probe := spec
	// 探测按固定间隔发、不经本地限速器排队（probe 标记同时排除限速与 429 统计：
	// 恢复期间的 429 正是被等待的状态本身）。
	probe.probe = true
	start := time.Now()
	streak := 0
	var lastStatus int
	var lastRetryAfter string
	for {
		resp, err := c.Do(ctx, probe)
		if err != nil {
			return fmt.Errorf("桶恢复探测: %w", err)
		}
		lastStatus, lastRetryAfter = resp.Status, resp.Header.Get("Retry-After")
		if resp.Status == http.StatusOK {
			streak++
		} else {
			streak = 0
		}
		if streak >= consecutive {
			return nil
		}
		if time.Since(start) >= budget {
			return fmt.Errorf("%w: 等桶恢复超时（预算 %v，须连续 %d 次 200）：最后 status=%d retry_after=%q",
				ErrBlocked, budget, consecutive, lastStatus, lastRetryAfter)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("等桶恢复: %w（最后 status=%d）", ctx.Err(), lastStatus)
		case <-time.After(interval):
		}
	}
}

// maxEvidenceBody 响应体副本上限（证据可读性；超大响应不整份落盘）。
const maxEvidenceBody = 2048

// redactHeaders 响应头脱敏：GC46 禁入头（authorization/cookie/set-cookie 等）整值替换，
// 其余保留以支持 Retry-After / CORS / CSP / Cache-Control 断言。
func redactHeaders(h http.Header) map[string]string {
	if len(h) == 0 {
		return nil
	}
	out := make(map[string]string, len(h))
	for k, vs := range h {
		if IsSensitiveKey(k) {
			out[k] = redactedPlaceholder
			continue
		}
		out[k] = strings.Join(vs, ", ")
	}
	return out
}

// redactBody 响应体副本脱敏：JSON 走键级脱敏 + 邮箱掩码；非 JSON 原样保留会泄漏，
// 故再过一遍邮箱掩码与 URL token 剥离，最后截断。
func redactBody(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	out := RedactJSON(b)
	if !json.Valid(out) {
		out = []byte(redactText(string(out)))
	}
	if len(out) > maxEvidenceBody {
		out = out[:maxEvidenceBody]
	}
	return string(out)
}

func isGatewayRateLimitResponse(resp *http.Response, body []byte) bool {
	if resp.Header.Get("Retry-After") == "" {
		return false
	}
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return false
	}
	code, ok := m["code"].(float64)
	return ok && code == 42900
}

// extractTraceID 从响应体 JSON 提取 trace_id（best-effort；成功响应可能无 trace_id）。
func extractTraceID(body []byte) string {
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return ""
	}
	if s, ok := m["trace_id"].(string); ok {
		return s
	}
	return ""
}
