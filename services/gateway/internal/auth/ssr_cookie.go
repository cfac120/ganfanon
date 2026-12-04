package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/gin-gonic/gin"
)

// CookieName 是 SSR 会话 cookie 的固定名（GC55 / FW6）。
const CookieName = "ssr_session"

// MinCookieKeyBytes 是 SSR_COOKIE_KEY base64 解码后的下限（GC55：≥32B）。
const MinCookieKeyBytes = 32

// ssrPayload 是 cookie 的全部载荷：终端 access token 与其 exp。
// **只签名、不加密**（已确认口径）；不含 refresh token、不含任何扩展字段。
type ssrPayload struct {
	AccessToken string `json:"access_token"`
	Exp         int64  `json:"exp"`
}

// SessionManager 签发与校验 SSR 会话 cookie。验签与吊销检查一律经同一
// middleware.TokenAuthenticator（M4 token 级入口），本类型不自写第三套验签。
//
// cookie 不是下游业务鉴权凭据：gateway 从中取出原 token，再以 Authorization 调下游。
type SessionManager struct {
	authenticator *middleware.TokenAuthenticator
	key           []byte
}

// NewSessionManager 校验密钥并预建 M4 token 级认证器。
// encodedCookieKey 先 base64 解码再检查 ≥32B；nil store / 空 JWT secret 返回 error
// 由 cmd fail-fast。错误文本只含长度与偏移，不含密钥或 token（GC46）。
func NewSessionManager(secret, prev string, store middleware.RevocationChecker, encodedCookieKey string) (*SessionManager, error) {
	key, err := base64.StdEncoding.DecodeString(encodedCookieKey)
	if err != nil {
		return nil, fmt.Errorf("auth: SSR_COOKIE_KEY 不是合法 base64: %w", err)
	}
	if len(key) < MinCookieKeyBytes {
		return nil, fmt.Errorf("auth: SSR_COOKIE_KEY 解码后 %d 字节，须不少于 %d 字节", len(key), MinCookieKeyBytes)
	}
	authenticator, err := middleware.NewTokenAuthenticator(secret, store, prev)
	if err != nil {
		return nil, fmt.Errorf("auth: SSR cookie 认证器装配失败: %w", err)
	}
	return &SessionManager{authenticator: authenticator, key: key}, nil
}

// Issue 先经 M4 验签 + 吊销检查取得 claims.exp，再签 {access_token, exp}。
// ctx 传播入站取消、剩余预算与 trace_id（nil 时退化为 context.Background()）；
// 验签失败原样返回 M4 哨兵错误，调用方经 middleware.UnauthorizedAppError 映射 401。
// Max-Age 为 token 剩余秒数（向上取整，保证剩余寿命 > 0 时 cookie 不会立即过期）。
func (m *SessionManager) Issue(ctx context.Context, accessToken string) (*http.Cookie, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	claims, err := m.authenticator.AuthenticateToken(ctx, accessToken)
	if err != nil {
		return nil, err
	}
	if claims.ExpiresAt == nil {
		return nil, middleware.ErrTokenInvalid
	}
	maxAge := int(math.Ceil(time.Until(claims.ExpiresAt.Time).Seconds()))
	if maxAge <= 0 {
		return nil, middleware.ErrTokenInvalid
	}
	value, err := m.sign(accessToken, claims.ExpiresAt.Unix())
	if err != nil {
		return nil, err
	}
	cookie := baseCookie()
	cookie.Value = value
	cookie.MaxAge = maxAge
	return cookie, nil
}

// Clear 返回同属性、立即过期的清除 cookie（logout / change-password 回程用）。
func (m *SessionManager) Clear() *http.Cookie {
	cookie := baseCookie()
	cookie.MaxAge = -1
	return cookie
}

// baseCookie 是签发与清除共用的固定属性（GC55 / FW6）：Value 与 MaxAge 由调用方按场景设置。
func baseCookie() *http.Cookie {
	return &http.Cookie{
		Name:     CookieName,
		Path:     "/",
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	}
}

