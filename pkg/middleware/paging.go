package middleware

// PagingQuery 分页参数（REST 分页：默认 page_size=20 / page=1、上界
// page_size=100 / page=1e6；1e6 与 pkg/db 的 maxPage、common.v1.Pagination 的
// 注解 lte:1000000 同值，权威源为 pkg/db（D5 / M6），本注释不作第二事实源）。
//
// binding 只拦负值与非法的下界（min=1）；**缺省 0 的归一化与全部上界一律交给
// service 层的 pkg/db.Paginate 判定**（它把裸错误映射为 400）。
// 这样 100 / 1e6 这组数值只有 pkg/db 一份定义：binding tag 是字符串字面量、
// 无法插值常量，一旦在 tag 里再写一份就变成「两份同值靠注释同步」的漂移源。
//
// 各服务列表端点的查询结构内嵌本结构，避免分页校验规则多处复制。
type PagingQuery struct {
	Page     int `form:"page" binding:"omitempty,min=1"`
	PageSize int `form:"page_size" binding:"omitempty,min=1"`
}
