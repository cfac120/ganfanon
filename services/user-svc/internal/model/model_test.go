package model_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
)

// 国家/区域/语言/角色词汇由调用方直接引用 pkg/locale、pkg/jwtx（全量覆盖，
// 含 int8 截断防护用例）；本文件仅保留 user-svc 自有词汇（质量标准/品类）的用例。

func TestValidQualityStandard(t *testing.T) {
	for v := model.QualityStandardNone; v <= model.QualityStandardLFGB; v++ {
		assert.True(t, model.ValidQualityStandard(v), "v=%d", v)
	}
	assert.False(t, model.ValidQualityStandard(-1))
	assert.False(t, model.ValidQualityStandard(model.QualityStandardLFGB+1))
}

func TestQualityStandardName(t *testing.T) {
	tests := []struct {
		v    int
		want string
	}{
		{model.QualityStandardNone, "NONE"},
		{model.QualityStandardSGS, "SGS"},
		{model.QualityStandardISO9001, "ISO9001"},
		{model.QualityStandardCE, "CE"},
		{model.QualityStandardFDA, "FDA"},
		{model.QualityStandardLFGB, "LFGB"},
		{99, "UNKNOWN"},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, model.QualityStandardName(tt.v), "v=%d", tt.v)
	}
}

func TestValidCategory(t *testing.T) {
	for _, category := range []string{
		model.CategoryBoneChina, model.CategoryPorcelain, model.CategoryStoneware,
		model.CategoryEarthenware, model.CategoryGlass,
	} {
		assert.True(t, model.ValidCategory(category), "category=%s", category)
	}
	for _, category := range []string{"", "bowls", "porcelain.plates", "Porcelain", "骨瓷"} {
		assert.False(t, model.ValidCategory(category), "category=%s", category)
	}
}

// TestValidPassword U25 强度口径：长度 10–128（rune）且含字母+数字（五处共用单一事实源）。
func TestValidPassword(t *testing.T) {
	assert.True(t, model.ValidPassword("abcde12345"))
	assert.True(t, model.ValidPassword("A1b2c3d4e9"))
	// 长度不足 10（旧口径 min 8 已上调）
	assert.False(t, model.ValidPassword("abc12345"))
	assert.False(t, model.ValidPassword("ab1"))
	// 只字母 / 只数字
	assert.False(t, model.ValidPassword("abcdefghij"))
	assert.False(t, model.ValidPassword("1234567890"))
	// 上界（U25 补充口径 2026-11-03）：128 字符合法、129 字符拒绝
	assert.True(t, model.ValidPassword(strings.Repeat("a", model.MaxPasswordLen-1)+"1"))
	assert.False(t, model.ValidPassword(strings.Repeat("a", model.MaxPasswordLen)+"1"))
	// 计量单位为 rune 而非字节：127 个中文字符（381 字节）+ 数字仍在限内
	assert.True(t, model.ValidPassword(strings.Repeat("密", model.MaxPasswordLen-1)+"1"))
	assert.False(t, model.ValidPassword(strings.Repeat("密", model.MaxPasswordLen)+"1"))
}

// TestHashAndVerifyPassword argon2id PHC 串往返 + 参数口径（U25：
// memory 64MB / iterations 3 / parallelism 2 / salt 16B / hash 32B → PHC 串 ≤97 字符）。
func TestHashAndVerifyPassword(t *testing.T) {
	hash, err := model.HashPassword("S3curePass99")
	assert.NoError(t, err)
	assert.Len(t, hash, 97)
	assert.Contains(t, hash, "$argon2id$v=19$m=65536,t=3,p=2$")
	assert.True(t, model.VerifyPassword(hash, "S3curePass99"))
	assert.False(t, model.VerifyPassword(hash, "S3curePass98"))
	// 非法 / 旧 bcrypt 残留格式一律拒绝
	assert.False(t, model.VerifyPassword("$2a$10$invalidbcrypt", "S3curePass99"))
	assert.False(t, model.VerifyPassword("not-a-hash", "S3curePass99"))
}

// TestVerifyPassword_RejectsUnsafePHC 畸形或高成本 PHC 参数必须快速 false，不得 panic/OOM。
func TestVerifyPassword_RejectsUnsafePHC(t *testing.T) {
	valid, err := model.HashPassword("S3curePass99")
	require.NoError(t, err)
	parts := strings.Split(valid, "$")
	for name, params := range map[string]string{
		"t=0":   "m=65536,t=0,p=2",
		"p=0":   "m=65536,t=3,p=0",
		"p=256": "m=65536,t=3,p=256",
		"p=257": "m=65536,t=3,p=257",
		"超大内存":  "m=4294967295,t=3,p=2",
		"超大迭代":  "m=65536,t=4294967295,p=2",
		"尾随垃圾":  "m=65536,t=3,p=2x",
	} {
		t.Run(name, func(t *testing.T) {
			mutated := []string{parts[0], parts[1], parts[2], params, parts[4], parts[5]}
			assert.NotPanics(t, func() {
				assert.False(t, model.VerifyPassword(strings.Join(mutated, "$"), "S3curePass99"))
			})
		})
	}
}
