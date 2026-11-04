package model

import (
	"github.com/cfac120/ganfanon/pkg/locale"
)

// 本文件是 user-svc 的共享词汇转发层（LO4 / U7 / GC25）：对 pkg/locale（区域 /
// 国家 / 语言）只做一行转发，服务内不得复制词汇表（词表变更以 pkg/locale 为唯一源）。
// GC25 允许 model 层依赖零依赖纯数据词汇包。
// 注：六角色常量与白名单校验不在此转发——service / handler 一律直引 pkg/jwtx
// （Role* / ValidRole），避免同一入口存在两份命名（2026-11-03 收敛零引用转发项）。

// LanguageEnglish 转发语言常量（LO3：Language* 常量集的唯一源在 pkg/locale；
// 现有消费点仅此一个，其余按需同款一行转发，不复制取值）。
const LanguageEnglish = locale.LanguageEnglish

// 区域校验与映射（LO1：9 区域唯一权威源；合法集与名称表同源）。
// ValidRegionIDInt 转发 int 版校验（防截断绕过：int8() 位截断不经过本入口）。
func ValidRegionIDInt(id int) bool { return locale.ValidRegionIDInt(id) }

// RegionName 转发区域名映射（U1 / U14 的 region_name 取数源）。
func RegionName(id int8) (string, error) { return locale.RegionName(id) }

// ValidCountry 转发 ISO 3166-1 alpha-2 全量 249 国家码白名单（LO2；仅接受大写两字母）。
func ValidCountry(code string) bool { return locale.ValidCountry(code) }

// ValidLanguage 转发 13 语言白名单（LO3）。
func ValidLanguage(lang string) bool { return locale.ValidLanguage(lang) }
