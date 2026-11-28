// Package handler 是 notify-svc 的入站薄壳（GC25）：REST 11 行端点与 WS 握手 / 帧分派。
// 只做参数绑定、格式校验、身份取用与错误映射；业务判定一律在 service。
package handler

import (
	"context"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"

	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/service"
)

// Handlers 承载 REST 与 WS 入站。
type Handlers struct {
	svc           service.Service
	hub           *service.Hub
	authenticator *middleware.TokenAuthenticator
	upgrader      websocket.Upgrader
	sendLimit     *sendLimiter
}

// unreadCountResp 是两个未读数端点的响应体（N40：两个独立端点，禁止合并）。
type unreadCountResp struct {
	UnreadCount int64 `json:"unread_count"`
}

// ListInbox 站内消息列表。
// @Summary  站内消息列表（游标分页）
// @Tags     notifications
// @Param    cursor        query  string  false  "不透明游标"
// @Param    limit         query  int     false  "每页条数（默认 20，上限 100）"
// @Param    type          query  string  false  "通知编号（矩阵内 #N）"
// @Param    created_from  query  string  false  "起始时间 RFC 3339"
// @Param    created_to    query  string  false  "截止时间 RFC 3339"
// @Success  200  {object}  service.InboxPage
// @Failure  400  {object}  apperr.ErrorResponse
// @Failure  401  {object}  apperr.ErrorResponse
// @Router   /api/v1/notifications [get]
func (h *Handlers) ListInbox(c *gin.Context) {
	var q listQuery
	if !bindQuery(c, &q) || !validTimeCursor(c, q.Cursor) {
		return
	}
	page, err := h.svc.ListInbox(c.Request.Context(), middleware.CtxUserID(c), service.InboxQuery{
		Type: q.Type, CreatedFrom: q.CreatedFrom, CreatedTo: q.CreatedTo,
		Cursor: q.Cursor, Limit: q.Limit,
	})
	if err != nil {
		respondError(c, err)
		return
	}
	respondCursor(c, page.Items, page.NextCursor)
}

// UnreadInbox inbox 未读数。
// @Summary  inbox 未读数（N25 轮询端点）
// @Tags     notifications
// @Success  200  {object}  unreadCountResp
// @Failure  401  {object}  apperr.ErrorResponse
// @Router   /api/v1/notifications/unread-count [get]
func (h *Handlers) UnreadInbox(c *gin.Context) {
	n, err := h.svc.UnreadInbox(c.Request.Context(), middleware.CtxUserID(c))
	if err != nil {
		respondError(c, err)
		return
	}
	respondOK(c, unreadCountResp{UnreadCount: n})
}

// MarkInboxRead 单条置已读。
// @Summary  单条站内消息置已读
// @Tags     notifications
// @Param    id   path  string  true  "ObjectId hex"
// @Success  204
// @Failure  400  {object}  apperr.ErrorResponse
// @Failure  404  {object}  apperr.ErrorResponse
// @Router   /api/v1/notifications/{id}/read [post]
func (h *Handlers) MarkInboxRead(c *gin.Context) {
	id, ok := pathObjectID(c)
	if !ok {
		return
	}
	if err := h.svc.MarkInboxRead(c.Request.Context(), middleware.CtxUserID(c), id); err != nil {
		respondError(c, err)
		return
	}
	respondNoContent(c)
}

// MarkAllInboxRead 全部置已读。
// @Summary  全部站内消息置已读
// @Tags     notifications
// @Success  204
// @Failure  401  {object}  apperr.ErrorResponse
// @Router   /api/v1/notifications/read-all [post]
func (h *Handlers) MarkAllInboxRead(c *gin.Context) {
	if _, err := h.svc.MarkAllInboxRead(c.Request.Context(), middleware.CtxUserID(c)); err != nil {
		respondError(c, err)
		return
	}
	respondNoContent(c)
}

// ListConversations 会话列表。
// @Summary  询盘会话列表（按实际最后消息时间倒序、游标分页）
// @Tags     conversations
// @Param    cursor  query  string  false  "不透明游标"
// @Param    limit   query  int     false  "每页条数（默认 20，上限 100）"
// @Success  200  {object}  service.ConversationPage
// @Failure  400  {object}  apperr.ErrorResponse
// @Failure  503  {object}  apperr.ErrorResponse
// @Router   /api/v1/conversations [get]
func (h *Handlers) ListConversations(c *gin.Context) {
	var q convQuery
	if !bindQuery(c, &q) || !validTimeCursor(c, q.Cursor) {
		return
	}
	page, err := h.svc.ListConversations(c.Request.Context(),
		middleware.CtxUserID(c), middleware.CtxUserRole(c), q.Cursor, q.Limit)
	if err != nil {
		respondError(c, err)
		return
	}
	respondCursor(c, page.Items, page.NextCursor)
}

