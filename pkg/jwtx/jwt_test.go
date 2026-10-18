// Package jwtx_test 是 jwtx 的外部测试包：本包只提供 JWT 算法与验签原语，
// 身份中间件在 pkg/middleware。
package jwtx_test

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 测试密钥取 ≥32B；testPrev 模拟轮换期的前驱密钥；
// testWrongSecret 为"与签发密钥不符"的对照密钥（不得复用真实值）。
const (
	testSecret      = "unit_test_jwt_secret_0123456789abcdef"
	testPrev        = "unit_test_prev_secret_0123456789abcdef"
	testWrongSecret = "unit_test_wrong_secret_0123456789abcd"
	testRegionID    = int8(3)
)

func TestGenerateAccessToken(t *testing.T) {
	tests := []struct {
		name     string
		userID   string
		role     string
		regionID int8
		secret   string
		wantErr  error
	}{
		{"valid", "user123", "customer", testRegionID, testSecret, nil},
		{"emptyUserID", "", "customer", testRegionID, testSecret, jwtx.ErrEmptySubject},
		{"invalidRole", "user123", "", testRegionID, testSecret, jwtx.ErrInvalidRole},
		{"unknownRole", "user123", "order_tracker", testRegionID, testSecret, jwtx.ErrInvalidRole},
		{"emptySecret", "user123", "customer", testRegionID, "", jwtx.ErrEmptySecret},
		{"zeroRegion", "user123", "customer", 0, testSecret, jwtx.ErrInvalidRegion},
		{"outOfRangeRegion", "user123", "customer", 10, testSecret, jwtx.ErrInvalidRegion},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, err := jwtx.GenerateAccessToken(tt.userID, tt.role, tt.regionID, tt.secret)
			if tt.wantErr != nil {
				assert.ErrorIs(t, err, tt.wantErr)
				assert.Empty(t, s, "签发失败不得返回 token 串")
				return
			}
			require.NoError(t, err)
			token, err := jwt.ParseWithClaims(s, &jwtx.CustomClaims{}, func(t *jwt.Token) (any, error) {
				return []byte(tt.secret), nil
			})
			require.NoError(t, err)
			assert.Equal(t, jwt.SigningMethodHS256, token.Method)
			assert.Equal(t, "k1", token.Header["kid"], "签发只用当前密钥（J12 kid 头）")
			claims, ok := token.Claims.(*jwtx.CustomClaims)
			require.True(t, ok)
			// claims 全集（8 项）：sub(user_id) / role / region_id / token_type /
			// iat / exp / iss / aud
			assert.Equal(t, tt.userID, claims.Subject, "用户标识的唯一载体是 sub")
			assert.Equal(t, tt.role, claims.Role)
			assert.Equal(t, tt.regionID, claims.RegionID)
			assert.Equal(t, "access", claims.TokenType)
			assert.Empty(t, claims.ID, "J12 不签发 jti")
			assert.Nil(t, claims.NotBefore, "J12 不签发 nbf")
			assert.Equal(t, "ceramic-trade", claims.Issuer)
			assert.Equal(t, jwt.ClaimStrings{"ceramic-trade-web"}, claims.Audience)
			assert.WithinDuration(t, time.Now(), claims.IssuedAt.Time, time.Second)
			assert.WithinDuration(t, time.Now().Add(15*time.Minute), claims.ExpiresAt.Time, time.Second)
		})
	}
}

func TestValidateAccessToken(t *testing.T) {
	validStr, err := jwtx.GenerateAccessToken("valid_user", "customer", testRegionID, testSecret)
	require.NoError(t, err)

	// token_type 非 access 的 JWT（持有共享密钥者可签出）必须被拒：refresh token 本身
	// 已不是 JWT，此用例防的是伪造 token 混入访问态。
	wrongType := signedTokenWith(testSecret, func(c *jwtx.CustomClaims) { c.TokenType = "refresh" })

	tests := []struct {
		name     string
		tokenStr string
		secret   string
		wantErr  error
	}{
		{"valid", validStr, testSecret, nil},
		{"expired", makeExpiredToken(testSecret), testSecret, jwtx.ErrTokenExpired},
		{"invalidSignature", validStr, "another_secret_value_0123456789abcd", jwtx.ErrTokenInvalidSignature},
		{"malformed", "invalid.token.here", testSecret, jwtx.ErrTokenMalformed},
		{"wrongTokenType", wrongType, testSecret, jwtx.ErrTokenTypeMismatch},
		{"emptySecret", validStr, "", jwtx.ErrEmptySecret},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			claims, err := jwtx.ValidateAccessToken(tt.tokenStr, tt.secret)
			if tt.wantErr != nil {
				assert.ErrorIs(t, err, tt.wantErr)
				assert.Nil(t, claims)
			} else {
				assert.NoError(t, err)
				assert.NotNil(t, claims)
				assert.Equal(t, "access", claims.TokenType)
				assert.Equal(t, "valid_user", claims.Subject)
				assert.Equal(t, testRegionID, claims.RegionID)
			}
		})
	}
}

