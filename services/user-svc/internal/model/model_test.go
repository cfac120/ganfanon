package model_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
)

// 国家/区域/语言/角色词汇的用例已随实现迁至 pkg/locale、pkg/jwtx（全量覆盖，
// 含 int8 截断防护用例）；model 侧为编译期常量别名与单行转发，不重复测试。
// 本文件仅保留 user-svc 自有词汇（质量标准/品类）的用例。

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
