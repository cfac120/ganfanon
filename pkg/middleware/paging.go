package middleware

// PagingQuery GC23 分页参数（REST 分页：默认 page_size=20、最大 100、超限 400——
// binding 层 max=100 拦截；缺省 0 由 service 层 db.Paginate 归一化为默认值）。
// 各服务列表端点的查询结构内嵌本结构，避免分页校验规则多处复制。
type PagingQuery struct {
	Page     int `form:"page" binding:"omitempty,min=1"`
	PageSize int `form:"page_size" binding:"omitempty,min=1,max=100"`
}
