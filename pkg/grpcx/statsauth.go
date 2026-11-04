package grpcx

import (
	"context"
	"strings"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// MDKeyAuthorization 是 gRPC metadata 中终端用户 JWT 的 key。
// REST 边界的身份载体是同名 HTTP header，网关透传时沿用小写形式（gRPC metadata 键一律小写）。
const MDKeyAuthorization = "authorization"

// bearerPrefix 是 authorization 取值的 scheme 前缀（含尾随空格）。
const bearerPrefix = "Bearer "

// StatsViewerRoles 返回内部员工统计接口的查看角色集合（销售 / 驻场监造 / 管理员 / 高级管理员）。
//
// 集合只在本包定义一次：各被调服务的统计接口一律取本函数，不得再各自复制一份角色表
// （多份同值集合只能靠注释同步，是漂移源）。
func StatsViewerRoles() []string {
	return []string{jwtx.RoleSales, jwtx.RoleInspector, jwtx.RoleAdmin, jwtx.RoleSeniorAdmin}
}

// StatsAuthenticator 校验由网关透传的终端用户 access token，并对统计类只读接口做角色门禁。
//
// 它不是 [NewServerUnaryInterceptors] 标准一元链的一环（那条链层序固定、服务不得自行裁剪），
// 而是按方法选择性使用的业务前置，因此以显式调用的形态提供，在 handler 入口调用一次：
//
//	auth := grpcx.NewStatsAuthenticator("order-svc", secret, prevSecret, grpcx.StatsViewerRoles()...)
//	claims, err := auth.Authenticate(ctx) // 失败即 codes.PermissionDenied，不降级放行
//
// 密钥一律由构造参数注入，本包不读环境变量、不持有全局密钥态。
//
// 装配期 fail-fast（panic）：secret 为空、或 allowedRoles 过滤空串后为空。两者都会让门禁
// 静默失效——空 secret 的验签可能放行伪造 token，空白名单若按"无限制"解释则等于放开全部角色。
type StatsAuthenticator struct {
	validate jwtx.TokenValidator
	roles    map[string]struct{}
	service  string
}

// NewStatsAuthenticator 以当前密钥与可选前驱密钥构造校验器（验签先当前、后前驱）。
//
// serviceName 只用于错误消息前缀，便于调用方定位是哪个被调服务拒了请求；空串不属装配错误
// （消息前缀缺失不影响判定），故不作校验。
//
// allowedRoles 含 admin 而不含 senior_admin 时自动追加 senior_admin——即"管理员 ⊇ 高级管理员"
// 的唯一包含关系，与 HTTP 侧 RequireRole 的处理同源，路由处不必逐处补写。
func NewStatsAuthenticator(serviceName, secret, prevSecret string, allowedRoles ...string) *StatsAuthenticator {
	if strings.TrimSpace(secret) == "" {
		panic("grpcx: StatsAuthenticator requires a non-empty JWT secret")
	}
	roles := make(map[string]struct{}, len(allowedRoles)+1)
	var hasAdmin, hasSenior bool
	for _, r := range allowedRoles {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		roles[r] = struct{}{}
		switch r {
		case jwtx.RoleAdmin:
			hasAdmin = true
		case jwtx.RoleSeniorAdmin:
			hasSenior = true
		}
	}
	if hasAdmin && !hasSenior {
		roles[jwtx.RoleSeniorAdmin] = struct{}{}
	}
	if len(roles) == 0 {
		panic("grpcx: StatsAuthenticator requires at least one allowed role")
	}
	var prev []string
	if prevSecret != "" {
		prev = append(prev, prevSecret)
	}
	validate, err := jwtx.NewTokenValidator(secret, prev...)
	if err != nil {
		panic("grpcx: StatsAuthenticator token validator: " + err.Error())
	}
	return &StatsAuthenticator{validate: validate, roles: roles, service: serviceName}
}

// Authenticate 从 incoming metadata 取 authorization 的 Bearer token，验签后判定角色白名单。
//
// 成功返回 claims（含 sub / role / region_id），调用方可据 sub 做按人范围过滤（如只统计本人
// 名下数据）；缺 metadata、缺 authorization 键、去前缀后 token 为空、验签失败（过期 / 算法不符 /
// 签名无效）、角色不符一律 codes.PermissionDenied——fail-closed，不降级放行、不返回部分聚合结果。
//
// 返回的 error 已是 gRPC status 错误，调用方直接上抛即可，不得再包装成 Internal。
func (a *StatsAuthenticator) Authenticate(ctx context.Context) (*jwtx.CustomClaims, error) {
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return nil, a.deny("missing authorization metadata")
	}
	values := md.Get(MDKeyAuthorization)
	if len(values) == 0 {
		return nil, a.deny("missing authorization metadata")
	}
	token := strings.TrimSpace(strings.TrimPrefix(values[0], bearerPrefix))
	if token == "" {
		// 有头但取不到 token（值为空、或只有 "Bearer " 前缀）：属未认证，不进入验签分支
		return nil, a.deny("missing authorization metadata")
	}
	claims, err := a.validate(token)
	if err != nil {
		return nil, a.deny("invalid access token")
	}
	if _, ok := a.roles[claims.Role]; !ok {
		return nil, a.deny("role not permitted for stats")
	}
	return claims, nil
}

// deny 构造带本服务名前缀的 PermissionDenied。消息文本只说明拒判类别，不含内部角色名与
// 密钥信息——该类消息会经 gRPC 到达调用方日志，属对外可见面。
func (a *StatsAuthenticator) deny(reason string) error {
	return status.Error(codes.PermissionDenied, a.service+": "+reason)
}