// TestValidateAccessToken_RejectsNoneAlgorithm 防 algorithm confusion：
// 即使攻击者手工构造 alg=none 的 token，validator 必须拒绝，并归入
// ErrTokenMalformed 哨兵（调用方据此映射 401，不得落入 503 分支）。
func TestValidateAccessToken_RejectsNoneAlgorithm(t *testing.T) {
	// header: {"alg":"none","typ":"JWT"} → base64url
	const noneHeader = "eyJhbGciOiJub25lIiwidHlwIjoiSldUIn0"
	payload := payloadOf(t, map[string]any{
		"sub": "attacker", "role": "admin", "region_id": 3,
		"exp": time.Now().Add(time.Hour).Unix(), "token_type": "access",
		"iss": "ceramic-trade", "aud": []string{"ceramic-trade-web"},
	})
	maliciousToken := noneHeader + "." + payload + "."

	_, err := jwtx.ValidateAccessToken(maliciousToken, testSecret)
	require.Error(t, err, "alg=none token must be rejected")
	assert.ErrorIs(t, err, jwtx.ErrTokenMalformed)
}

// TestValidateAccessToken_RejectsNonHS256 锁「固定 HS256」：同一对称密钥下
// 签出的 HS384 / HS512 token 一律拒绝（白名单不得放宽到 HMAC 全族）。
func TestValidateAccessToken_RejectsNonHS256(t *testing.T) {
	for _, m := range []*jwt.SigningMethodHMAC{jwt.SigningMethodHS384, jwt.SigningMethodHS512} {
		t.Run(m.Alg(), func(t *testing.T) {
			tok := jwt.NewWithClaims(m, signedClaims())
			s, err := tok.SignedString([]byte(testSecret))
			require.NoError(t, err)

			_, err = jwtx.ValidateAccessToken(s, testSecret)
			assert.ErrorIs(t, err, jwtx.ErrTokenMalformed,
				"非 HS256 的 HMAC 变体同样归入 ErrTokenMalformed")
		})
	}
}

// TestValidateAccessToken_ClaimsWhitelist 锁「claims 逐项校验」：
// iss / aud 不符、缺 exp、缺 iat（或 iat 落在未来）、region_id 越界一律拒绝
// （库默认对 exp / iat 的存在性都不强制，故必需性必须由本包显式兜住）。
func TestValidateAccessToken_ClaimsWhitelist(t *testing.T) {
	mkToken := func(mutate func(*jwtx.CustomClaims)) string {
		return signedTokenWith(testSecret, mutate)
	}

	tests := []struct {
		name  string
		token string
	}{
		{"missingExp", mkToken(func(c *jwtx.CustomClaims) { c.ExpiresAt = nil })},
		{"foreignIssuer", mkToken(func(c *jwtx.CustomClaims) { c.Issuer = "other-system" })},
		{"foreignAudience", mkToken(func(c *jwtx.CustomClaims) { c.Audience = jwt.ClaimStrings{"other-aud"} })},
		{"missingIat", mkToken(func(c *jwtx.CustomClaims) { c.IssuedAt = nil })},
		{"futureIat", mkToken(func(c *jwtx.CustomClaims) {
			c.IssuedAt = jwt.NewNumericDate(time.Now().Add(time.Hour))
		})},
		{"regionOutOfRange", mkToken(func(c *jwtx.CustomClaims) { c.RegionID = 0 })},
		// 空 sub 与缺失同形（RegisteredClaims 的 sub 带 omitempty，空串即 JSON 缺字段），
		// 一个用例同时覆盖两者（验签侧与签发侧 ErrEmptySubject 同口径拒绝）。
		{"emptyOrMissingSub", mkToken(func(c *jwtx.CustomClaims) { c.Subject = "" })},
		{"roleNotInWhitelist", mkToken(func(c *jwtx.CustomClaims) { c.Role = "hacker" })},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := jwtx.ValidateAccessToken(tt.token, testSecret)
			assert.ErrorIs(t, err, jwtx.ErrTokenMalformed,
				"iss/aud 不符、缺 exp / iat、空 sub、role 非白名单、region_id 越界均属客户端可构造输入，必须归入哨兵（映射 401）")
		})
	}
}

