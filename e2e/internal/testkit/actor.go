package testkit

import (
	"context"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"testing"
	"time"
)

// Actor 是一个测试身份句柄：持有当前口令与双 token（仅内存，绝不入证据/日志）、账号级 HTTP
// 客户端（按 user_id 计角色桶），客户/供应商另持 RSA 私钥与 cert_id（阶段 4.4：私钥绝不从日志/DB 恢复）。
// 所有认证请求经 Do 自动注入 Authorization；公开请求（登录/注册/OTP）经 kit.HTTP。
type Actor struct {
	kit *Kit

	UserID     string
	Email      string
	Name       string
	Role       string
	RegionID   int
	Country    string
	Language   string
	EmployeeNo string // 员工持有；客户/供应商为空
	CertID     string // 客户/供应商持有；员工为空
	// RegisterTraceID 是注册请求（POST /api/v1/auth/register）的 trace_id：注册期审计
	// （如 sales_assign/unassigned）的 user_id/resource 可能是掩码邮箱、非本轮唯一，用它作定位键。
	RegisterTraceID string
	RSAKey          *rsa.PrivateKey

	password           string
	accessToken        string
	refreshToken       string
	mustChangePassword bool
	http               *Client
}

// MeView 是 GET /api/v1/users/me 响应（U23 权威 15 字段；可空列以指针承载 JSON null）。
type MeView struct {
	UserID             string  `json:"user_id"`
	Email              string  `json:"email"`
	Name               string  `json:"name"`
	Role               string  `json:"role"`
	Language           string  `json:"language"`
	Country            string  `json:"country"`
	RegionID           int     `json:"region_id"`
	RegionName         string  `json:"region_name"`
	Status             string  `json:"status"`
	MustChangePassword bool    `json:"must_change_password"`
	SalesID            *string `json:"sales_id"`
	CertID             *string `json:"cert_id"`
	CertStatus         *string `json:"cert_status"`
	CertIssuedAt       *string `json:"cert_issued_at"`
	CreatedAt          string  `json:"created_at"`
}

// CustomerView 是客户列表项/详情/换绑响应（U16/U17 同构 10 字段）。
type CustomerView struct {
	UserID       string  `json:"user_id"`
	Email        string  `json:"email"`
	Name         string  `json:"name"`
	RegionID     int     `json:"region_id"`
	Country      string  `json:"country"`
	Language     string  `json:"language"`
	Status       string  `json:"status"`
	SalesID      *string `json:"sales_id"`
	SalesBoundAt *string `json:"sales_bound_at"`
	CreatedAt    string  `json:"created_at"`
}

// EmployeeView 是员工详情/创建/状态变更响应（U18 同构 12 字段）。
type EmployeeView struct {
	UserID             string  `json:"user_id"`
	Email              string  `json:"email"`
	Name               string  `json:"name"`
	Role               string  `json:"role"`
	EmployeeNo         string  `json:"employee_no"`
	RegionID           int     `json:"region_id"`
	Country            string  `json:"country"`
	Language           string  `json:"language"`
	Status             string  `json:"status"`
	MustChangePassword bool    `json:"must_change_password"`
	DisabledAt         *string `json:"disabled_at"`
	CreatedAt          string  `json:"created_at"`
}

