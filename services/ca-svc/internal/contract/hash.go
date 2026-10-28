package contract

import (
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/netip"
)

// sha256Hex 计算 SHA-256 并返回 64 位小写 hex（CT2 / CT3 的 document_hash 口径）。
func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// ipDigestInfo 是 CT4 审计附加字段 ip_digest 的 HKDF info 定值
// （需求文档 CT4 已登记取值 2026-10-19 回写；代码注释同登记，不得改写）。
const ipDigestInfo = "ceramic-trade:ca-svc:signature-ip-hmac:v1"

// ipDigestHMAC 计算签名 IP 的带密钥摘要（CT4）：审计日志附加字段 ip_digest 的取值，
// signatures.signed_ip 列仍存明文真实 IP。
//
// HKDF-SHA256（info = ipDigestInfo）由 masterKey 派生 32B 子密钥 →
// HMAC-SHA256 覆盖 IP 的规范化字节（先 Unmap 再判 Is4：v4-mapped 与纯 v4 同地址必须同摘要；
// Is4 取 As4() 四字节、否则 As16() 十六字节；禁文本形式与截断——IPv6 压缩 / 展开同摘要由规范化保证）→ hex。
//
// 解析失败为防御分支（protovalidate ip:true 后不可达）。
func ipDigestHMAC(masterKey []byte, ip string) (string, error) {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return "", fmt.Errorf("contract: parse ip %q: %w", ip, err)
	}
	// Unmap 必须先于 Is4 判定：netip 对 "::ffff:192.0.2.1" 报 Is4()=false / Is4In6()=true，
	// 不走本步则同一 IPv4 地址会因书写形态取 4 或 16 字节、得两个摘要，
	// CT4 的「现算等值比对」永不命中。
	addr = addr.Unmap()

	var raw []byte
	if addr.Is4() {
		a4 := addr.As4()
		raw = a4[:]
	} else {
		a16 := addr.As16()
		raw = a16[:]
	}

	key, err := hkdf.Key(sha256.New, masterKey, nil, ipDigestInfo, 32)
	if err != nil {
		return "", fmt.Errorf("contract: hkdf derive ip digest key: %w", err)
	}

	mac := hmac.New(sha256.New, key)
	mac.Write(raw)
	return hex.EncodeToString(mac.Sum(nil)), nil
}