// TestSecretRotation_AccessTokenSurvivesRotation 覆盖「密钥轮换后会话存活」
// 的 access 侧：旧密钥签发的 token 在轮换后（新密钥为当前、旧密钥降为 prev）
// 仍可验签；未提供 prev 时必须失败——否则等于没做轮换门。
func TestSecretRotation_AccessTokenSurvivesRotation(t *testing.T) {
	// 轮换前：以旧密钥（当时的当前密钥）签发
	oldKey := testPrev
	tok, err := jwtx.GenerateAccessToken("user123", "customer", testRegionID, oldKey)
	require.NoError(t, err)

	// 轮换后：当前 = testSecret，前驱 = oldKey
	claims, err := jwtx.ValidateAccessToken(tok, testSecret, oldKey)
	require.NoError(t, err, "轮换后前驱密钥签发的 token 仍可验签（prev 保留 ≥15min）")
	assert.Equal(t, "user123", claims.Subject)

	_, err = jwtx.ValidateAccessToken(tok, testSecret)
	assert.ErrorIs(t, err, jwtx.ErrTokenInvalidSignature, "不认 prev 时应当验签失败")

	// 当前密钥签发的 token 与 prev 无关
	current, err := jwtx.GenerateAccessToken("user123", "customer", testRegionID, testSecret)
	require.NoError(t, err)
	_, err = jwtx.ValidateAccessToken(current, testSecret, oldKey)
	assert.NoError(t, err)
	_, err = jwtx.ValidateAccessToken(current, testSecret)
	assert.NoError(t, err)
}

// TestValidateAccessToken_KidRouting 锁 kid → 密钥路由（双密钥轮换的安全侧）：
// 标 `k0` 的 token 只认前驱密钥——配了 prev 才放行，未配 prev 一律拒绝；把 `k0` 前置
// 挂在当前密钥签出的 token 上，不得因「先当前后 prev」的回退被放行。
func TestValidateAccessToken_KidRouting(t *testing.T) {
	sign := func(kid, secret string) string {
		tok := jwt.NewWithClaims(jwt.SigningMethodHS256, signedClaims())
		tok.Header["kid"] = kid
		s, err := tok.SignedString([]byte(secret))
		require.NoError(t, err)
		return s
	}

	claims, err := jwtx.ValidateAccessToken(sign("k0", testPrev), testSecret, testPrev)
	require.NoError(t, err, "前驱密钥签发且标 k0 的 token：配了 prev 应放行")
	assert.Equal(t, "user123", claims.Subject)

	_, err = jwtx.ValidateAccessToken(sign("k0", testPrev), testSecret)
	assert.ErrorIs(t, err, jwtx.ErrTokenMalformed, "标 k0 但未配置前驱密钥 → 拒绝")

	_, err = jwtx.ValidateAccessToken(sign("k0", testSecret), testSecret, testPrev)
	assert.ErrorIs(t, err, jwtx.ErrTokenInvalidSignature, "标 k0 但由当前密钥签出 → 不得放行")

	// k1 与缺省 kid 走「先当前后 prev」的弱绑定：轮换前以当时
	// k1 签发的 token header 标 k1，轮换后该密钥降为 prev——若 k1 收紧为「只认当前
	// 密钥」，这批旧 token 会立刻失效，轮换即全量强制重新登录（违背平滑轮换）。
	// 本用例锁死该行为。
	_, err = jwtx.ValidateAccessToken(sign("k1", testPrev), testSecret, testPrev)
	assert.NoError(t, err, "标 k1 但由前任密钥签出：轮换后旧 token 仍须验过（弱绑定为预期口径）")

	_, err = jwtx.ValidateAccessToken(signedTokenWith(testPrev, nil), testSecret, testPrev)
	assert.NoError(t, err, "缺省 kid 按先当前后 prev 回退：prev 签名可验过")
}

