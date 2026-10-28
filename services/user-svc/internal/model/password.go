// password.go — U25 口令策略的服务内唯一实现：argon2id 参数与 PHC 串编解码。
// 五处共用（注册 / 改密 / 自助重置 / 员工创建 / 重置口令），禁止散落第二份。
package model

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/crypto/argon2"
)

// U25 权威参数：memory 64MB / iterations 3 / parallelism 2 / salt 16B / hash 32B。
const (
	argon2MemoryKib   = 64 * 1024
	argon2Iterations  = 3
	argon2Parallelism = 2
	argon2SaltLen     = 16
	argon2HashLen     = 32
)

// ErrInvalidPasswordHash 哈希串格式不符（非 argon2id PHC）——调用方按服务端数据损坏处理。
var ErrInvalidPasswordHash = errors.New("model: invalid password hash format")

// HashPassword 生成 argon2id PHC 串（$argon2id$v=19$m=65536,t=3,p=2$<salt>$<hash>）。
func HashPassword(password string) (string, error) {
	salt := make([]byte, argon2SaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("model: generate salt: %w", err)
	}
	hash := argon2.IDKey([]byte(password), salt, argon2Iterations, argon2MemoryKib, uint8(argon2Parallelism), argon2HashLen)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, argon2MemoryKib, argon2Iterations, argon2Parallelism,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(hash),
	), nil
}

// VerifyPassword 校验 argon2id PHC 串与明文口令（恒定时间比较）。
// 格式不符（历史 bcrypt 残留 / 脏数据）一律 false，由调用方决定是否强制重新登录。
func VerifyPassword(passwordHash, password string) bool {
	parts := strings.Split(passwordHash, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false
	}
	version, ok := parseUintParam(parts[2], "v=")
	if !ok || version != uint64(argon2.Version) {
		return false
	}
	params := strings.Split(parts[3], ",")
	if len(params) != 3 {
		return false
	}
	memoryKib, okM := parseUintParam(params[0], "m=")
	iterations, okT := parseUintParam(params[1], "t=")
	parallelism, okP := parseUintParam(params[2], "p=")
	// U25 固定成本参数：不得从库中任意 PHC 参数驱动分配/计算（防 OOM 与 panic）。
	if !okM || !okT || !okP ||
		memoryKib != argon2MemoryKib || iterations != argon2Iterations || parallelism != argon2Parallelism {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil || len(salt) != argon2SaltLen {
		return false
	}
	want, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil || len(want) != argon2HashLen {
		return false
	}
	got := argon2.IDKey([]byte(password), salt, uint32(iterations), uint32(memoryKib), uint8(parallelism), uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1
}

// parseUintParam 解析带固定前缀的十进制无符号参数，拒绝空值、正负号、尾随垃圾与溢出。
func parseUintParam(raw, prefix string) (uint64, bool) {
	if !strings.HasPrefix(raw, prefix) {
		return 0, false
	}
	v, err := strconv.ParseUint(strings.TrimPrefix(raw, prefix), 10, 32)
	if err != nil {
		return 0, false
	}
	return v, true
}
