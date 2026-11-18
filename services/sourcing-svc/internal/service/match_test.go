package service

import (
	"testing"

	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMatchSuppliers — S4 三判据表驱动：① 材质全量覆盖（缺一种即不匹配，不得降为单
// category 精确匹配）；③ 所涉材质行最低质量 ≥ 要求（任一不达标即整体不匹配）；
// ② active 由 store 查询过滤（本函数输入已 active）。无标签供应商不被匹配。
func TestMatchSuppliers(t *testing.T) {
	cap := func(id string, tags ...[2]any) model.SupplierCapability {
		c := model.SupplierCapability{SupplierID: id}
		for _, t := range tags {
			c.Tags = append(c.Tags, model.SupplierTag{Category: t[0].(string), QualityStandard: t[1].(int)})
		}
		return c
	}
	both := []string{model.MaterialPorcelain, model.MaterialGlass}
	porcelain := []string{model.MaterialPorcelain}

	cases := []struct {
		name       string
		categories []string
		caps       []model.SupplierCapability
		required   int
		want       []string
	}{
		{
			name: "全量覆盖且质量达标 → 匹配",
			caps: []model.SupplierCapability{
				cap("u2", [2]any{model.MaterialPorcelain, 3}, [2]any{model.MaterialGlass, 2}),
				cap("u1", [2]any{model.MaterialPorcelain, 1}, [2]any{model.MaterialGlass, 5}),
			},
			categories: both,
			required:   1,
			want:       []string{"u1", "u2"},
		},
		{
			name: "缺一种材质 → 整体不匹配（全量覆盖，非单 category 精确匹配）",
			caps: []model.SupplierCapability{
				cap("u1", [2]any{model.MaterialPorcelain, 5}),
			},
			categories: both,
			required:   1,
			want:       nil,
		},
		{
			name: "所涉材质之一质量不达标（最低 < 要求）→ 整体不匹配",
			caps: []model.SupplierCapability{
				cap("u1", [2]any{model.MaterialPorcelain, 2}, [2]any{model.MaterialGlass, 0}),
			},
			categories: both,
			required:   1,
			want:       nil,
		},
		{
			name:       "要求 NONE(0) 且供应商无认证(0) → 匹配",
			caps:       []model.SupplierCapability{cap("u1", [2]any{model.MaterialPorcelain, 0})},
			categories: porcelain,
			required:   0,
			want:       []string{"u1"},
		},
		{
			name:       "无标签供应商 → 不匹配",
			caps:       []model.SupplierCapability{{SupplierID: "u1"}},
			categories: porcelain,
			required:   0,
			want:       nil,
		},
		{
			name: "标签多于订单材质（超集）→ 匹配",
			caps: []model.SupplierCapability{
				cap("u1", [2]any{model.MaterialPorcelain, 1}, [2]any{model.MaterialGlass, 1}, [2]any{model.MaterialStoneware, 5}),
			},
			categories: both,
			required:   1,
			want:       []string{"u1"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := MatchSuppliers(tc.caps, tc.categories, tc.required)
			if tc.want == nil {
				require.Empty(t, got)
				return
			}
			assert.Equal(t, tc.want, got)
		})
	}
}
