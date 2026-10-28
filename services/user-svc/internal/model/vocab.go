package model

import (
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/locale"
)

// 本文件是 user-svc 的共享词汇转发层（LO4 / U7 / GC25）：对 pkg/locale（区域 /
// 国家 / 语言）与 pkg/jwtx（六角色）只做一行转发，服务内不得复制词汇表。
// GC25 允许 model 层依赖零依赖纯数据词汇包；校验入口一律经本文件取用，
// 禁止 service / handler 各自直连 pkg 包另起第二入口。

// 角色常量与校验（U7 六角色；转发 pkg/jwtx 唯一事实源）。
const (
	RoleCustomer    = jwtx.RoleCustomer
	RoleSales       = jwtx.RoleSales
	RoleInspector   = jwtx.RoleInspector
	RoleAdmin       = jwtx.RoleAdmin
	RoleSeniorAdmin = jwtx.RoleSeniorAdmin
	RoleSupplier    = jwtx.RoleSupplier
)

// ValidRole 转发 pkg/jwtx 的六角色白名单校验（注册 / 员工创建 / 门禁入参共用）。
func ValidRole(role string) bool { return jwtx.ValidRole(role) }

// LanguageEnglish 转发语言常量（LO3：Language* 常量集的唯一源在 pkg/locale；
// 现有消费点仅此一个，其余按需同款一行转发，不复制取值）。
const LanguageEnglish = locale.LanguageEnglish

// 区域校验与映射（LO1：9 区域唯一权威源；合法集与名称表同源）。
func ValidRegionID(id int8) bool { return locale.ValidRegionID(id) }

// ValidRegionIDInt 转发 int 版校验（防截断绕过：int8() 位截断不经过本入口）。
func ValidRegionIDInt(id int) bool { return locale.ValidRegionIDInt(id) }

// RegionName / RegionNameInt 转发区域名映射（U1 / U14 的 region_name 取数源）。
func RegionName(id int8) (string, error) { return locale.RegionName(id) }

// RegionNameInt 转发 int 版区域名映射。
func RegionNameInt(id int) (string, error) { return locale.RegionNameInt(id) }

// ValidCountry 转发 ISO 3166-1 alpha-2 全量 249 国家码白名单（LO2；仅接受大写两字母）。
func ValidCountry(code string) bool { return locale.ValidCountry(code) }

// ValidLanguage 转发 13 语言白名单（LO3）。
func ValidLanguage(lang string) bool { return locale.ValidLanguage(lang) }
