// Package model 定义 user-svc 纯领域模型：表结构体、固定常量与校验白名单。
// 依赖标准库与零依赖纯数据词汇包（GC25 允许面）：地域 / 国家 / 语言共享词汇
// 经 vocab.go 一行转发 pkg/locale（LO4 / U7），服务内不复制词汇表；六角色词汇直引
// pkg/jwtx（唯一源），不在 model 层另起第二入口。
package model

import (
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// 用户状态枚举（users.status）。
const (
	UserStatusPendingReview = "pending_review" // 供应商待审核（U20）
	UserStatusActive        = "active"
	UserStatusDisabled      = "disabled"
)

// MaxNameLen users.name 列宽上限（VARCHAR(128)），注册/本人改名/员工创建共用（GC6）。
const MaxNameLen = 128

// MaxPasswordLen 口令长度上限（按 rune 计，U25 补充口径 2026-11-03）。
// 需求原仅规定下界（≥10 且含字母+数字），未设上界；不设上界时请求体上限
// （1MB，GC53）以内的任意长串都会被送入 argon2id 哈希路径，无收益且放大
// 单次请求的 CPU/内存开销。取 128 与 MaxNameLen 同值，远高于 NIST SP 800-63B
// 的「至少允许 64 字符」要求；argon2id 无 bcrypt 的 72 字节截断问题，
// 故此处只作策略上界，不参与任何截断。
const MaxPasswordLen = 128

// NormalizeEmail 邮箱归一化：trim 空白 + 全小写（RFC 5321 域名大小写不敏感，
// 本地部分按站点惯例视为不敏感——与注册/登录/OTP/员工创建/唯一键查找同一口径）。
// 不归一化时 "Foo@X.com" 与 "foo@x.com" 会绕过 uk_email 形成双账号，
// 且登录/限频键与存储行不匹配。所有邮箱入口必须先经本函数。
func NormalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

// ValidPassword 密码强度校验（U25：五处共用单一事实源）：长度 10–128（rune）且含字母+数字。
// service 层与 handler binding 层共用，禁止各层另写同规则副本。
// 上界只作策略约束（见 MaxPasswordLen），对存量账号不影响登录——登录走
// VerifyPassword，不经本函数。
func ValidPassword(pw string) bool {
	if len(pw) < 10 || utf8.RuneCountInString(pw) > MaxPasswordLen {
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

// User 对应 users 表（19 列，U1 权威清单）。可空列用指针承载 NULL 语义
// （pkg/db.ScanRows 原生支持指针扫描，ca-svc 先例）。
type User struct {
	ID                 string     `db:"id"`
	Email              string     `db:"email"`
	Name               string     `db:"name"`
	PasswordHash       string     `db:"password_hash"`
	RegionID           int16      `db:"region_id"` // 宽于 TINYINT UNSIGNED，脏值可扫描后降级
	Country            string     `db:"country"`
	Language           string     `db:"language"`
	Role               string     `db:"role"`
	Status             string     `db:"status"`
	SalesID            *string    `db:"sales_id"`
	SalesBoundAt       *time.Time `db:"sales_bound_at"`
	EmployeeNo         *string    `db:"employee_no"`
	CertID             *string    `db:"cert_id"`
	CertStatus         *string    `db:"cert_status"`
	CertIssuedAt       *time.Time `db:"cert_issued_at"`
	MustChangePassword bool       `db:"must_change_password"`
	DisabledAt         *time.Time `db:"disabled_at"`
	CreatedAt          time.Time  `db:"created_at"`
	UpdatedAt          time.Time  `db:"updated_at"`
}
