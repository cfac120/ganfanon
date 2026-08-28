package locale_test

import (
	"testing"

	"github.com/cfac120/ganfanon/pkg/locale"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRegionName(t *testing.T) {
	tests := []struct {
		name    string
		id      int8
		want    string
		wantErr bool
	}{
		{name: "东亚", id: 1, want: "East Asia"},
		{name: "中东欧", id: 5, want: "Central Eastern Europe"},
		{name: "大洋洲", id: 9, want: "Oceania"},
		{name: "非法 0", id: 0, wantErr: true},
		{name: "非法 10", id: 10, wantErr: true},
		{name: "负数", id: -1, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := locale.RegionName(tt.id)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestValidRegionID(t *testing.T) {
	assert.True(t, locale.ValidRegionID(1))
	assert.True(t, locale.ValidRegionID(9))
	assert.False(t, locale.ValidRegionID(0))
	assert.False(t, locale.ValidRegionID(10))
}

// TestValidRegionIDInt_NoTruncationBypass 锁住 int8 截断绕过防线：
// 任何 ≡1..9 (mod 256) 的 int 值（264、520、-248）必须先按 int 值域拦截，
// 不得经 int8() 截断后误命中合法区域。
func TestValidRegionIDInt_NoTruncationBypass(t *testing.T) {
	for _, id := range []int{1, 5, 9} {
		assert.True(t, locale.ValidRegionIDInt(id), "id=%d", id)
	}
	for _, id := range []int{0, 10, 264, 520, -248, 1 << 20} {
		assert.False(t, locale.ValidRegionIDInt(id), "id=%d 截断后可能命中合法区域，必须拦截", id)
	}
}

func TestValidCountry(t *testing.T) {
	for _, code := range []string{"CN", "US", "DE", "AX", "SS", "BQ"} {
		assert.True(t, locale.ValidCountry(code), "code=%s", code)
	}
	for _, code := range []string{"XX", "cn", ""} {
		assert.False(t, locale.ValidCountry(code), "code=%s", code)
	}
}

func TestValidLanguage(t *testing.T) {
	for _, lang := range []string{
		locale.LanguageChinese, locale.LanguageEnglish, locale.LanguageSpanish,
		locale.LanguageGerman, locale.LanguageRussian, locale.LanguageHindi,
		locale.LanguageFrench, locale.LanguageIndonesian, locale.LanguagePortuguese,
		locale.LanguageJapanese, locale.LanguageItalian, locale.LanguageBengali,
		locale.LanguageArabic,
	} {
		assert.True(t, locale.ValidLanguage(lang), "lang=%s", lang)
	}
	for _, lang := range []string{"ko", "EN", ""} {
		assert.False(t, locale.ValidLanguage(lang), "lang=%s", lang)
	}
}