func validateUTCField(name, value string) error {
	if err := CheckISO8601UTC(value); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

func validateOptionalUTCField(name string, value *string) error {
	if value == nil {
		return nil
	}
	return validateUTCField(name, *value)
}

func validateMeView(me *MeView) error {
	if err := validateUTCField("created_at", me.CreatedAt); err != nil {
		return err
	}
	return validateOptionalUTCField("cert_issued_at", me.CertIssuedAt)
}

func validateCustomerView(v *CustomerView) error {
	if err := validateUTCField("created_at", v.CreatedAt); err != nil {
		return err
	}
	return validateOptionalUTCField("sales_bound_at", v.SalesBoundAt)
}

func validateEmployeeView(v *EmployeeView) error {
	if err := validateUTCField("created_at", v.CreatedAt); err != nil {
		return err
	}
	return validateOptionalUTCField("disabled_at", v.DisabledAt)
}

// Tag 是供应商能力标签（U9：L1 材质 category + quality_standard 0–5）。
type Tag struct {
	Category        string `json:"category"`
	QualityStandard int    `json:"quality_standard"`
}

// loginTokens 是登录响应（U6 权威清单）。token 仅内存持有。
type loginTokens struct {
	AccessToken        string `json:"access_token"`
	RefreshToken       string `json:"refresh_token"`
	ExpiresIn          int    `json:"expires_in"`
	MustChangePassword bool   `json:"must_change_password"`
}

// Do 以当前 access token 发认证请求（账号级限速）。未登录即报错。
func (a *Actor) Do(ctx context.Context, spec RequestSpec) (*RawResponse, error) {
	if a.http == nil || a.accessToken == "" {
		return nil, fmt.Errorf("actor %s 未登录，无法发认证请求", MaskEmailInString(a.Email))
	}
	if spec.Header == nil {
		spec.Header = http.Header{}
	}
	spec.Header.Set("Authorization", "Bearer "+a.accessToken)
	return a.http.Do(ctx, spec)
}

// WaitBucketRecovery 等该账号的服务端角色桶恢复，供齐射前同时校准全局与账号并发预算。
// 探针须带本账号 Authorization：角色桶按 user_id 计（pkg/middleware roleLimiter），匿名请求
// 既不消耗也不探测角色桶（`role == "" || userID == ""` 时跳过），只等得到 IP 桶恢复。
func (a *Actor) WaitBucketRecovery(ctx context.Context, spec RequestSpec) error {
	if a.http == nil || a.accessToken == "" {
		return fmt.Errorf("actor %s 未登录，无法等待账号桶恢复", MaskEmailInString(a.Email))
	}
	if spec.Header == nil {
		spec.Header = http.Header{}
	}
	spec.Header.Set("Authorization", "Bearer "+a.accessToken)
	return a.http.WaitBucketRecovery(ctx, spec)
}

// Me 取当前用户信息（U23）。
func (a *Actor) Me(ctx context.Context) (*MeView, error) {
	resp, err := a.Do(ctx, RequestSpec{Method: http.MethodGet, Path: "/api/v1/users/me", BusinessID: a.UserID})
	if err != nil {
		return nil, err
	}
	if err := CheckStatus(resp, http.StatusOK); err != nil {
		return nil, fmt.Errorf("users/me: %w", err)
	}
	var me MeView
	if err := json.Unmarshal(resp.Body, &me); err != nil {
		return nil, fmt.Errorf("解码 users/me: %w", err)
	}
	if err := validateMeView(&me); err != nil {
		return nil, fmt.Errorf("users/me 时间字段: %w", err)
	}
	return &me, nil
}

// login 经公开登录入口取双 token 并建账号级 client（成功登录不消耗负向登录预算，U5）。
// 失败返回原始响应供调用方按状态分支（401 凭证不符 / 403 状态拒绝 / 429 锁定）。
func (a *Actor) login(ctx context.Context, password string) (*RawResponse, error) {
	body, err := json.Marshal(map[string]string{"email": a.Email, "password": password})
	if err != nil {
		return nil, err
	}
	resp, err := a.kit.HTTP.Do(ctx, RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/auth/login", Body: body,
		Header: http.Header{"Content-Type": []string{"application/json"}},
	})
	if err != nil {
		return nil, err
	}
	if resp.Status != http.StatusOK {
		return resp, nil
	}
	var tk loginTokens
	if err := json.Unmarshal(resp.Body, &tk); err != nil {
		return nil, fmt.Errorf("解码登录响应: %w", err)
	}
	if tk.AccessToken == "" || tk.RefreshToken == "" {
		return nil, fmt.Errorf("登录响应缺 access/refresh token")
	}
	userID, err := AccessTokenSubject(tk.AccessToken)
	if err != nil {
		return nil, fmt.Errorf("登录 token 缺本地限速所需 sub: %w", err)
	}
	client, err := a.kit.HTTP.ForAccount(userID)
	if err != nil {
		return nil, err
	}
	a.UserID = userID
	a.password = password
	a.accessToken = tk.AccessToken
	a.refreshToken = tk.RefreshToken
	a.mustChangePassword = tk.MustChangePassword
	a.http = client
	return resp, nil
}

