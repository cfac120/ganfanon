package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"go.uber.org/zap"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/model"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/service"
)

// closeTryAgainLater 是「稍后重试」的关闭码：Register 竞态失败、补投请求无法处理时关闭该连接
// （N10：升级后判定失败即关闭该连接）。
const closeTryAgainLater = 1013

// newHandlers 由装配依赖构造入站薄壳。
func newHandlers(d Deps) *Handlers {
	up := d.Upgrader
	if up.CheckOrigin == nil {
		// N1 登记选型：凭据是查询参数 token 而非 cookie（SSR cookie 仅 gateway 侧，GC55），
		// 跨站劫持不适用，故放行任意 Origin、不另设白名单。
		up.CheckOrigin = func(*http.Request) bool { return true }
	}
	return &Handlers{
		svc: d.Svc, hub: d.Hub, authenticator: d.Authenticator, upgrader: up,
		sendLimit: newSendLimiter(time.Now),
	}
}

// authorizeHandshake 是握手判定：认证**必须**走 M4 的 token 级入口
// （与 REST 中间件同一实现：验签 + user:revoked_at 吊销检查 + 2s 预算与降级口径，
// GC37 / J11），不另写一套。失败一律 401（E10 ⑦ 四条同码不拆新号）。
func (h *Handlers) authorizeHandshake(ctx context.Context, token string) (service.ConnIdentity, *apperr.AppError) {
	claims, err := h.authenticator.AuthenticateToken(ctx, token)
	if err != nil {
		return service.ConnIdentity{}, middleware.UnauthorizedAppError(err)
	}
	id, err := h.svc.AuthorizeConn(ctx, claims)
	if err == nil {
		return id, nil
	}
	ae := toAppError(err)
	if errors.Is(err, service.ErrSalesUnassigned) {
		return service.ConnIdentity{}, ae.WithMessage("no sales assigned yet, please wait for assignment")
	}
	return service.ConnIdentity{}, ae
}

// wsHandshake 处理 GET /ws/chat?token=<JWT>（N1：经 Ingress 直连、不经 gateway）。
// @Summary WebSocket chat handshake
// @Tags chat
// @Produce json
// @Param token query string true "Access token"
// @Success 101
// @Failure 401 {object} object
// @Router /ws/chat [get]
// 判定顺序不可颠倒：authorizeHandshake → Hub.Admit（只判不占位）→ 升级 → Hub.Register。
// **日志只记 user_id 与连接结果，不记 URL / token**（N2 ①，token 在查询参数中；
// 查询串已由 wsTokenScrub 从请求对象上抹掉）。
func (h *Handlers) wsHandshake(c *gin.Context) {
	ctx := c.Request.Context()
	id, ae := h.authorizeHandshake(ctx, wsToken(c))
	if ae != nil {
		respondError(c, ae)
		return
	}
	if err := h.hub.Admit(id.UserID); err != nil {
		respondError(c, err)
		return
	}
	ws, err := h.upgrader.Upgrade(c.Writer, c.Request, nil)
	if err != nil {
		// Upgrade 失败时已自行写过响应；只记结果，不记 URL / token。
		logger.LFromContext(ctx).Warn("ws: upgrade failed", zap.String("user_id", id.UserID))
		return
	}
	conn := service.NewConn(ws, id, h.hub)
	if err := h.hub.Register(conn); err != nil {
		// Admit 与 Register 之间的竞态：关闭该连接（1013），不留在连接表里。
		if err := ws.WriteControl(websocket.CloseMessage,
			websocket.FormatCloseMessage(closeTryAgainLater, "capacity"), time.Now().Add(writeControlTimeout)); err != nil {
			logger.LFromContext(ctx).Warn("ws: write capacity close frame failed", zap.Error(err))
		}
		_ = ws.Close()
		return
	}
	logger.LFromContext(ctx).Info("ws: connection established",
		zap.String("user_id", id.UserID), zap.String("role", id.Role))
	conn.Run(ctx, h.dispatch)
	logger.LFromContext(ctx).Info("ws: connection closed", zap.String("user_id", id.UserID))
}

const writeControlTimeout = 10 * time.Second

// errRateLimitExceeded 是 send_message 超限时的 429 错误帧（取局部副本，不得返回指向包级哨兵的指针）。
func errRateLimitExceeded() *apperr.AppError {
	e := apperr.ErrRateLimitExceeded
	return &e
}

// dispatch 分派上行帧（N44）。被拒的 send_message 与无法处理的 catchup_request
// 一律回 error 帧，不静默丢弃；code 取 Err* 码值。
func (h *Handlers) dispatch(ctx context.Context, c *service.Conn, f service.InboundFrame) {
	id := c.Identity()
	switch f.FrameType {
	case service.FrameSendMessage:
		// 上行限流按 user_id 计（见 sendLimiter）：超限回 error 帧、不断连，不入站校验、不落库。
		if !h.sendLimit.allow(id.UserID) {
			sendErrorFrame(c, errRateLimitExceeded(), ctx)
			return
		}
		var in service.InboundMessage
		if err := json.Unmarshal(f.Payload, &in); err != nil {
			sendErrorFrame(c, errInvalidParam(), ctx)
			return
		}
		ack, err := h.svc.HandleSend(ctx, id, in)
		if err != nil {
			sendErrorFrame(c, toAppError(err), ctx)
			return
		}
		c.Enqueue(service.OutboundFrame{FrameType: service.FrameSendAck, Payload: ack})

	case service.FrameCatchupRequest:
		var req service.CatchupRequest
		if err := json.Unmarshal(f.Payload, &req); err != nil {
			sendErrorFrame(c, errInvalidParam(), ctx)
			return
		}
		c.BeginCatchup()
		msgs, hasMore, err := h.svc.Catchup(ctx, id, req.ConversationID, req.LastSeq, model.CatchupBatchWS)
		if err != nil {
			// 无法处理的 catchup_request 回 error 帧（N44），随后关闭连接（1013）：补投闸门没有「完成」的
			// 保证——保持它会令此后所有会话的实时 chat_message 只进缓存不下发、且缓存只增不减。
			// 关闭经写循环排队，客户端先收到 error 帧、后收到关闭帧；重连后重新补投（N24），消息已落库不丢。
			sendErrorFrame(c, toAppError(err), ctx)
			c.Close(closeTryAgainLater, "catchup failed")
			return
		}
		c.SendCatchup(msgs, hasMore)

	default:
		sendErrorFrame(c, errInvalidParam(), ctx)
	}
}

// sendErrorFrame 经统一 envelope 回 error 帧（字段与 FE7 错误 envelope 同）。
func sendErrorFrame(c *service.Conn, ae *apperr.AppError, ctx context.Context) {
	c.Enqueue(service.OutboundFrame{FrameType: service.FrameError, Payload: service.ErrorFrame{
		Code: ae.Code, Message: ae.Message, TraceID: apperr.TraceIDFromCtx(ctx),
	}})
}
