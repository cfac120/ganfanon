package jwtx

// 6 角色常量——跨服务共享词汇的单一事实源：users.role 列、JWT role claim、
// middleware.RequireRole 门禁参数与限流档位（GW3b）全部同值
// （U7 / AD2 权限矩阵；单角色模型，多角色 MVP 不支持）。
//
// **明确无 `order_tracker`（跟单员）角色**（U7）：寻源单由 `order.confirmed`
// 自动生成、供应商选定由 senior_admin 直接执行（S11），进度与质检通知对象为绑定销售。
//
// 各服务不得散落硬编码角色字符串（拼写错误应编译期暴露）；user-svc 的
// internal/model 以常量别名引用本定义，后续服务直接 import 本包。
const (
	RoleCustomer    = "customer"
	RoleSales       = "sales"
	RoleInspector   = "inspector"
	RoleAdmin       = "admin"
	RoleSeniorAdmin = "senior_admin"
	RoleSupplier    = "supplier"
)

// validRoles 角色全集白名单。
var validRoles = map[string]struct{}{
	RoleCustomer:    {},
	RoleSales:       {},
	RoleInspector:   {},
	RoleAdmin:       {},
	RoleSeniorAdmin: {},
	RoleSupplier:    {},
}

// ValidRole 校验是否 6 角色之一（注册/员工创建/门禁入参的共用校验）。
func ValidRole(role string) bool {
	_, ok := validRoles[role]
	return ok
}

// ClientRoles 返回可自助注册的两类客户端角色（customer/supplier）。
func ClientRoles() []string { return []string{RoleCustomer, RoleSupplier} }

// StaffRoles 返回四类内部员工角色（仅可经员工创建入口分配，不走公开注册；U7）。
func StaffRoles() []string {
	return []string{RoleSales, RoleInspector, RoleAdmin, RoleSeniorAdmin}
}
