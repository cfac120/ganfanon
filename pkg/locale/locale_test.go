package locale_test

import (
	"fmt"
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
		// 全 9 区域逐条锁 ID↔名称；与本包 regionNames 同源（区域词汇唯一权威源，
		// DB 不存区域表），名称漂移须在此失败。
		{name: "东亚", id: 1, want: "East Asia"},
		{name: "东南亚", id: 2, want: "Southeast Asia"},
		{name: "中东", id: 3, want: "Middle East"},
		{name: "西欧", id: 4, want: "Western Europe"},
		{name: "中东欧", id: 5, want: "Central Eastern Europe"},
		{name: "北美", id: 6, want: "North America"},
		{name: "南美", id: 7, want: "South America"},
		{name: "非洲", id: 8, want: "Africa"},
		{name: "大洋洲", id: 9, want: "Oceania"},
		{name: "非法 0", id: 0, wantErr: true},
		{name: "非法 10", id: 10, wantErr: true},
		{name: "负数", id: -1, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := locale.RegionName(tt.id)
			if tt.wantErr {
				require.ErrorIs(t, err, locale.ErrInvalidRegionID)
				// 错误路径必须同时锁两件事，缺一即回归：
				// ① 返回零值名称（否则 RegionName 可能改成「带名+带错」而全绿）；
				// ② 消息带原始 id（%d 被误删时 errors.Is 仍成立，该信息就无人把关）。
				assert.Empty(t, got, "错误路径必须返回零值名称")
				assert.EqualError(t, err, fmt.Sprintf("locale: invalid region id: %d", tt.id))
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

// TestRegionNameInt 锁 int 取值入口：int 来源的 region_id 走 RegionNameInt，
// 天然拦住 int8 位截断绕过——任何 ≡1..9 (mod 256) 的值都判非法，而不是被截断成某区域名。
// RegionName(int8) 已收窄，无法自证这一点，故必须由本用例守住取值侧的防线。
func TestRegionNameInt(t *testing.T) {
	got, err := locale.RegionNameInt(5)
	require.NoError(t, err)
	assert.Equal(t, "Central Eastern Europe", got)

	for _, id := range []int{0, 10, -1, 264, 520, -248, 1 << 20} {
		got, err := locale.RegionNameInt(id)
		require.Errorf(t, err, "id=%d 必须被拒绝", id)
		assert.ErrorIs(t, err, locale.ErrInvalidRegionID, "id=%d", id)
		assert.Empty(t, got, "id=%d 错误路径必须返回零值名称", id)
		assert.EqualError(t, err, fmt.Sprintf("locale: invalid region id: %d", id))
	}
}

// TestRegionNameIntRejectsTruncationBypass 锁住截断绕过值：
// （264 → int8 8、520 → int8 8、-248 → int8 8、265 → int8 9）若被RegionNameInt
// 放行，会静默把非法输入映射成合法区域名——这里显式锁住「必须报错」而非返回区域名。
func TestRegionNameIntRejectsTruncationBypass(t *testing.T) {
	// 前置：这些值经 int8 收窄后确实会命中合法区域（绕过真实存在）
	require.Equal(t, "Africa", regionNameOfTruncated(264), "264 截断后为 8 号区域，前提成立")
	require.Equal(t, "Africa", regionNameOfTruncated(520), "520 截断后为 8 号区域，前提成立")
	require.Equal(t, "Africa", regionNameOfTruncated(-248), "-248 截断后为 8 号区域，前提成立")
	require.Equal(t, "Oceania", regionNameOfTruncated(265), "265 截断后为 9 号区域，前提成立")

	// 但 int 入口必须拒绝它们
	for _, id := range []int{264, 520, -248, 265} {
		got, err := locale.RegionNameInt(id)
		require.Errorf(t, err, "id=%d 截断绕过必须被拒绝", id)
		assert.Empty(t, got, "id=%d 不得返回截断后的区域名", id)
	}
}

// regionNameOfTruncated 复现「若不做值域校验、直接 int8 收窄」的错误结果，
// 用于证明 TestRegionNameIntRejectsTruncationBypass 的绕过前提真实存在。
func regionNameOfTruncated(id int) string {
	name, err := locale.RegionName(int8(id))
	if err != nil {
		return ""
	}
	return name
}

func TestValidRegionID(t *testing.T) {
	assert.True(t, locale.ValidRegionID(1))
	assert.True(t, locale.ValidRegionID(9))
	assert.False(t, locale.ValidRegionID(0))
	assert.False(t, locale.ValidRegionID(10))
	assert.False(t, locale.ValidRegionID(-1)) // id >= 1 是防负下标 panic 的唯一防线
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

// TestValidLanguage 是「语言常量 ↔ allLanguages 白名单」的唯一同步点（Go 无法
// 枚举常量）：新增语言常量必须在此登记，漏登记会在本测试失败——静默拒绝该语言。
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
