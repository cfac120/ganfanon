// Package ratelimit 装配 gateway 的 IP / 角色双维度进程内令牌桶（GW3、GW3a–GW3e、
// GW16②、FE4、M1–M3）。
//
// 本包只做**装配与校验**：令牌补充、过期清理、429 文案与审计全部由 pkg/middleware
// (M3) 承担，此处不写第二份实现、不读写 Redis `ratelimit:*`（GC17 预留键，GW3）。
//
// 链路顺序（安全契约，不得调换）：
//
//	NormalizeIP → CORSHeaders → SecurityHeaders → ipOnly
//	  → (CORS 预检 / 本地公开处理) → auth → roleOnly → role gate / handler
//
// CORSHeaders 必须在 ipOnly 外层，使 IP 限流的 429 也带 CORS 头（GW15）；
// 鉴权失败（401/403）的请求已先经 IP 限流，无效 token 洪水不能绕过限流去刷
// auth_failed 审计（GW3 ⑤ / GW16①）。NormalizeIP / CORSHeaders / SecurityHeaders
// 由 internal/proxy 产出、internal/router 实际挂载。
package ratelimit

import (
	"fmt"
	"math"

	"github.com/cfac120/ganfanon/pkg/jwtx"
)

// GW3a / GW3d 的 IP 维度部署默认值。**角色维度没有代码默认**（GW3b）：
// 某角色的 env 未注入即该角色不限流，6 档由部署显式注入。
// DefaultIPRPS 是 RATELIMIT_IP_RPS 未注入时的代码默认值；burst 一律经 BurstForRPS 由 rps 派生。
const DefaultIPRPS = 10

// Options 是 cmd 解析 env 后传入的已解析配置。本包不读环境变量（ST8）。
type Options struct {
	// IPRPS 每 IP 速率；0 = 禁用 IP 维度（M3 合法取值）。
	IPRPS int
	// IPBurst 每 IP 桶容量，由调用侧经 BurstForRPS 计算后显式传入（GW3d）。
	IPBurst int
	// RoleRPS 角色 → 速率。只接受 6 角色，未配置的角色不限流。
	RoleRPS map[string]int
	// RoleBurst 可选 burst 覆盖，键必须在 RoleRPS 内。生产装配不传，
	// 供集成测试压低 burst 以确定性触顶。
	RoleBurst map[string]int
}

// BurstForRPS 是 GW3d「调用侧计算 burst = rps × 2」的唯一落点：
// 乘法前检查正数与溢出，避免 rps*2 静默回绕成负数后带病启动。
func BurstForRPS(rps int) (int, error) {
	if rps <= 0 {
		return 0, fmt.Errorf("ratelimit: rps 必须为正数，got %d", rps)
	}
	if rps > math.MaxInt/2 {
		return 0, fmt.Errorf("ratelimit: rps=%d 乘 2 溢出 int", rps)
	}
	return rps * 2, nil
}

// validate 只读校验，不就地改写入参 map。非法配置一律构造期 error 供 cmd fail-fast，
// 与 M3 的 validate 同口径（角色 rps=0 属配置错误而非「禁用」）。
func (o Options) validate() error {
	if o.IPRPS < 0 {
		return fmt.Errorf("ratelimit: IPRPS 必须 >= 0，got %d", o.IPRPS)
	}
	if o.IPRPS > math.MaxInt/2 {
		return fmt.Errorf("ratelimit: IPRPS=%d 乘 2 溢出 int", o.IPRPS)
	}
	if o.IPRPS > 0 {
		if o.IPBurst <= 0 {
			return fmt.Errorf("ratelimit: IPRPS>0 时 IPBurst 必须 > 0，got %d", o.IPBurst)
		}
		if o.IPBurst < o.IPRPS {
			return fmt.Errorf("ratelimit: IPBurst 必须 >= IPRPS（GW3d），got %d < %d", o.IPBurst, o.IPRPS)
		}
	}
	for role, rps := range o.RoleRPS {
		if !jwtx.ValidRole(role) {
			return fmt.Errorf("ratelimit: 未知角色 %q（GW3b 只含 6 角色，无 order_tracker 档）", role)
		}
		if rps <= 0 {
			return fmt.Errorf("ratelimit: 角色 %s 的 rps 必须为正数，got %d", role, rps)
		}
		if rps > math.MaxInt/2 {
			return fmt.Errorf("ratelimit: 角色 %s 的 rps=%d 乘 2 溢出 int", role, rps)
		}
	}
	for role, burst := range o.RoleBurst {
		rps, ok := o.RoleRPS[role]
		if !ok {
			return fmt.Errorf("ratelimit: RoleBurst 的键 %q 不在 RoleRPS 内", role)
		}
		if burst <= 0 {
			return fmt.Errorf("ratelimit: 角色 %s 的 burst 必须为正数，got %d", role, burst)
		}
		if burst < rps {
			return fmt.Errorf("ratelimit: 角色 %s 的 burst 必须 >= rps（GW3d），got %d < %d", role, burst, rps)
		}
	}
	return nil
}

// effectiveIPBurst 在 IP 维度禁用时归一 burst 为 0，避免把无意义的容量传给 M3。
func (o Options) effectiveIPBurst() int {
	if o.IPRPS <= 0 {
		return 0
	}
	return o.IPBurst
}
