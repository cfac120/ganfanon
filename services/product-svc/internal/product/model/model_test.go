package model

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestProductCodeWhitelists(t *testing.T) {
	for _, code := range []string{"plates", "bowls", "cups-mugs", "serving", "set"} {
		require.True(t, ValidShapeCode(code), code)
	}
	for _, code := range []string{"bone-china", "porcelain", "stoneware", "earthenware", "glass"} {
		require.True(t, ValidCategoryCode(code), code)
	}
	for _, code := range []string{"", "unknown", "PLATES"} {
		require.False(t, ValidShapeCode(code), code)
		require.False(t, ValidCategoryCode(code), code)
	}
}

func TestShapeCodesReturnsCompleteCopy(t *testing.T) {
	got := ShapeCodes()
	require.ElementsMatch(t, []string{"plates", "bowls", "cups-mugs", "serving", "set"}, got)
	got[0] = "mutated"
	require.False(t, ValidShapeCode("mutated"), "返回切片不得修改包级白名单")
}