// postChangePassword 仅提交改密（U6，204 无体）并跨秒边界，不重登。返回 nil 即服务端已落新 hash
// 并 RevokeAll——调用方须在此刻之后立即登记口令还原（纪律 3），不得等重登成功才登记（重登可能失败）。
func (a *Actor) postChangePassword(ctx context.Context, oldPassword, newPassword string) error {
	body, err := json.Marshal(map[string]string{"old_password": oldPassword, "new_password": newPassword})
	if err != nil {
		return err
	}
	resp, err := a.Do(ctx, RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/auth/change-password", Body: body,
		Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: a.UserID,
	})
	if err != nil {
		return err
	}
	if err := CheckStatus(resp, http.StatusNoContent); err != nil {
		return fmt.Errorf("change-password: %w", err)
	}
	if err := CheckNoBody(resp); err != nil {
		return fmt.Errorf("change-password: %w", err)
	}
	// GC37/J10：吊销时间戳与新 token iat 均为秒粒度，「iat 不晚于 revoked_at（含同秒）」fail-closed 拒绝。
	// 改密 RevokeAll 落在秒 T，若同秒重登新 token iat==T 会被 M4 拒（token has been revoked）；
	// 须跨过秒边界再重登（有界等待，非异步收敛 sleep）。
	waitNextSecond()
	return nil
}

// changePassword 改密（U6，204）成功后以新口令重新登录（改密吊销全部会话，须重登）。
// 宿主时钟回拨（已登记环境问题②）下重登有两种表现，都以有界重登重试处理——这是对环境抖动的鲁棒处理，
// 不放宽任何业务断言；预算内始终如此才报错：
//   - 重登请求的墙钟时刻早于刚写入的 revoked_at：服务端按「签发与吊销交错」fail-closed 直接回 401
//     （该拒绝不计入登录失败计数，重试不会触发账号 / IP 锁定）；
//   - 重登成功但 token 的 iat ≤ revoked_at（出生即吊销）：Me 探针 401。
func (a *Actor) changePassword(ctx context.Context, oldPassword, newPassword string) error {
	if err := a.postChangePassword(ctx, oldPassword, newPassword); err != nil {
		return err
	}
	lastStatus := 0
	for attempt := 0; attempt < 4; attempt++ {
		loginResp, err := a.login(ctx, newPassword)
		if err != nil {
			return err
		}
		lastStatus = loginResp.Status
		if lastStatus != http.StatusOK {
			if lastStatus != http.StatusUnauthorized || attempt == 3 {
				return fmt.Errorf("改密后重登失败 status=%d", lastStatus)
			}
			waitNextSecond()
			continue
		}
		if _, err := a.Me(ctx); err == nil {
			return nil
		}
		// Me 失败（可能出生即吊销）：跨秒边界后重登再探。
		waitNextSecond()
	}
	return fmt.Errorf("改密后重登持续失败（last status=%d；宿主时钟回拨，环境问题②）", lastStatus)
}

// waitNextSecond 有界等待至客户端时钟跨过当前秒（最多 3s），使后续签发的 token iat 严格晚于
// 同秒发生的 RevokeAll 吊销时间戳（GC37 含同秒 fail-closed）。客户端与服务端共享宿主时钟。
func waitNextSecond() {
	startSec := time.Now().Unix()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Unix() == startSec && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
}

// WaitNextSecond 是 waitNextSecond 的导出入口：有界等待至客户端时钟跨过当前秒（最多 3s），供套件在
// 「RevokeAll 之后重登」处调用（裁定 R7）。调用方不得以固定 sleep 代替——固定时长在宿主时钟回拨下
// 不保证跨过服务端落秒的 revoked_at。
func WaitNextSecond() { waitNextSecond() }

// RefreshTokens 经 refresh 入口续期（U6 rotation）。
func (a *Actor) RefreshTokens(ctx context.Context) error {
	body, err := json.Marshal(map[string]string{"refresh_token": a.refreshToken})
	if err != nil {
		return err
	}
	resp, err := a.kit.HTTP.Do(ctx, RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/auth/refresh", Body: body,
		Header: http.Header{"Content-Type": []string{"application/json"}},
	})
	if err != nil {
		return err
	}
	if err := CheckStatus(resp, http.StatusOK); err != nil {
		return fmt.Errorf("refresh: %w", err)
	}
	var tk loginTokens
	if err := json.Unmarshal(resp.Body, &tk); err != nil {
		return fmt.Errorf("解码 refresh 响应: %w", err)
	}
	if tk.AccessToken == "" || tk.RefreshToken == "" {
		return fmt.Errorf("refresh 响应缺 access/refresh token")
	}
	a.accessToken = tk.AccessToken
	a.refreshToken = tk.RefreshToken
	return nil
}

