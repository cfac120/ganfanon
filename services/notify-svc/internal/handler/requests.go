package handler

import (
	"regexp"

	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/cfac120/ganfanon/services/notify-svc/internal/store"
)

// serviceName 是运维端点 {service} 的唯一合法取值（§9.5）。
const serviceName = "notify-svc"

// reUUID 是路径 {id} 的会话 UUID 形态（36 字符，GC27）。
var reUUID = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// listQuery 是 inbox 列表入参（GC23 例外：limit 默认 20 / 上限 100 / 超限 400）。
type listQuery struct {
	Cursor      string `form:"cursor"`
	Limit       int    `form:"limit" binding:"omitempty,min=1,max=100"`
	Type        string `form:"type"`
	CreatedFrom string `form:"created_from"`
	CreatedTo   string `form:"created_to"`
}

// convQuery 是会话列表 / 死信列表的游标入参。
type convQuery struct {
	Cursor        string `form:"cursor"`
	Limit         int    `form:"limit" binding:"omitempty,min=1,max=100"`
	ConsumerGroup string `form:"consumer_group"`
}

// historyQuery 是会话历史入参（cursor 为十进制 seq 串，与时间游标不同口径）。
type historyQuery struct {
	Cursor string `form:"cursor"`
	Limit  int    `form:"limit" binding:"omitempty,min=1,max=100"`
}

// readSeqReq 是位点上报体。指针区分缺省；非整数 / 负数 / 超 uint64 由绑定层判 400，
// 上界（≤ last_seq）由 service 判（N42 ③）。
type readSeqReq struct {
	LastReadSeq *uint64 `json:"last_read_seq" binding:"required"`
}

// bindQuery 绑定查询参数；失败一律 ErrInvalidParam（400）。
func bindQuery(c *gin.Context, q any) bool {
	if err := c.ShouldBindQuery(q); err != nil {
		respondError(c, errInvalidParam())
		return false
	}
	return true
}

// validTimeCursor 校验不透明时间游标（N34：解码失败即 400，不信任客户端拼接）。
func validTimeCursor(c *gin.Context, cursor string) bool {
	if cursor == "" {
		return true
	}
	if _, _, err := store.DecodeCursor(cursor); err != nil {
		respondError(c, errInvalidParam())
		return false
	}
	return true
}

// bindSeqCursor 校验会话历史的十进制 seq 游标。
func bindSeqCursor(c *gin.Context, cursor string) bool {
	if cursor == "" {
		return true
	}
	if _, err := store.DecodeSeqCursor(cursor); err != nil {
		respondError(c, errInvalidParam())
		return false
	}
	return true
}

// pathUUID 校验路径 {id} 为 UUID（非 UUID → 400）。
func pathUUID(c *gin.Context) (string, bool) {
	id := c.Param("id")
	if !reUUID.MatchString(id) {
		respondError(c, errInvalidParam())
		return "", false
	}
	return id, true
}

// pathObjectID 校验路径 {id} 为 ObjectId hex（非 hex → 400，N33）。
func pathObjectID(c *gin.Context) (string, bool) {
	id := c.Param("id")
	if _, err := bson.ObjectIDFromHex(id); err != nil {
		respondError(c, errInvalidParam())
		return "", false
	}
	return id, true
}

// pathService 校验运维端点的 {service} 只能是本服务。
func pathService(c *gin.Context) bool {
	if c.Param("service") != serviceName {
		respondError(c, errInvalidParam())
		return false
	}
	return true
}

// pathOpaqueID 取死信 {id}（应用层 UUID v4，非 ObjectId hex；存在性由 service 判 404）。
func pathOpaqueID(c *gin.Context) (string, bool) {
	id := c.Param("id")
	if id == "" {
		respondError(c, errInvalidParam())
		return "", false
	}
	return id, true
}
