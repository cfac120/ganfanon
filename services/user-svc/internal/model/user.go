// Package model 定义 user-svc 纯领域模型：表结构体、固定常量与校验白名单。
// 零依赖（不 import 项目内部包），可被服务内各层安全引用。
package model

import (
	"fmt"
	"time"
)

// 用户状态枚举（users.status）。
const (
	UserStatusPendingReview = "pending_review" // 供应商待审核（U20）
	UserStatusActive        = "active"
	UserStatusDisabled      = "disabled"
)

// 7 角色常量（与 ganfanon.md GW3b 限流角色名、AD2 权限矩阵一致）。
const (
	RoleCustomer     = "customer"
	RoleSales        = "sales"
	RoleOrderTracker = "order_tracker"
	RoleInspector    = "inspector"
	RoleAdmin        = "admin"
	RoleSeniorAdmin  = "senior_admin"
	RoleSupplier     = "supplier"
)

// LanguageEnglish 英语——销售分配语言两级匹配的回退语言（U8，国际通用语言）。
const LanguageEnglish = "en"

// OTP 与发送限频常量（U2）。
const (
	OTPTTL            = 5 * time.Minute  // OTP 有效期
	OTPMaxVerifyTries = 3                // 同一 OTP 最多验证失败次数，超限作废该码
	OTPSendInterval   = 60 * time.Second // 同一邮箱发送闸门（60s 仅可发送一次）
	OTPDailySendLimit = 10               // 每日发送上限（滚动 24h 窗口）
)

// User 对应 users 表（17 列）。可空列用指针承载 NULL 语义
// （pkg/db.ScanRows 原生支持指针扫描，ca-svc 先例）。
type User struct {
	ID                 string     `db:"id"`
	Email              string     `db:"email"`
	Name               string     `db:"name"`
	PasswordHash       string     `db:"password_hash"`
	RegionID           int8       `db:"region_id"`
	Country            string     `db:"country"`
	Language           string     `db:"language"`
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

// UserRole 对应 user_roles 表（复合主键 user_id + role_name，单角色替换语义）。
type UserRole struct {
	UserID   string `db:"user_id"`
	RoleName string `db:"role_name"`
}

// regionNames 固定 9 区域 ID→名称映射（1-9）。
// 顺序与 product-svc PR13 种子数据对齐（东亚/东南亚/中东/西欧/中东欧/北美/南美/非洲/大洋洲）；
// product-svc 是区域价格系数的权威源，user-svc 仅做注册/员工创建的 region_id 常量校验。
var regionNames = [10]string{
	1: "East Asia",
	2: "Southeast Asia",
	3: "Middle East",
	4: "Western Europe",
	5: "Central Eastern Europe",
	6: "North America",
	7: "South America",
	8: "Africa",
	9: "Oceania",
}

// ValidRegionID 校验 region_id 是否在固定 9 区域范围内。
func ValidRegionID(id int8) bool { return id >= 1 && id <= 9 }

// RegionName 返回 region_id 对应的区域名称，非法 id 返回错误。
func RegionName(id int8) (string, error) {
	if !ValidRegionID(id) {
		return "", fmt.Errorf("model: invalid region id %d", id)
	}
	return regionNames[id], nil
}
