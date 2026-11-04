package store

import (
	"context"
	"fmt"
	"strings"

	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
)

// ListCustomers 分页查询客户（role=customer），支持邮箱/姓名模糊搜索（通配符转义）、
// 状态 / 区域 / 销售过滤与 sales_id=unassigned 待分配清单（§9.1 L979）。
func (s *mysqlStore) ListCustomers(ctx context.Context, q CustomerQuery) ([]*model.User, int64, error) {
	limit, offset, err := db.Paginate(q.Page, q.PageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("store: list customers: %w", err)
	}
	base := " FROM users u WHERE u.role = 'customer'"
	args := make([]any, 0, 6)
	if q.Search != "" {
		base += " AND (u.email LIKE ? OR u.name LIKE ?)"
		like := escapeLike(q.Search)
		args = append(args, like, like)
	}
	if q.Status != "" {
		base += " AND u.status = ?"
		args = append(args, q.Status)
	}
	if q.RegionID != 0 {
		base += " AND u.region_id = ?"
		args = append(args, q.RegionID)
	}
	switch {
	case q.SalesIDUnassigned:
		base += " AND u.sales_id IS NULL"
	case q.SalesID != "":
		base += " AND u.sales_id = ?"
		args = append(args, q.SalesID)
	}

	var total int64
	if err := db.ScanValue(s.db.QueryRowContext(ctx, "SELECT COUNT(*)"+base, args...), &total); err != nil {
		return nil, 0, fmt.Errorf("store: list customers: count: %w", err)
	}

	// 三索引切片强制拷贝：args 余量未定时 append 会写穿原底层数组（别名隐患）
	pageArgs := append(args[:len(args):len(args)], limit, offset)
	rows, err := s.db.QueryContext(ctx, "SELECT "+userCols+base+" ORDER BY u.created_at DESC, u.id DESC LIMIT ? OFFSET ?", pageArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("store: list customers: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var items []*model.User
	if err := db.ScanRows(rows, &items); err != nil {
		return nil, 0, fmt.Errorf("store: list customers: scan: %w", err)
	}
	return items, total, nil
}

// ListCertificates 分页查询已签发证书（U21 ①：cert_id IS NOT NULL，查 users 冗余字段，
// GC20 不跨库查 ca_db），支持状态筛选与邮箱/姓名模糊搜索（通配符转义），
// 按签发时间倒序。
func (s *mysqlStore) ListCertificates(ctx context.Context, q CertQuery) ([]CertRow, int64, error) {
	limit, offset, err := db.Paginate(q.Page, q.PageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("store: list certificates: %w", err)
	}
	base := " FROM users u WHERE u.cert_id IS NOT NULL"
	args := make([]any, 0, 3)
	if q.Status != "" {
		base += " AND u.cert_status = ?"
		args = append(args, q.Status)
	}
	if q.Search != "" {
		base += " AND (u.email LIKE ? OR u.name LIKE ?)"
		like := escapeLike(q.Search)
		args = append(args, like, like)
	}

	var total int64
	if err := db.ScanValue(s.db.QueryRowContext(ctx, "SELECT COUNT(*)"+base, args...), &total); err != nil {
		return nil, 0, fmt.Errorf("store: list certificates: count: %w", err)
	}

	pageArgs := append(args[:len(args):len(args)], limit, offset)
	rows, err := s.db.QueryContext(ctx,
		"SELECT u.id, u.email, u.name, u.cert_id, u.cert_status, u.cert_issued_at"+base+" ORDER BY u.cert_issued_at DESC, u.id DESC LIMIT ? OFFSET ?",
		pageArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("store: list certificates: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var scanned []*CertRow
	if err := db.ScanRows(rows, &scanned); err != nil {
		return nil, 0, fmt.Errorf("store: list certificates: scan: %w", err)
	}
	items := make([]CertRow, 0, len(scanned))
	for _, r := range scanned {
		items = append(items, *r)
	}
	return items, total, nil
}

// escapeLike 转义 LIKE 通配符（%/\）并包裹 %（U21 ① 搜索：
// 防用户输入通配符改变匹配语义）；MySQL 默认转义符为反斜杠，无需 ESCAPE 子句。
func escapeLike(s string) string {
	s = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
	return "%" + s + "%"
}

// ListStaff 分页查询员工（4 种内部员工角色），支持姓名/邮箱/工号模糊搜索、
// 精确角色与状态过滤（§9.1 L982）。
func (s *mysqlStore) ListStaff(ctx context.Context, q StaffQuery) ([]*model.User, int64, error) {
	limit, offset, err := db.Paginate(q.Page, q.PageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("store: list staff: %w", err)
	}
	base := " FROM users u WHERE u.role IN ('sales','inspector','admin','senior_admin')"
	args := make([]any, 0, 5)
	if q.Search != "" {
		base += " AND (u.email LIKE ? OR u.name LIKE ? OR u.employee_no LIKE ?)"
		like := escapeLike(q.Search)
		args = append(args, like, like, like)
	}
	if q.Role != "" {
		base += " AND u.role = ?"
		args = append(args, q.Role)
	}
	if q.Status != "" {
		base += " AND u.status = ?"
		args = append(args, q.Status)
	}

	var total int64
	if err := db.ScanValue(s.db.QueryRowContext(ctx, "SELECT COUNT(*)"+base, args...), &total); err != nil {
		return nil, 0, fmt.Errorf("store: list staff: count: %w", err)
	}

	pageArgs := append(args[:len(args):len(args)], limit, offset)
	rows, err := s.db.QueryContext(ctx, "SELECT "+userCols+base+" ORDER BY u.created_at DESC, u.id DESC LIMIT ? OFFSET ?", pageArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("store: list staff: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var items []*model.User
	if err := db.ScanRows(rows, &items); err != nil {
		return nil, 0, fmt.Errorf("store: list staff: scan: %w", err)
	}
	return items, total, nil
}

// ListSuppliers 分页查询供应商（role=supplier），列表项含能力标签
// （按页内 supplier_id 集合一次查询聚合，避免逐行 N+1）。
func (s *mysqlStore) ListSuppliers(ctx context.Context, q SupplierQuery) ([]SupplierRow, int64, error) {
	limit, offset, err := db.Paginate(q.Page, q.PageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("store: list suppliers: %w", err)
	}
	base := " FROM users u WHERE u.role = 'supplier'"
	args := make([]any, 0, 6)
	if q.Status != "" {
		base += " AND u.status = ?"
		args = append(args, q.Status)
	}
	if q.RegionID != 0 {
		base += " AND u.region_id = ?"
		args = append(args, q.RegionID)
	}
	if q.Search != "" {
		base += " AND (u.email LIKE ? OR u.name LIKE ?)"
		like := escapeLike(q.Search)
		args = append(args, like, like)
	}
	if q.TagCategory != "" {
		base += " AND EXISTS (SELECT 1 FROM supplier_tags t WHERE t.supplier_id = u.id AND t.category = ?)"
		args = append(args, q.TagCategory)
	}

	var total int64
	if err := db.ScanValue(s.db.QueryRowContext(ctx, "SELECT COUNT(*)"+base, args...), &total); err != nil {
		return nil, 0, fmt.Errorf("store: list suppliers: count: %w", err)
	}

	pageArgs := append(args[:len(args):len(args)], limit, offset)
	rows, err := s.db.QueryContext(ctx, "SELECT "+userCols+base+" ORDER BY u.created_at DESC, u.id DESC LIMIT ? OFFSET ?", pageArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("store: list suppliers: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var users []*model.User
	if err := db.ScanRows(rows, &users); err != nil {
		return nil, 0, fmt.Errorf("store: list suppliers: scan: %w", err)
	}

	tagsBySupplier, err := s.tagsBySuppliers(ctx, users)
	if err != nil {
		return nil, 0, err
	}

	items := make([]SupplierRow, 0, len(users))
	for _, u := range users {
		items = append(items, SupplierRow{User: *u, Tags: tagsBySupplier[u.ID]})
	}
	return items, total, nil
}

// ListActiveSales 查询全部 active 状态的销售（U8 自动分配候选集）。
// 语言两级过滤与负载/业绩打分在 service 层完成；按创建时间升序返回，
// 保证平分取先创建者时结果确定。
func (s *mysqlStore) ListActiveSales(ctx context.Context) ([]*model.User, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+userCols+" FROM users WHERE role = 'sales' AND status = 'active' ORDER BY created_at ASC, id ASC")
	if err != nil {
		return nil, fmt.Errorf("store: list active sales: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var users []*model.User
	if err := db.ScanRows(rows, &users); err != nil {
		return nil, fmt.Errorf("store: list active sales: scan: %w", err)
	}
	return users, nil
}

// GetSupplierByID 按 ID 查供应商（含能力标签），非供应商或不存在返回 model.ErrUserNotFound。
func (s *mysqlStore) GetSupplierByID(ctx context.Context, supplierID string) (*SupplierRow, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+userCols+" FROM users WHERE id = ? AND role = 'supplier'",
		supplierID)
	if err != nil {
		return nil, fmt.Errorf("store: get supplier by id: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var users []*model.User
	if err := db.ScanRows(rows, &users); err != nil {
		return nil, fmt.Errorf("store: get supplier by id: scan: %w", err)
	}
	if len(users) == 0 {
		return nil, model.ErrUserNotFound
	}

	tags, err := s.GetSupplierTags(ctx, supplierID)
	if err != nil {
		return nil, err
	}
	return &SupplierRow{User: *users[0], Tags: tags}, nil
}

// ListEmployeeOptions 员工选项查询（U18 options：OR15 指派驻场监造下拉数据源，
// 按 name 升序）；role 由服务层限定（§9.1 L985 仅 inspector），此处不复核。
func (s *mysqlStore) ListEmployeeOptions(ctx context.Context, role string) ([]EmployeeOption, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT id, name, employee_no FROM users WHERE role = ? AND status = 'active' ORDER BY name ASC, id ASC",
		role)
	if err != nil {
		return nil, fmt.Errorf("store: list employee options: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var opts []*EmployeeOption
	if err := db.ScanRows(rows, &opts); err != nil {
		return nil, fmt.Errorf("store: list employee options: scan: %w", err)
	}
	items := make([]EmployeeOption, 0, len(opts))
	for _, o := range opts {
		items = append(items, *o)
	}
	return items, nil
}

// ListActiveUserIDsByRole 按角色列 active 用户 ID（gRPC ListUserIDsByRole，U10 /
// PR14 发券客户清单）；regionID > 0 时叠加区域过滤（0 = 不限区域，U10 ④ 哨兵）。
func (s *mysqlStore) ListActiveUserIDsByRole(ctx context.Context, role string, regionID int8) ([]string, error) {
	query := "SELECT id FROM users WHERE role = ? AND status = 'active'"
	args := []any{role}
	if regionID > 0 {
		query += " AND region_id = ?"
		args = append(args, regionID)
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list active user ids by role: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var ids []string
	if err := db.ScanValues(rows, &ids); err != nil {
		return nil, fmt.Errorf("store: list active user ids by role: scan: %w", err)
	}
	return ids, nil
}

// GetUserContacts 批量取联系信息（gRPC ListUsersByIDs，U10 ②）：
// 未命中的 id 自然省略（IN 子句不命中即无行），返回顺序不保证与请求同序。
func (s *mysqlStore) GetUserContacts(ctx context.Context, ids []string) ([]UserContactRow, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	clause, args, err := db.InClause("id", toAnySlice(ids))
	if err != nil {
		return nil, fmt.Errorf("store: get user contacts: %w", err)
	}
	rows, err := s.db.QueryContext(ctx,
		"SELECT id, email, name, language FROM users WHERE "+clause, args...)
	if err != nil {
		return nil, fmt.Errorf("store: get user contacts: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var contacts []*UserContactRow
	if err := db.ScanRows(rows, &contacts); err != nil {
		return nil, fmt.Errorf("store: get user contacts: scan: %w", err)
	}
	items := make([]UserContactRow, 0, len(contacts))
	for _, c := range contacts {
		items = append(items, *c)
	}
	return items, nil
}
