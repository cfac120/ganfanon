package model

import "github.com/cfac120/ganfanon/pkg/locale"

// 国家/区域/语言词汇的权威实现已上移 pkg/locale（跨服务单一事实源：
// ISO 3166-1 国家码全集、9 区域、ISO 639-1 项目语言子集，见
// docs/service-template.md §2）；本文件别名/转发保持本包调用方稳定，
// 各服务不应再维护私有副本（词汇漂移应编译期暴露）。

// ValidCountry 校验国家码是否为 ISO 3166-1 alpha-2 白名单成员（全量 249 个）。
// 注册（U2）与员工创建（U18）的 country 入参校验共用；前端 CL1 静态渲染同列表。
func ValidCountry(code string) bool { return locale.ValidCountry(code) }

// 语言常量（ISO 639-1，users.language，注册/员工创建表单必填）——locale 包别名。
// 本项目仅支持以下主要语言；LanguageEnglish 为销售分配语言两级匹配的回退语言（U8）。
const (
	LanguageChinese    = locale.LanguageChinese    // 汉语
	LanguageEnglish    = locale.LanguageEnglish    // 英语（U8 回退语言，国际通用）
	LanguageSpanish    = locale.LanguageSpanish    // 西班牙语
	LanguageGerman     = locale.LanguageGerman     // 德语
	LanguageRussian    = locale.LanguageRussian    // 俄语
	LanguageHindi      = locale.LanguageHindi      // 印度语
	LanguageFrench     = locale.LanguageFrench     // 法语
	LanguageIndonesian = locale.LanguageIndonesian // 印度尼西亚语
	LanguagePortuguese = locale.LanguagePortuguese // 葡萄牙语
	LanguageJapanese   = locale.LanguageJapanese   // 日语
	LanguageItalian    = locale.LanguageItalian    // 意大利语
	LanguageBengali    = locale.LanguageBengali    // 孟加拉语
	LanguageArabic     = locale.LanguageArabic     // 阿拉伯语
)

// ValidLanguage 校验语言是否在支持白名单内。
func ValidLanguage(lang string) bool { return locale.ValidLanguage(lang) }
