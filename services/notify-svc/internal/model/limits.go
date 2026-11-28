package model

// 入站校验上限（N30 为唯一登记处）与文案长度上限（N43 / N32 / N42）。
// 服务端对客户端组包内容做长度上限 + 字符白名单校验，不合规回 error 帧、不落库。
const (
	// MaxFrameBytes 单帧读入上限 64KB（N30 ①）：超限由 SetReadLimit 触发关闭连接（1009）。
	// GC53 的 1MB HTTP 请求体上限不覆盖 WS 帧。
	MaxFrameBytes = 64 << 10
	// MaxTextRunes kind=text 正文串上限（N30 ②，下限 1）。
	MaxTextRunes = 2000
	// MaxProductItems 选品清单条目上限（N30 ③，与订单明细上限同值 E10 ⑰，下限 1）。
	MaxProductItems = 100
	// MaxNameRunes / MaxSpecRunes 各自独立执行 1–255（N30 ③）——不得只校 name。
	MaxNameRunes = 255
	MaxSpecRunes = 255
	// MaxQty 数量上限（N30 ③，下限 1，须为整数）。
	MaxQty = 1_000_000
	// MaxClientMsgID 客户端幂等键长度上限（N28，下限 1，白名单 [A-Za-z0-9._-]）。
	MaxClientMsgID = 64
	// MaxTitleRunes notifications.title 字段宽度（N32 VARCHAR(255)）。
	MaxTitleRunes = 255
	// MaxBodyRunes notifications.body 字段宽度（N32 VARCHAR(512)）——
	// 与下面的内容上限是两个口径：字段能装 512，但 N43 要求摘要内容 ≤120。
	MaxBodyRunes = 512
	// MaxSummaryRunes 摘要内容上限（N43）：notifications.body 与
	// conversations.last_message 均 ≤120 字符。
	MaxSummaryRunes = 120
	// CatchupBatchWS WS 补投单批上限（N24 / N44）；REST 历史受 limit ≤100 约束（GC23 例外）。
	CatchupBatchWS = 200
	// PerPageUserConns 单用户同实例连接上限（N10）：超出握手 429。
	// 取 20 而非更小值——每个标签页各占一个连接（FW19）。
	PerPageUserConns = 20
)
