package service

import (
	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/db"
)

// NormalizePaging 在 service 入口归一化分页参数，把 pkg/db.Paginate 的裸错误映射为 400。
// 返回值与 SQL 实际使用的 limit/offset 同源，供响应回带 page/page_size。
func NormalizePaging(page, pageSize int) (int, int, error) {
	limit, offset, err := db.Paginate(page, pageSize)
	if err != nil {
		return 0, 0, apperr.ErrInvalidParam.WithMessage("invalid pagination parameters")
	}
	return offset/limit + 1, limit, nil
}

// CheckPaging 在 service 入口校验分页参数，把 pkg/db.Paginate 的裸错误映射为 400。
//
// GC23 / D5 / M6 的分层口径：`middleware.PagingQuery` 的 binding tag 只拦下界（负值），
// **全部上界（page_size ≤100、page ≤1e6）一律由 D5 判定并由调用方映射 400**——store 层
// Paginate 返回的裸 error 无哨兵可辨，穿透到 handler 会被 respondError 兜成 500（FE7 语义错位、
// 客户端入参错误污染服务端故障告警面）。故列表类 service 一律在调 store 前置本关口。
//
// 适用面 = §9.2 全部 7 个分页端点：GET /products、/admin/products、/admin/coupon-templates、
// /sales/coupon-templates、/admin/coupons/stats、/admin/coupons/usages、
// /admin/ops/{service}/dead-letters。store 层仍自行 Paginate 取 limit/offset（D5）。
func CheckPaging(page, pageSize int) error {
	_, _, err := NormalizePaging(page, pageSize)
	return err
}
