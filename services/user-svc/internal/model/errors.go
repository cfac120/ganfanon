package model

import "errors"

// 持久层哨兵错误：store 将未命中/冲突翻译为哨兵，service 层据此映射 pkg/apperr。
var (
	// ErrUserNotFound 用户不存在（GetUserByEmail/GetUserByID/GetRoleByUserID 未命中）。
	ErrUserNotFound = errors.New("model: user not found")
	// ErrUserDisabled 账号已禁用（U5 登录拒绝）。
	ErrUserDisabled = errors.New("model: user disabled")
	// ErrEmailDuplicate 邮箱已占用（users.uk_email 唯一键冲突，MySQL 1062）。
	ErrEmailDuplicate = errors.New("model: email already exists")
	// ErrEmployeeNoDuplicate 员工工号已占用（users.uk_employee_no 唯一键冲突，MySQL 1062）。
	ErrEmployeeNoDuplicate = errors.New("model: employee no already exists")
)