// Logout 登出（U6，204 无体）。服务端 RevokeAll 落在秒 T；引导管理员是跨用例共享入口身份，
// 下一用例紧接着登录若仍在秒 T，新 token iat==revoked_at 会被 M4 fail-closed 拒（GC37/J10 含同秒）。
// 故与改密/自助重置同口径：返回前跨过秒边界（有界等待，非异步收敛 sleep）。
func (a *Actor) Logout(ctx context.Context) error {
	resp, err := a.Do(ctx, RequestSpec{Method: http.MethodPost, Path: "/api/v1/auth/logout", BusinessID: a.UserID})
	if err != nil {
		return err
	}
	if err := CheckStatus(resp, http.StatusNoContent); err != nil {
		return fmt.Errorf("logout: %w", err)
	}
	if err := CheckNoBody(resp); err != nil {
		return err
	}
	waitNextSecond()
	return nil
}

// DialWS 以本 Actor 当前 access token 建 WS 连接（N1：`ws://…/ws/chat?token=<JWT>` 直连 notify-svc，
// 不经 gateway）。token 在内部拼接，调用方不接触裸 token——它属 GC46 禁入日志/证据的值，
// 不得经 t.Fatalf 或证据泄漏；wsURL 是不带 query 的基地址（Config.WSURL）。
func (a *Actor) DialWS(t *testing.T, ctx context.Context, wsURL string, autoPong bool) (*WSClient, error) {
	t.Helper()
	if a.accessToken == "" {
		return nil, fmt.Errorf("actor %s 未登录，无法建 WS 连接", MaskEmailInString(a.Email))
	}
	u, err := url.Parse(wsURL)
	if err != nil {
		return nil, fmt.Errorf("WS 基地址非法: %w", err)
	}
	q := u.Query()
	q.Set("token", a.accessToken)
	u.RawQuery = q.Encode()
	return DialWS(t, ctx, u.String(), autoPong)
}

// RefreshTokenValue 返回当前 refresh token（仅内存持有）。仅供 refresh 复用 / 吊销负向用例
// （IDN-001/006）构造「特定旧 token」的请求；绝不入证据/日志（GC46）。
func (a *Actor) RefreshTokenValue() string { return a.refreshToken }

// AccessTokenValue 返回当前 access token（仅内存持有）。仅供 WS 短 exp / 吊销负向用例构造
// 特定 token；绝不入证据/日志（GC46）。
func (a *Actor) AccessTokenValue() string { return a.accessToken }

// RefreshRaw 以指定 refresh token 调刷新入口（公开端点），返回原始响应供复用/吊销断言。
func RefreshRaw(ctx context.Context, kit *Kit, refreshToken string) (*RawResponse, error) {
	body, err := json.Marshal(map[string]string{"refresh_token": refreshToken})
	if err != nil {
		return nil, err
	}
	return kit.HTTP.Do(ctx, RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/auth/refresh", Body: body,
		Header: http.Header{"Content-Type": []string{"application/json"}},
	})
}

// DecodeTokens 解码登录/刷新响应的双 token（U6）。token 仅内存持有，不入证据。
func DecodeTokens(resp *RawResponse) (access, refresh string, err error) {
	var tk loginTokens
	if err := json.Unmarshal(resp.Body, &tk); err != nil {
		return "", "", fmt.Errorf("解码 token 响应: %w", err)
	}
	return tk.AccessToken, tk.RefreshToken, nil
}

// PasswordValue 返回当前口令（仅内存持有）。仅供需以已知口令重登的负向用例；绝不入证据（GC46）。
func (a *Actor) PasswordValue() string { return a.password }

// NewActorStub 构造一个未登录的身份句柄（供以已知 access token 读取 inbox 等只读断言）。
func NewActorStub(kit *Kit, userID, email, role string) *Actor {
	return &Actor{kit: kit, UserID: userID, Email: email, Role: role}
}

// SetAccessToken 以已知 access token 装配账号级 client（token 仅内存持有，不入证据）。
func (a *Actor) SetAccessToken(token string) error {
	a.accessToken = token
	c, err := a.kit.HTTP.ForAccount(a.UserID)
	if err != nil {
		return err
	}
	a.http = c
	return nil
}