// TestTokenValidator_ConcurrentUse 锁校验器的并发安全前提：该校验器在
// 构造期建一次、此后被全部并发请求共享（每请求一次调用）。当前实现只读捕获的
// keyfunc 状态，本用例在 -race 下把该前提钉住。
func TestTokenValidator_ConcurrentUse(t *testing.T) {
	valid, err := jwtx.GenerateAccessToken("user123", "customer", testRegionID, testSecret)
	require.NoError(t, err)
	expired := makeExpiredToken(testSecret)
	malformed := "invalid.token.here"

	v, err := jwtx.NewTokenValidator(testSecret)
	require.NoError(t, err)

	const (
		workers = 8
		perWkr  = 100
	)
	var wg sync.WaitGroup
	for w := range workers {
		// Go 1.25+ 的 WaitGroup.Go 取代Add(1)+go+defer Done() 三件套
		wg.Go(func() {
			for range perWkr {
				if c, err := v(valid); err != nil || c.Subject != "user123" {
					t.Errorf("worker %d:有效 token 校验失败: %v", w, err)
					return
				}
				if _, err := v(expired); !errors.Is(err, jwtx.ErrTokenExpired) {
					t.Errorf("worker %d: 过期 token 应归ErrTokenExpired，实际 %v", w, err)
					return
				}
				if _, err := v(malformed); !errors.Is(err, jwtx.ErrTokenMalformed) {
					t.Errorf("worker %d: 畸形 token 应归 ErrTokenMalformed，实际 %v", w, err)
					return
				}
				// refresh 密文封装同一路径并发（HKDF 派生点为可复用装配体）
				c, err := jwtx.NewPayloadCipher(testSecret)
				if err != nil {
					t.Errorf("worker %d: 派生装配体失败: %v", w, err)
					return
				}
				ct, err := c.Encrypt("token-for-worker")
				if err != nil {
					t.Errorf("worker %d:封装失败: %v", w, err)
					return
				}
				if got, err := c.Decrypt(ct); err != nil || got != "token-for-worker" {
					t.Errorf("worker %d: 解密往返失败: %v", w, err)
					return
				}
			}
		})
	}
	wg.Wait()
}

// mustGenerate 签发一枚合法 access token，失败即测试失败。
func mustGenerate(t *testing.T, userID, role string, regionID int8, secret string) string {
	t.Helper()
	tok, err := jwtx.GenerateAccessToken(userID, role, regionID, secret)
	require.NoError(t, err)
	return tok
}

// kidSignedToken 用指定 kid 头签出一枚合法 claims 的 token。
func kidSignedToken(t *testing.T, kid, secret string) string {
	t.Helper()
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, signedClaims())
	tok.Header["kid"] = kid
	s, err := tok.SignedString([]byte(secret))
	require.NoError(t, err)
	return s
}

// --- helpers ---

// signedClaims 构造一枚符合 claims 契约的 access claims（供逐个字段变异用例复用）。
func signedClaims() *jwtx.CustomClaims {
	now := time.Now()
	return &jwtx.CustomClaims{
		Role:      "customer",
		RegionID:  testRegionID,
		TokenType: "access",
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   "user123",
			ExpiresAt: jwt.NewNumericDate(now.Add(time.Hour)),
			IssuedAt:  jwt.NewNumericDate(now),
			Issuer:    "ceramic-trade",
			Audience:  jwt.ClaimStrings{"ceramic-trade-web"},
		},
	}
}

