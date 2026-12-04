package proxy

import (
	"net"
	"net/netip"
	"strings"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// MetricsPath 是 GW17 的公网拒绝判据路径：经受信代理（Ingress Controller）转入
// 一律 404，仅 Prometheus / kubelet 直连可达。空 CIDR 列表的本地拓扑不做拒绝。
const MetricsPath = "/metrics"

// NormalizeClientIP 是 GW2①② 的入口归一，必须在限流与鉴权之前执行：
//
//   - 对端 ∈ TRUSTED_PROXY_CIDRS 且入站 XFF 恰为 1 段合法 IP → 采信该 IP；
//   - 对端 ∈ 受信网段但 XFF 缺失 / 多段 / 非法 → 丢弃该头、回退 RemoteAddr 并 WARN
//     （多段 = Ingress 配置漂移信号，DP1b）；
//   - 对端 ∉ 受信网段（含空列表的本地拓扑）→ 忽略 XFF、取 RemoteAddr。
//
// 归一后**覆盖**写回 XFF 为该单 IP（不追加、不保留客户端伪造头），M1 取首段即得该值，
// 反代随后原样带给下游。X-Real-IP 一律不参与判据（伪造该头不得换桶）。
func (p *Proxy) NormalizeClientIP() gin.HandlerFunc {
	return func(c *gin.Context) {
		peer, peerOK := parsePeerAddr(c.Request.RemoteAddr)
		trusted := peerOK && p.isTrustedPeer(peer)

		if trusted && c.Request.URL.Path == MetricsPath {
			AbortWithEnvelope(c, apperr.ErrNotFound)
			return
		}

		clientIP := peer
		if trusted {
			if forwarded, ok := trustedForwardedIP(c, peer); ok {
				clientIP = forwarded
			}
		}

		if !clientIP.IsValid() {
			// 无任何可信来源：删除该头，绝不把客户端可控值透传给下游或限流桶。
			c.Request.Header.Del("X-Forwarded-For")
			c.Next()
			return
		}
		c.Request.Header.Set("X-Forwarded-For", clientIP.String())
		c.Next()
	}
}

// trustedForwardedIP 读取受信代理转入的 X-Forwarded-For：恰有一条头、一段合法 IP 时返回它；
// 缺失 / 多条头（等价多段 XFF）/ 多段 / 非法时返回 false 并 WARN，调用方丢弃该头、回退 TCP 对端。
func trustedForwardedIP(c *gin.Context, peer netip.Addr) (netip.Addr, bool) {
	if xffVals := c.Request.Header.Values("X-Forwarded-For"); len(xffVals) == 1 {
		if forwarded, ok := singleForwardedIP(xffVals[0]); ok {
			return forwarded, true
		}
	}
	logger.LFromContext(c.Request.Context()).Warn(
		"trusted proxy sent missing/multi-segment/invalid X-Forwarded-For, falling back to RemoteAddr",
		zap.String("peer", peer.String()))
	return netip.Addr{}, false
}

// isTrustedPeer 判定 TCP 直接对端是否落在受信代理网段内。
func (p *Proxy) isTrustedPeer(peer netip.Addr) bool {
	for _, prefix := range p.trustedCIDRs {
		if prefix.Contains(peer) {
			return true
		}
	}
	return false
}

// singleForwardedIP 只在 XFF 恰为一段且可解析为合法 IP 时返回归一地址。
// Unmap 把 ::ffff:1.2.3.4 归一为 1.2.3.4、WithZone("") 去掉链路本地 zone，
// 避免同一客户端的多种文本形式各占一个限流桶。
func singleForwardedIP(xff string) (netip.Addr, bool) {
	if strings.TrimSpace(xff) == "" {
		return netip.Addr{}, false
	}
	segs := strings.Split(xff, ",")
	if len(segs) != 1 {
		return netip.Addr{}, false
	}
	addr, err := netip.ParseAddr(strings.TrimSpace(segs[0]))
	if err != nil || !addr.IsValid() {
		return netip.Addr{}, false
	}
	return addr.Unmap().WithZone(""), true
}

// parsePeerAddr 从 RemoteAddr 取 TCP 对端地址：先按 host:port 拆，
// 拆不开再按裸 IP（IPv6 / unix socket 等形态）解析。
func parsePeerAddr(remoteAddr string) (netip.Addr, bool) {
	if remoteAddr == "" {
		return netip.Addr{}, false
	}
	host := remoteAddr
	if h, _, err := net.SplitHostPort(remoteAddr); err == nil {
		host = h
	}
	addr, err := netip.ParseAddr(host)
	if err != nil || !addr.IsValid() {
		return netip.Addr{}, false
	}
	return addr.Unmap().WithZone(""), true
}
