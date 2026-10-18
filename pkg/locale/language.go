package locale

// 语言常量（ISO 639-1，对应 users.language，注册/员工创建表单必填）。
// 本项目仅支持以下主要语言；LanguageEnglish 为销售分配语言两级匹配的回退语言，
// 也是通知模板缺本地化版本时的回退语言。
const (
	LanguageChinese    = "zh" // 汉语
	LanguageEnglish    = "en" // 英语（回退语言，国际通用）
	LanguageSpanish    = "es" // 西班牙语
	LanguageGerman     = "de" // 德语
	LanguageRussian    = "ru" // 俄语
	LanguageHindi      = "hi" // 印地语
	LanguageFrench     = "fr" // 法语
	LanguageIndonesian = "id" // 印度尼西亚语
	LanguagePortuguese = "pt" // 葡萄牙语
	LanguageJapanese   = "ja" // 日语
	LanguageItalian    = "it" // 意大利语
	LanguageBengali    = "bn" // 孟加拉语
	LanguageArabic     = "ar" // 阿拉伯语
)

// allLanguages 语言全集（唯一列表），validLanguages 由本切片构造。
// 注意：Go 无法枚举常量，新增语言常量后必须同步加入本列表，否则该语言会被静默拒绝。
var allLanguages = []string{
	LanguageChinese,
	LanguageEnglish,
	LanguageSpanish,
	LanguageGerman,
	LanguageRussian,
	LanguageHindi,
	LanguageFrench,
	LanguageIndonesian,
	LanguagePortuguese,
	LanguageJapanese,
	LanguageItalian,
	LanguageBengali,
	LanguageArabic,
}

// validLanguages 语言白名单（由 allLanguages 构造），供 ValidLanguage O(1) 查表。
var validLanguages = func() map[string]struct{} {
	m := make(map[string]struct{}, len(allLanguages))
	for _, lang := range allLanguages {
		m[lang] = struct{}{}
	}
	return m
}()

// ValidLanguage 校验语言是否在支持白名单内。
func ValidLanguage(lang string) bool {
	_, ok := validLanguages[lang]
	return ok
}