// signedTokenWith 用给定密钥签出可变异的 claims（手工构造"客户端可构造"样本）。
func signedTokenWith(secret string, mutate func(*jwtx.CustomClaims)) string {
	claims := signedClaims()
	if mutate != nil {
		mutate(claims)
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	s, err := token.SignedString([]byte(secret))
	if err != nil {
		panic("signedTokenWith: " + err.Error())
	}
	return s
}

// makeExpiredToken 生成一枚已过期的 access token。
func makeExpiredToken(secret string) string {
	return signedTokenWith(secret, func(c *jwtx.CustomClaims) {
		c.ExpiresAt = jwt.NewNumericDate(time.Now().Add(-time.Second))
	})
}

// payloadOf 把给定 claims 序列化为 base64url JSON（只用于手工构造攻击样本的
// payload 段，不做签名）。
func payloadOf(t *testing.T, claims map[string]any) string {
	t.Helper()
	b, err := json.Marshal(claims)
	require.NoError(t, err)
	return base64.RawURLEncoding.EncodeToString(b)
}

// TestNewTokenValidator_EmptySecretFailFast 锁空 secret 的返回路径：必须
// 返回 ErrEmptySecret 且 validator 为 nil（fail-fast，不得静默装配）。
func TestNewTokenValidator_EmptySecretFailFast(t *testing.T) {
	v, err := jwtx.NewTokenValidator("")
	require.Error(t, err, "空密钥必须 fail-fast（[]byte(\"\") 是合法 HMAC 密钥）")
	assert.ErrorIs(t, err, jwtx.ErrEmptySecret)
	assert.Nil(t, v, "校验失败时不得返回可被调用的 validator")

	// prevSecret 给了也不能掩盖空当前密钥
	v, err = jwtx.NewTokenValidator("", testPrev)
	assert.ErrorIs(t, err, jwtx.ErrEmptySecret)
	assert.Nil(t, v)

	// 非空路径：构造成功且可用
	v, err = jwtx.NewTokenValidator(testSecret)
	require.NoError(t, err)
	require.NotNil(t, v)
	tok, err := jwtx.GenerateAccessToken("user123", "customer", testRegionID, testSecret)
	require.NoError(t, err)
	claims, err := v(tok)
	require.NoError(t, err)
	assert.Equal(t, "user123", claims.Subject)
}

// TestTokenValidator_MatchesValidateAccessToken 锁「两入口验签口径完全同源」：
// 同一批样本 token 经NewTokenValidator 预建校验器与经 ValidateAccessToken 必须给出
// **同一结论**（同哨兵 + 同 claims）。这两条入口分别服务每请求高频路径（预建校验器）
// 与对外导出的 ValidateAccessToken；一旦语义分叉，调用方按不同入口得到不同鉴权结果
// 而无任何编译期提示，故用本用例锁死。
func TestTokenValidator_MatchesValidateAccessToken(t *testing.T) {
	rotateNew, rotateOld := testSecret, testPrev

	samples := []struct {
		name string
		tok  string
		prev []string
	}{
		{"valid", mustGenerate(t, "user123", "customer", testRegionID, rotateNew), nil},
		{"expired", makeExpiredToken(rotateNew), nil},
		{"malformed", "invalid.token.here", nil},
		{"wrongTokenType", signedTokenWith(rotateNew, func(c *jwtx.CustomClaims) { c.TokenType = "refresh" }), nil},
		{"futureIat", signedTokenWith(rotateNew, func(c *jwtx.CustomClaims) {
			c.IssuedAt = jwt.NewNumericDate(time.Now().Add(time.Hour))
		}), nil},
		{"regionOutOfRange", signedTokenWith(rotateNew, func(c *jwtx.CustomClaims) { c.RegionID = 0 }), nil},
		{"emptySub", signedTokenWith(rotateNew, func(c *jwtx.CustomClaims) { c.Subject = "" }), nil},
		{"kidK0NoPrev", signedTokenWith(rotateOld, nil), nil},
		// prev 已配置：k0 走前驱密钥须过；k0 由当前密钥签出须拒
		{"kidK0WithPrev", signedTokenWith(rotateOld, nil), []string{rotateOld}},
		{"kidK0SignedByCurrent", kidSignedToken(t, "k0", rotateNew), []string{rotateOld}},
	}

	for _, s := range samples {
		t.Run(s.name, func(t *testing.T) {
			// 构造期预建一次，逐请求只调校验器
			v, err := jwtx.NewTokenValidator(rotateNew, s.prev...)
			require.NoError(t, err)

			gotClaims, gotErr := v(s.tok)
			wantClaims, wantErr := jwtx.ValidateAccessToken(s.tok, rotateNew, s.prev...)

			// 错误判定必须一致（同一哨兵），不得一侧 401 一侧裸error
			assert.Equal(t, sentinelOf(wantErr), sentinelOf(gotErr),
				"两入口对同一 token 的判定必须一致")
			if wantErr == nil {
				require.NoError(t, gotErr)
				// claims 逐项相同（同源意味着连签发细节都一样）
				if assert.NotNil(t, gotClaims) && assert.NotNil(t, wantClaims) {
					assert.Equal(t, wantClaims.Subject, gotClaims.Subject)
					assert.Equal(t, wantClaims.Role, gotClaims.Role)
					assert.Equal(t, wantClaims.RegionID, gotClaims.RegionID)
					assert.Equal(t, wantClaims.TokenType, gotClaims.TokenType)
					assert.Equal(t, wantClaims.ExpiresAt, gotClaims.ExpiresAt)
					assert.Equal(t, wantClaims.IssuedAt, gotClaims.IssuedAt)
				}
				return
			}
			assert.Nil(t, gotClaims)
		})
	}
}

// sentinelOf 把 error 归一到 jwtx 的哨兵身份（用于两入口对照；nil 原样返回）。
func sentinelOf(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, jwtx.ErrTokenExpired):
		return jwtx.ErrTokenExpired
	case errors.Is(err, jwtx.ErrTokenInvalidSignature):
		return jwtx.ErrTokenInvalidSignature
	case errors.Is(err, jwtx.ErrTokenMalformed):
		return jwtx.ErrTokenMalformed
	case errors.Is(err, jwtx.ErrTokenTypeMismatch):
		return jwtx.ErrTokenTypeMismatch
	case errors.Is(err, jwtx.ErrEmptySecret):
		return jwtx.ErrEmptySecret
	default:
		return errors.New("unclassified: " + err.Error())
	}
}
