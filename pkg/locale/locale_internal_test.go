package locale

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestVocabularySizes 锁三张词汇表的规模（9 区域 / 全量 249 国家码 / 13 语言）：
// 抽样用例发现不了「删掉一个码」或「漏加一种语言」这类静默
// 收缩，规模只能由机械断言兜住。
func TestVocabularySizes(t *testing.T) {
	assert.Len(t, countryCodes, 249, "国家码必须为 ISO 3166-1 alpha-2 全量 249 个")
	assert.Len(t, validLanguages, 13, "语言必须为 LO3 登记的 13 种")

	// 区域：索引 0 为空占位，1-9 必须有名称（RegionName 依赖本表）。
	assert.Empty(t, regionNames[0])
	for id := 1; id <= 9; id++ {
		assert.NotEmpty(t, regionNames[id], "region id=%d 缺名称", id)
	}
	assert.Len(t, regionNames, 10, "区域表为 [10]string，索引 0 占位 + 1-9 九个区域")
}

// TestCountryCodesFormat 锁国家码形态：两字母大写（ValidCountry 按原样查表、不做
// 归一化，混入小写或长度异常的成员永远不会命中，等同于白名单静默缺项）。
func TestCountryCodesFormat(t *testing.T) {
	for code := range countryCodes {
		assert.Len(t, code, 2, "国家码应为两个字符：%q", code)
		for _, r := range code {
			assert.GreaterOrEqual(t, r, 'A', "国家码应为大写：%q", code)
			assert.LessOrEqual(t, r, 'Z', "国家码应为大写：%q", code)
		}
	}
}

// TestValidLanguagesMatchesConstants 锁「allLanguages → validLanguages」构造一致性：
// 唯一能失败的情形是 allLanguages 含重复项（map 尺寸小于切片）。本测试覆盖不了
// 「新增常量未进 allLanguages」——那类漂移由外部测试 TestValidLanguage 的常量枚举兜底。
func TestValidLanguagesMatchesConstants(t *testing.T) {
	assert.Len(t, validLanguages, len(allLanguages))
	for _, lang := range allLanguages {
		assert.Contains(t, validLanguages, lang, "常量 %q 未进白名单", lang)
	}
}

// TestValidRegionIDRejectsEmptyName 直接锁「合法集与名称表同源」语义：
// 槽位留空（区域被移出名称表）时 ValidRegionID / ValidRegionIDInt / RegionName*
// 必须同步拒绝，而不是只靠 TestVocabularySizes 的 NotEmpty 间接兜底。
//
// 用局部表副本构造「槽位留空」，不改写包级 regionNames（改写全局会引入 data race）；
// 全局保持只读，无需 t.Cleanup 恢复。
func TestValidRegionIDRejectsEmptyName(t *testing.T) {
	hollow := regionNames // 数组值语义拷贝，改副本不影响包级全局
	hollow[5] = ""

	assert.False(t, validRegionIndex(hollow[:], 5), "名称表留空的槽位必须判为非法")
	assert.True(t, validRegionIndex(hollow[:], 4), "未留空的槽位仍合法")
	assert.True(t, validRegionIndex(hollow[:], 9), "未留空的槽位仍合法")
	assert.False(t, validRegionIndex(hollow[:], 0), "索引 0 为占位，必须非法")
	assert.False(t, validRegionIndex(hollow[:], 10), "超出表长，必须非法")

	// wiring 断言：导出函数确实以 regionNames 为唯一判据（判据抽成纯函数后，
	// 仍须证明三个导出入口都走它，否则局部表断言与生产行为可能脱钩）。
	for id := -2; id <= 11; id++ {
		want := validRegionIndex(regionNames[:], id)
		assert.Equalf(t, want, ValidRegionID(int8(id)), "ValidRegionID(%d) 与判据不一致", id)
		assert.Equalf(t, want, ValidRegionIDInt(id), "ValidRegionIDInt(%d) 与判据不一致", id)

		_, err := RegionName(int8(id))
		assert.Equalf(t, want, err == nil, "RegionName(%d) 与判据不一致", id)
		_, err = RegionNameInt(id)
		assert.Equalf(t, want, err == nil, "RegionNameInt(%d) 与判据不一致", id)
	}
}

// TestValidRegionIDIntMatchesInt8Singly 锁「int8 版即 int 版的特例」这条委托关系：
// 两个导出校验函数在 int8 全域上返回值必须逐值相同，否则两条链路——JWT 签发/校验
// 与 注册/员工创建——的口径会分裂。
func TestValidRegionIDIntMatchesInt8Singly(t *testing.T) {
	for i := -128; i <= 127; i++ {
		v := int8(i)
		assert.Equalf(t, ValidRegionIDInt(int(v)), ValidRegionID(v), "int8(%d) 两校验函数结果不一致", i)
	}
}
