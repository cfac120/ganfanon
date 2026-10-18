package model

import "github.com/cfac120/ganfanon/pkg/locale"

// 国家/区域/语言词汇的权威实现已上移 pkg/locale（跨服务单一事实源：
// ISO 3166-1 国家码全集、9 区域、ISO 639-1 项目语言子集，见
// 需求文档 §3.13 LO2 / LO4）；本文件别名/转发保持本包调用方稳定，
// 各服务不应再维护私有副本（词汇漂移应编译期暴露）。

// ValidCountry 校验国家码是否为 ISO 3166-1 alpha-2 白名单成员（全量 249 个）。
// 注册（U2）与员工创建（U18）的 country 入参校验共用；前端 CL1 静态渲染同列表。
func ValidCountry(code string) bool { return locale.ValidCountry(code) }

// ValidLanguage 校验语言是否在支持白名单内。
//
// 语言**常量**不再在本包转别名：词汇表的唯一列表在 pkg/locale（常量与白名单同源，
// 见 pkg/locale/language.go），需要具体语言值的调用方直接引用 `locale.Language*`——
// 多一层别名就等于多一处手工同步点（新增语言时本包不会报错，服务侧静默停在旧词汇）。
func ValidLanguage(lang string) bool { return locale.ValidLanguage(lang) }
