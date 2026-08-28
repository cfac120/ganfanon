// Package model 定义 user-svc 纯领域模型：表结构体、固定常量与校验白名单。
// 不依赖本项目 service/store/handler 等上层包；角色/地域词汇别名自
// pkg/jwtx、pkg/locale（跨服务共享词汇的单一事实源）。
package model

import (
	"strings"
	"time"
	"unicode"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/locale"
)

// 用户状态枚举（users.status）。
const (
	UserStatusPendingReview = "pending_review" // 供应商待审核（U20）
	UserStatusActive        = "active"
	UserStatusDisabled      = "disabled"
)

// 7 角色常量——pkg/jwtx/roles.go 是跨服务共享词汇的单一事实源（users.role 列、
// JWT claims、gateway X-User-Role header 同值；单角色模型，多角色 MVP 不支持），
// 此处别名转发保持本包调用方稳定，各服务不应再散落硬编码角色字符串。
const (
	RoleCustomer     = jwtx.RoleCustomer
	RoleSales        = jwtx.RoleSales
	RoleOrderTracker = jwtx.RoleOrderTracker
	RoleInspector    = jwtx.RoleInspector
	RoleAdmin        = jwtx.RoleAdmin
	RoleSeniorAdmin  = jwtx.RoleSeniorAdmin
	RoleSupplier     = jwtx.RoleSupplier
)

// ValidRole 校验角色名是否在固定 7 角色白名单内（转发 pkg/jwtx 单一事实源，
// 与语言/国家白名单同口径）。
func ValidRole(role string) bool { return jwtx.ValidRole(role) }

// MaxNameLen users.name 列宽上限（VARCHAR(128)），注册/本人改名/员工创建共用（GC6）。
const MaxNameLen = 128

// NormalizeEmail 邮箱归一化：trim 空白 + 全小写（RFC 5321 域名大小写不敏感，
// 本地部分按站点惯例视为不敏感——与注册/登录/OTP/员工创建/唯一键查找同一口径）。
// 不归一化时 "Foo@X.com" 与 "foo@x.com" 会绕过 uk_email 形成双账号，
// 且登录/限频键与存储行不匹配。所有邮箱入口必须先经本函数。
func NormalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

// ValidPassword 密码强度校验（注册/员工创建/前端 CL1 同款）：min 8 位且含字母+数字。
// service 层与 handler binding 层共用此单一事实源，禁止各层另写同规则副本。
func ValidPassword(pw string) bool {
	if len(pw) < 8 {
		return false
	}
	hasLetter, hasDigit := false, false
	for _, r := range pw {
		switch {
		case unicode.IsLetter(r):
			hasLetter = true
		case unicode.IsDigit(r):
			hasDigit = true
		}
	}
	return hasLetter && hasDigit
}

// OTP 与发送限频常量的唯一事实源在 service/otp.go 私有常量（sendGateTTL/
// sendDailyMax/otpTTL/otpMaxTries）；model 层不再重复定义，避免双事实源漂移。

// User 对应 users 表（18 列）。可空列用指针承载 NULL 语义
// （pkg/db.ScanRows 原生支持指针扫描，ca-svc 先例）。
type User struct {
	ID                 string     `db:"id"`
	Email              string     `db:"email"`
	Name               string     `db:"name"`
	PasswordHash       string     `db:"password_hash"`
	RegionID           int8       `db:"region_id"`
	Country            string     `db:"country"`
	Language           string     `db:"language"`
	Role               string     `db:"role"`
	Status             string     `db:"status"`
	SalesID            *string    `db:"sales_id"`
	EmployeeNo         *string    `db:"employee_no"`
	CertID             *string    `db:"cert_id"`
	CertStatus         *string    `db:"cert_status"`
	CertIssuedAt       *time.Time `db:"cert_issued_at"`
	MustChangePassword bool       `db:"must_change_password"`
	DisabledAt         *time.Time `db:"disabled_at"`
	CreatedAt          time.Time  `db:"created_at"`
	UpdatedAt          time.Time  `db:"updated_at"`
}

// ValidRegionID 校验 region_id 是否在固定 9 区域范围内（转发 pkg/locale）。
func ValidRegionID(id int8) bool { return locale.ValidRegionID(id) }

// ValidRegionIDInt 校验 int 入参形式的 region_id（JSON/env 来源值域不受控）。
// 必须先按 int 值域校验再收窄为 int8 落库——直接 int8() 位截断存在绕过：
// 任何 ≡1..9 (mod 256) 的值（如 264、-248）截断后都会命中某合法区域。
func ValidRegionIDInt(id int) bool { return locale.ValidRegionIDInt(id) }

// RegionName 返回 region_id 对应的区域名称，非法 id 返回错误（转发 pkg/locale）。
func RegionName(id int8) (string, error) { return locale.RegionName(id) }
