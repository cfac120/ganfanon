// 本文件不调用 setFileLogger——StatsAuthenticator 不落日志（纯判定件），
// 因此测试与全局 logger 生命周期无关，可安全并行于其他 grpcx 测试。
package grpcx_test

import (
	"context"
	"testing"

	"github.com/cfac120/ganfanon/pkg/grpcx"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

const (
	statsTestSecret = "0123456789abcdef0123456789abcdef" // ≥32B，HS256 可用
	statsTestPrev   = "fedcba9876543210fedcba9876543210"
)

// statsAuthCtx 构造带 incoming metadata 的调用上下文；token 为空串表示"有头但值为空"。
func statsAuthCtx(t *testing.T, token string) context.Context {
	t.Helper()
	md := metadata.New(map[string]string{grpcx.MDKeyAuthorization: "Bearer " + token})
	return metadata.NewIncomingContext(t.Context(), md)
}

// signedAs 用指定密钥签发该角色的 access token。
func signedAs(t *testing.T, userID, role, secret string) string {
	t.Helper()
	tok, err := jwtx.GenerateAccessToken(userID, role, 1, secret)
	require.NoError(t, err)
	return tok
}

func newViewerAuth(prev string) *grpcx.StatsAuthenticator {
	return grpcx.NewStatsAuthenticator("test-svc", statsTestSecret, prev, grpcx.StatsViewerRoles()...)
}

// TestStatsAuth_MissingMetadata 锁 fail-closed：ctx 无 incoming metadata 与头值为空同样拒判，
// 不得放行成"匿名可读统计"。
func TestStatsAuth_MissingMetadata(t *testing.T) {
	auth := newViewerAuth("")

	_, err := auth.Authenticate(t.Context())
	require.Equal(t, codes.PermissionDenied, status.Code(err))

	_, err = auth.Authenticate(statsAuthCtx(t, ""))
	require.Equal(t, codes.PermissionDenied, status.Code(err))
	assert.Contains(t, err.Error(), "test-svc: missing authorization metadata")
}

// TestStatsAuth_InvalidToken 锁坏 token / 他钥签发的 token 一律 PermissionDenied
// （属客户端身份问题，不得映射成 Internal 或降级放行）。
func TestStatsAuth_InvalidToken(t *testing.T) {
	auth := newViewerAuth("")

	_, err := auth.Authenticate(statsAuthCtx(t, "garbage"))
	require.Equal(t, codes.PermissionDenied, status.Code(err))
	assert.Contains(t, err.Error(), "invalid access token")

	other := signedAs(t, "u-1", jwtx.RoleAdmin, statsTestPrev)
	_, err = auth.Authenticate(statsAuthCtx(t, other))
	require.Equal(t, codes.PermissionDenied, status.Code(err))
}

// TestStatsAuth_RoleGate 锁角色门禁：终端客户与供应商不在统计角色集，四个内部角色均在。
func TestStatsAuth_RoleGate(t *testing.T) {
	auth := newViewerAuth("")

	for _, denied := range []string{jwtx.RoleCustomer, jwtx.RoleSupplier} {
		_, err := auth.Authenticate(statsAuthCtx(t, signedAs(t, "u-1", denied, statsTestSecret)))
		require.Equal(t, codes.PermissionDenied, status.Code(err), "role=%s", denied)
		assert.Contains(t, err.Error(), "role not permitted for stats")
	}

	for _, allowed := range grpcx.StatsViewerRoles() {
		claims, err := auth.Authenticate(statsAuthCtx(t, signedAs(t, "u-"+allowed, allowed, statsTestSecret)))
		require.NoError(t, err, "role=%s", allowed)
		require.NotNil(t, claims)
		assert.Equal(t, "u-"+allowed, claims.Subject)
		assert.Equal(t, allowed, claims.Role)
	}
}

// TestStatsAuth_PrevSecret 锁双密钥轮换：前驱密钥签发的旧 token 在保留期内仍可用（先当前后 prev）。
func TestStatsAuth_PrevSecret(t *testing.T) {
	auth := newViewerAuth(statsTestPrev)

	claims, err := auth.Authenticate(statsAuthCtx(t, signedAs(t, "u-1", jwtx.RoleAdmin, statsTestPrev)))
	require.NoError(t, err)
	assert.Equal(t, jwtx.RoleAdmin, claims.Role)
}

// TestStatsAuth_AdminImpliesSeniorAdmin 锁"管理员 ⊇ 高级管理员"的单一包含关系：
// 只传 admin 时 senior_admin 自动放行，服务侧不必补写。
func TestStatsAuth_AdminImpliesSeniorAdmin(t *testing.T) {
	auth := grpcx.NewStatsAuthenticator("test-svc", statsTestSecret, "", jwtx.RoleAdmin)

	_, err := auth.Authenticate(statsAuthCtx(t, signedAs(t, "u-1", jwtx.RoleSeniorAdmin, statsTestSecret)))
	require.NoError(t, err)
}

// TestStatsAuth_OtherRolesNotExtended 锁其余角色不做任何隐式扩展：
// 只传 sales 时 inspector 不得被顺带放行。
func TestStatsAuth_OtherRolesNotExtended(t *testing.T) {
	auth := grpcx.NewStatsAuthenticator("test-svc", statsTestSecret, "", jwtx.RoleSales)

	_, err := auth.Authenticate(statsAuthCtx(t, signedAs(t, "u-1", jwtx.RoleInspector, statsTestSecret)))
	require.Equal(t, codes.PermissionDenied, status.Code(err))
}

// TestStatsAuth_ConstructorFailFast 锁装配期 fail-fast：空 secret 与空白名单都在构造期 panic，
// 不留"构造成功但门禁静默失效"的运行期分支（空串角色同样不入集）。
func TestStatsAuth_ConstructorFailFast(t *testing.T) {
	assert.Panics(t, func() {
		grpcx.NewStatsAuthenticator("test-svc", "", "", grpcx.StatsViewerRoles()...)
	})
	assert.Panics(t, func() {
		grpcx.NewStatsAuthenticator("test-svc", statsTestSecret, "")
	})
	assert.Panics(t, func() {
		grpcx.NewStatsAuthenticator("test-svc", statsTestSecret, "", "  ")
	})
}

// TestStatsAuth_BlankAndDuplicateRolesNormalized 锁白名单构造对空串与重复项的归一：
// 重复角色只入集一次，空串被过滤后仍按其余项判定（不得因空串把集合判空而 panic）。
func TestStatsAuth_BlankAndDuplicateRolesNormalized(t *testing.T) {
	auth := grpcx.NewStatsAuthenticator("test-svc", statsTestSecret, "", jwtx.RoleSales, "", jwtx.RoleSales)

	_, err := auth.Authenticate(statsAuthCtx(t, signedAs(t, "u-1", jwtx.RoleSales, statsTestSecret)))
	require.NoError(t, err)

	_, err = auth.Authenticate(statsAuthCtx(t, signedAs(t, "u-1", jwtx.RoleAdmin, statsTestSecret)))
	require.Equal(t, codes.PermissionDenied, status.Code(err))
}

// TestStatsViewerRoles_ReturnsFreshSlice 锁角色集合返回新切片：
// 调用方改写返回值不得影响后续构造（共享底层数组会让白名单被就地篡改）。
func TestStatsViewerRoles_ReturnsFreshSlice(t *testing.T) {
	first := grpcx.StatsViewerRoles()
	require.Len(t, first, 4)
	first[0] = "tampered"

	second := grpcx.StatsViewerRoles()
	assert.Equal(t, jwtx.RoleSales, second[0])
}