// Authenticate 校验 raw cookie 值，区分「没有 cookie」与「有但无效」：
//   - 空值 → (nil, "", false, nil)
//   - 格式 / HMAC / exp 不一致 / 剩余寿命非正 → (nil, "", true, middleware.ErrTokenInvalid)
//   - token 验签或吊销失败 → (nil, "", true, 原样保留的 M4 错误)
//   - 成功 → (claims, 不带 Bearer 前缀的原 token, true, nil)
//
// cookie 内 exp 必须与重新验签所得 claims.exp **完全一致**：只信 HMAC 不足以防止
// 把旧 cookie 的载荷拼到新 token 上，exp 绑定让 cookie 与 token 同生共死。
func (m *SessionManager) Authenticate(ctx context.Context, rawCookie string) (*jwtx.CustomClaims, string, bool, error) {
	if rawCookie == "" {
		return nil, "", false, nil
	}
	payload, ok := m.decode(rawCookie)
	if !ok {
		return nil, "", true, middleware.ErrTokenInvalid
	}
	claims, err := m.authenticator.AuthenticateToken(ctx, payload.AccessToken)
	if err != nil {
		return nil, "", true, err
	}
	if claims.ExpiresAt == nil || payload.Exp != claims.ExpiresAt.Unix() {
		return nil, "", true, middleware.ErrTokenInvalid
	}
	if time.Until(claims.ExpiresAt.Time) <= 0 {
		return nil, "", true, middleware.ErrTokenInvalid
	}
	return claims, payload.AccessToken, true, nil
}

// AuthenticateGin 从请求取 ssr_session cookie 并校验，**仅在成功后**把 claims.Subject /
// claims.Role 写入 middleware.CtxKeyUserID / CtxKeyRole，供 roleOnly、M5 与模板选择消费。
// 失败或匿名不写任何身份，也绝不从 X-User-* 取值。
//
// 浏览器完整导航的登录引导与 HTMX/JSON 的 401 由调用方按 GW9 处理，本函数不写响应。
// 返回不带 Bearer 前缀的原 token：无 cookie 时为空串且 err 为 nil；有 cookie 但校验失败时
// err 为 M4 原始错误（Authenticate 的 present 区分在此由 err 是否为 nil 承担）。
func (m *SessionManager) AuthenticateGin(c *gin.Context) (string, error) {
	cookie, err := c.Request.Cookie(CookieName)
	if err != nil || cookie == nil {
		return "", nil
	}
	claims, bearer, _, authErr := m.Authenticate(c.Request.Context(), cookie.Value)
	if authErr == nil && claims != nil {
		c.Set(middleware.CtxKeyUserID, claims.Subject)
		c.Set(middleware.CtxKeyRole, claims.Role)
	}
	return bearer, authErr
}

// sign 组装 payload base64 + "." + HMAC-SHA256 base64（均 raw URL 编码）。
func (m *SessionManager) sign(accessToken string, exp int64) (string, error) {
	payload, err := json.Marshal(ssrPayload{AccessToken: accessToken, Exp: exp})
	if err != nil {
		return "", fmt.Errorf("auth: 编码 SSR cookie payload: %w", err)
	}
	enc := base64.RawURLEncoding.EncodeToString(payload)
	return enc + "." + base64.RawURLEncoding.EncodeToString(m.mac(enc)), nil
}

// decode 校验格式与 HMAC 后解出载荷。任何一步不通过都归一为「无效 cookie」，
// 不区分具体原因对外暴露（避免给攻击者提供预言机）。
func (m *SessionManager) decode(value string) (ssrPayload, bool) {
	enc, sig, found := strings.Cut(value, ".")
	if !found || enc == "" || sig == "" || strings.Contains(sig, ".") {
		return ssrPayload{}, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(enc)
	if err != nil {
		return ssrPayload{}, false
	}
	sigBytes, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil {
		return ssrPayload{}, false
	}
	if !hmac.Equal(sigBytes, m.mac(enc)) {
		return ssrPayload{}, false
	}
	var p ssrPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return ssrPayload{}, false
	}
	return p, true
}

func (m *SessionManager) mac(enc string) []byte {
	mac := hmac.New(sha256.New, m.key)
	_, _ = mac.Write([]byte(enc))
	return mac.Sum(nil)
}