// ConversationHistory 会话历史。
// @Summary  询盘会话历史（按 seq 升序、游标分页；亦供跳号自愈补拉）
// @Tags     conversations
// @Param    id      path   string  true   "会话 UUID"
// @Param    cursor  query  string  false  "上一页末条 seq"
// @Param    limit   query  int     false  "每页条数（默认 20，上限 100）"
// @Success  200  {object}  service.MessagePage
// @Failure  400  {object}  apperr.ErrorResponse
// @Failure  403  {object}  apperr.ErrorResponse
// @Failure  404  {object}  apperr.ErrorResponse
// @Router   /api/v1/conversations/{id}/messages [get]
func (h *Handlers) ConversationHistory(c *gin.Context) {
	id, ok := pathUUID(c)
	if !ok {
		return
	}
	var q historyQuery
	if !bindQuery(c, &q) || !bindSeqCursor(c, q.Cursor) {
		return
	}
	page, err := h.svc.ConversationHistory(c.Request.Context(), middleware.CtxUserID(c), id, q.Cursor, q.Limit)
	if err != nil {
		respondError(c, err)
		return
	}
	respondCursor(c, page.Items, page.NextCursor)
}

// ConversationUnread 会话维度未读数。
// @Summary  会话维度未读总数（跨本人全部会话聚合）
// @Tags     conversations
// @Success  200  {object}  unreadCountResp
// @Failure  401  {object}  apperr.ErrorResponse
// @Router   /api/v1/conversations/unread-count [get]
func (h *Handlers) ConversationUnread(c *gin.Context) {
	n, err := h.svc.ConversationUnread(c.Request.Context(), middleware.CtxUserID(c))
	if err != nil {
		respondError(c, err)
		return
	}
	respondOK(c, unreadCountResp{UnreadCount: n})
}

// MarkConversationRead 会话已读位点上报。
// @Summary  上报会话已读位点（max 单调推进）
// @Tags     conversations
// @Param    id    path  string       true  "会话 UUID"
// @Param    body  body  readSeqReq   true  "last_read_seq（0 ≤ 值 ≤ last_seq）"
// @Success  204
// @Failure  400  {object}  apperr.ErrorResponse
// @Failure  403  {object}  apperr.ErrorResponse
// @Failure  404  {object}  apperr.ErrorResponse
// @Router   /api/v1/conversations/{id}/read [post]
func (h *Handlers) MarkConversationRead(c *gin.Context) {
	id, ok := pathUUID(c)
	if !ok {
		return
	}
	var req readSeqReq
	if err := c.ShouldBindJSON(&req); err != nil || req.LastReadSeq == nil {
		respondError(c, errInvalidParam())
		return
	}
	if err := h.svc.MarkConversationRead(c.Request.Context(), middleware.CtxUserID(c), id, *req.LastReadSeq); err != nil {
		respondError(c, err)
		return
	}
	respondNoContent(c)
}

// ListDeadLetters 本服务消费死信列表。
// @Summary  消费死信列表（SA-only，游标分页）
// @Tags     ops
// @Param    service         path   string  true   "固定 notify-svc"
// @Param    consumer_group  query  string  false  "消费组筛选"
// @Param    cursor          query  string  false  "不透明游标"
// @Param    limit           query  int     false  "每页条数（默认 20，上限 100）"
// @Success  200  {object}  service.DeadLetterPage
// @Failure  400  {object}  apperr.ErrorResponse
// @Failure  403  {object}  apperr.ErrorResponse
// @Router   /api/v1/admin/ops/{service}/dead-letters [get]
func (h *Handlers) ListDeadLetters(c *gin.Context) {
	if !pathService(c) {
		return
	}
	var q convQuery
	if !bindQuery(c, &q) || !validTimeCursor(c, q.Cursor) {
		return
	}
	page, err := h.svc.ListDeadLetters(c.Request.Context(), q.ConsumerGroup, q.Cursor, q.Limit)
	if err != nil {
		respondError(c, err)
		return
	}
	respondCursor(c, page.Items, page.NextCursor)
}

// ReplayDeadLetter 人工重放死信。
// @Summary  重放消费死信（SA-only；以原 event_id 幂等重跑）
// @Tags     ops
// @Param    service  path  string  true  "固定 notify-svc"
// @Param    id       path  string  true  "死信 UUID"
// @Success  200  {object}  service.ReplayResult
// @Failure  400  {object}  apperr.ErrorResponse
// @Failure  404  {object}  apperr.ErrorResponse
// @Failure  500  {object}  apperr.ErrorResponse
// @Router   /api/v1/admin/ops/{service}/dead-letters/{id}/replay [post]
func (h *Handlers) ReplayDeadLetter(c *gin.Context) {
	if !pathService(c) {
		return
	}
	id, ok := pathOpaqueID(c)
	if !ok {
		return
	}
	// 重放是同步的长操作：套固定预算，耗尽即按失败语义返回，不让 handler 撞 WriteTimeout 或随客户端断开半途而废。
	ctx, cancel := context.WithTimeout(c.Request.Context(), replayTimeBudget)
	defer cancel()
	res, err := h.svc.ReplayDeadLetter(ctx, middleware.CtxUserID(c), id)
	if err != nil {
		respondError(c, err)
		return
	}
	respondOK(c, res)
}

// replayTimeBudget 是同步重放的时间预算，须低于 http.Server 的 WriteTimeout（30s）并留出写响应的余量。
// 重放同步跑完整条 HandleEvent（OR20 ④：响应须回报本次是否降级）；多收件人的邮件事件在 SMTP 慢时
// 可能超过 WriteTimeout——届时响应写失败而 handler 仍在跑，或客户端断开、请求 ctx 取消令重放中途失败。
// 预算耗尽按 OR20 ④ 的失败语义回 500 + ops_replay failed；已发成功的收件人由 sent 判据保护，重试可续跑。
// 取值待登记（OR20 ④）；包级变量供测试注入短预算。
var replayTimeBudget = 25 * time.Second
