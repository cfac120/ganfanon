package service

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net"
	"slices"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"go.uber.org/zap"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/model"
)

// 连接生命周期常量（N7 / N8 为权威口径）。Hijack 后 http.Server 的读写 deadline
// 不再生效，故连接本身必须自带 deadline，不得留空。
const (
	pingInterval  = 30 * time.Second // 服务端每 30s ping（N7）
	readDeadline  = 60 * time.Second // 60s 无帧（含 pong）即关闭（N8）
	writeDeadline = 10 * time.Second // 每次写前设单次写 deadline，写后清除（N8）
	sendBuffer    = 64               // 写队列缓冲：写串行化，gorilla 只允许一个并发写者

	// sendStallTimeout 是写队列满时投递方最多等待的时长。队列满有两种成因：补投末批后的冲刷等突发
	// （生产快于消费，写循环很快排空），以及对端已停止读取（单次要等 writeDeadline 才判写超时）。
	// 等待把两者都限定在此时长内：突发照常送达，慢连接到点即被关闭——投递方（Hub 的唯一订阅协程、
	// Push 的调用方）不再被一条慢连接拖住 writeDeadline，N8「不得拖住同实例的广播」。
	sendStallTimeout = 2 * time.Second

	// 补投缓存（闸门期间只缓存不下发的实时 chat_message）的上限。闸门按连接维度、无「完成」路径时
	// （补投请求失败、或客户端不再续拉）缓存只增不减，故必须设界；溢出即关闭该连接（1013），
	// 客户端重连后重新补投（N24）——消息已落库，不丢。
	maxPendingFrames = 4096
	maxPendingBytes  = 2 << 20
	// hubPendingBudget 是实例内全部连接补投缓存的字节总预算：各连接的缓存共享同一份线上字节
	// （按连接重复计账，偏保守），但不同会话的帧各不相同——只有实例级总账才能界定进程内存。
	hubPendingBudget = 32 << 20
)

// WS 关闭码（N8 登记）：读超时 1001 / 写超时 1011 / 帧超限 1009（库内行为）/
// 握手 token 到期 4401 / 服务停机 1001 going away / 补投缓存溢出、慢连接、补投失败 1013。
const (
	closeGoingAway     = websocket.CloseGoingAway         // 1001
	closeInternalErr   = websocket.CloseInternalServerErr // 1011
	closeTryAgainLater = websocket.CloseTryAgainLater     // 1013
	closeTokenExpired  = 4401
)

// wsConn 是 gorilla 连接的窄接口：生产实参 *websocket.Conn，
// 测试注入假连接（synctest bubble 内不能用真实网络）。
type wsConn interface {
	SetReadLimit(int64)
	SetReadDeadline(time.Time) error
	// SetPongHandler / SetPingHandler 是 N8「每收到一帧（含 pong）续期」的必要面：
	// gorilla 的 ReadMessage 不返回控制帧，续期只能经 handler 钩子完成。
	SetPongHandler(func(string) error)
	SetPingHandler(func(string) error)
	ReadMessage() (int, []byte, error)
	SetWriteDeadline(time.Time) error
	WriteMessage(int, []byte) error
	WriteControl(int, []byte, time.Time) error
	Close() error
}

// pendingFrame 是补投期间缓存的一帧实时 chat_message 的线上字节。同一帧在本实例各连接间共享，
// 不复制；按 (conversation_id, seq) 排序去重后原样下发。
type pendingFrame struct {
	conversationID string
	seq            uint64
	raw            []byte
}

// frameMeta 是 seq 闸门的判据：仅带 seq 的 chat_message 参与（其余帧类型直接下发）。
type frameMeta struct {
	conversationID string
	seq            uint64
	chat           bool
}

// closeRequest 是经写循环排队的关闭请求：排在它之前入队的帧先写完，再发关闭帧。
type closeRequest struct {
	code   int
	reason string
}

// Conn 是一条 WS 连接。mu 同时保护补投闸门与 pendingRealtime，
// 防止 Hub.Push（远端广播 goroutine）与 readLoop 的数据竞争。
type Conn struct {
	ws      wsConn
	userID  string
	role    string
	salesID string
	exp     time.Time
	hub     *Hub

	send      chan []byte
	closeReq  chan closeRequest
	done      chan struct{}
	closeOnce sync.Once

	mu              sync.Mutex
	closed          bool
	catchingUp      bool
	pendingRealtime []pendingFrame
	pendingBytes    int
}

// NewConn 由升级后的连接与握手身份构造。
func NewConn(ws wsConn, id ConnIdentity, hub *Hub) *Conn {
	return &Conn{
		ws: ws, userID: id.UserID, role: id.Role, salesID: id.SalesID, exp: id.Exp,
		hub: hub, send: make(chan []byte, sendBuffer), closeReq: make(chan closeRequest, 1),
		done: make(chan struct{}),
	}
}

// frameMetaOf 取一帧的闸门判据：仅 chat_message 且 seq > 0 时参与 seq 闸门。
func frameMetaOf(frame OutboundFrame) frameMeta {
	om, ok := frame.Payload.(OutboundMessage)
	if !ok || frame.FrameType != FrameChatMessage || om.Seq == 0 {
		return frameMeta{}
	}
	return frameMeta{conversationID: om.ConversationID, seq: om.Seq, chat: true}
}

// Enqueue 投递一帧。**补投完成前不得转发实时消息**（N24）：
// catchingUp 期间只把带 seq 的 chat_message 写入 pendingRealtime；
// notification / unread_count / send_ack / error 不参与 seq 闸门，直接下发。
func (c *Conn) Enqueue(frame OutboundFrame) {
	raw, err := json.Marshal(frame)
	if err != nil {
		logger.L().Warn("ws: frame marshal failed", zap.String("frame_type", frame.FrameType), zap.Error(err))
		return
	}
	c.enqueueRaw(raw, frameMetaOf(frame))
}

// enqueueRaw 按闸门投递一行线上字节（各连接复用同一份，不重复序列化）。
func (c *Conn) enqueueRaw(raw []byte, m frameMeta) {
	// 已关闭的连接不再接收任何帧：否则帧会在 Run 清理补投缓存之后才挤进来，占住实例级预算无人归还。
	// closed 与缓存清理同受 c.mu 保护，两者可线性化。
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	if m.chat && c.catchingUp {
		// 缓存溢出（条数 / 字节 / 实例级预算任一）即关闭：闸门没有完成的保证，不能让缓存无界增长。
		if len(c.pendingRealtime) >= maxPendingFrames || c.pendingBytes+len(raw) > maxPendingBytes ||
			!c.hub.tryReservePending(len(raw)) {
			c.mu.Unlock()
			c.closeAsync(closeTryAgainLater, "catchup buffer full")
			return
		}
		c.pendingRealtime = append(c.pendingRealtime, pendingFrame{conversationID: m.conversationID, seq: m.seq, raw: raw})
		c.pendingBytes += len(raw)
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()
	c.sendRaw(raw)
}

// BeginCatchup 抬起补投闸门（重连补投与活连接跳号自愈共用）。
func (c *Conn) BeginCatchup() {
	c.mu.Lock()
	c.catchingUp = true
	c.mu.Unlock()
}

// SendCatchup 下发一批补投帧；hasMore=false 的末批之后才落闸门并按 seq 排序、
// 去重冲刷补投期间缓存的实时帧（N24）。payload 仅 messages[]，不外泄 has_more。
func (c *Conn) SendCatchup(messages []OutboundMessage, hasMore bool) {
	c.sendFrame(OutboundFrame{FrameType: FrameCatchupMessages, Payload: CatchupMessages{Messages: messages}})
	if hasMore {
		return
	}
	for _, f := range sortAndDedupe(c.takePendingAndDropGate()) {
		c.sendRaw(f.raw)
	}
}

// takePendingAndDropGate 取走补投缓存并同时落闸门（补投已追平的实时帧路径）。
func (c *Conn) takePendingAndDropGate() []pendingFrame {
	return c.takePendingInternal(true)
}

// takePendingKeepGate 仅取走补投缓存、不落闸门（连接关闭清理路径）。
func (c *Conn) takePendingKeepGate() []pendingFrame {
	return c.takePendingInternal(false)
}

// takePendingInternal 取走并清空补投缓存、归还实例级预算；dropGate 时同时落闸门。
// 落闸门与取走缓存在同一临界区：其间到达的实时帧要么进缓存被本次取走，要么直接下发，
// 不会滞留在缓存里。
func (c *Conn) takePendingInternal(dropGate bool) []pendingFrame {
	c.mu.Lock()
	if dropGate {
		c.catchingUp = false
	}
	pending := c.pendingRealtime
	n := c.pendingBytes
	c.pendingRealtime, c.pendingBytes = nil, 0
	c.mu.Unlock()
	c.hub.releasePending(n)
	return pending
}

// sortAndDedupe 按会话分组、各会话内按 seq 升序，并以 **(conversation_id, seq)** 去重
// （迟到的重复帧不得重复渲染）。销售一条连接承载多个会话，而 seq 只在会话内单调：
// 只按 seq 去重会把别的会话同号的消息误判为重复帧而丢弃。
func sortAndDedupe(frames []pendingFrame) []pendingFrame {
	if len(frames) == 0 {
		return nil
	}
	out := slices.Clone(frames)
	slices.SortFunc(out, func(a, b pendingFrame) int {
		if c := cmp.Compare(a.conversationID, b.conversationID); c != 0 {
			return c
		}
		return cmp.Compare(a.seq, b.seq)
	})
	dedup := out[:0]
	var lastConv string
	var lastSeq uint64
	for i, f := range out {
		if i > 0 && f.conversationID == lastConv && f.seq == lastSeq {
			continue
		}
		lastConv, lastSeq = f.conversationID, f.seq
		dedup = append(dedup, f)
	}
	return dedup
}

func (c *Conn) sendFrame(frame OutboundFrame) {
	raw, err := json.Marshal(frame)
	if err != nil {
		logger.L().Warn("ws: frame marshal failed", zap.String("frame_type", frame.FrameType), zap.Error(err))
		return
	}
	c.sendRaw(raw)
}

// sendRaw 把一行线上字节交给写循环。写队列满时最多等 sendStallTimeout：仍满即判为慢连接并
// 关闭（消息已落库，对端重连后经 N24 补投取得），不无限期等待、不拖住投递方。
func (c *Conn) sendRaw(raw []byte) {
	select {
	case c.send <- raw:
		return
	case <-c.done:
		return
	default:
	}
	t := time.NewTimer(sendStallTimeout)
	defer t.Stop()
	select {
	case c.send <- raw:
	case <-c.done:
	case <-t.C:
		c.closeAsync(closeTryAgainLater, "slow consumer")
	}
}

// Close 请求关闭连接。关闭请求经写循环排队：先把已在写队列中的帧（如 error 帧）写完，再发关闭帧
// 并断开——保证客户端先收到 error 帧、后收到关闭帧（N44：无法处理的请求一律回错，不静默丢弃）。
// 不阻塞调用方；重复调用与并发调用安全。
func (c *Conn) Close(code int, reason string) {
	select {
	case c.closeReq <- closeRequest{code: code, reason: reason}:
	case <-c.done:
	}
}

// closeAsync 异步关闭（不阻塞调用方）：写关闭帧最长受 writeDeadline 约束，向已停止读取的对端
// 写入会卡满这段时长——投递路径（Hub 的唯一订阅协程、Push 调用方）不能被它拖住（N8）。
func (c *Conn) closeAsync(code int, reason string) {
	go c.closeWith(code, reason)
}

// closeWith 发关闭帧并终止连接（幂等）。写控制帧走 WriteControl——
// gorilla 只允许一个并发写者，控制帧可与数据帧并发。
func (c *Conn) closeWith(code int, reason string) {
	c.closeOnce.Do(func() {
		// 先置 closed、关 done：此后到达的帧一律丢弃，在写队列上等待的投递方立即返回。
		c.mu.Lock()
		c.closed = true
		c.mu.Unlock()
		close(c.done)
		// WriteControl 的首参是**消息类型**（CloseMessage），关闭码在 payload 里；
		// 传关闭码会被 gorilla 判 bad write message type，关闭帧发不出、对端只见 1006。
		if werr := c.ws.WriteControl(websocket.CloseMessage,
			websocket.FormatCloseMessage(code, reason), time.Now().Add(writeDeadline)); werr != nil {
			logger.L().Warn("ws: write close frame failed", zap.Int("code", code), zap.Error(werr))
		}
		_ = c.ws.Close()
	})
}

// Identity 返回连接身份（供 handler 分派帧时做归属校验）。
func (c *Conn) Identity() ConnIdentity {
	return ConnIdentity{UserID: c.userID, Role: c.role, SalesID: c.salesID, Exp: c.exp}
}

// FrameDispatcher 由 handler 注入：分派上行帧并回写 send_ack / error / catchup_messages。
// service 不感知 HTTP 与路由，handler 不做业务判定（GC25 入站薄壳）。
type FrameDispatcher func(ctx context.Context, c *Conn, f InboundFrame)

// Run 启动读 / 写 / ping 循环，退出时释放补投缓存占用的实例级预算并 hub.Unregister（GC53）。
// Hijack 后 http.Server 的超时不再生效，故连接自带 deadline，不得留空（N8）。
func (c *Conn) Run(ctx context.Context, dispatch FrameDispatcher) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer c.hub.Unregister(c)
	// 断连即丢弃补投缓存（不冲刷），并归还实例级预算。
	defer c.takePendingKeepGate()

	c.ws.SetReadLimit(model.MaxFrameBytes)
	c.ws.SetPongHandler(func(string) error {
		return c.ws.SetReadDeadline(time.Now().Add(readDeadline))
	})
	c.ws.SetPingHandler(func(appData string) error {
		_ = c.ws.SetReadDeadline(time.Now().Add(readDeadline))
		return c.ws.WriteControl(websocket.PongMessage, []byte(appData), time.Now().Add(writeDeadline))
	})
	_ = c.ws.SetReadDeadline(time.Now().Add(readDeadline))

	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		c.writeLoop(ctx)
	}()

	c.readLoop(ctx, dispatch)
	cancel()
	<-writerDone
	// 读写循环均已退出：同步关闭（幂等）。必须先于上面的 defer 执行——此后到达的帧一见 closed 即丢弃，
	// 不会在缓存清理之后又占住实例级预算。
	c.closeWith(closeGoingAway, "connection closed")
}

// readLoop 每收到一帧续期读 deadline；到点未收到即关闭 1001（N8）。
// 帧超限由 SetReadLimit 触发、gorilla 自行以 1009 关闭（库内行为，经组件⑧ 真实连接断言）。
func (c *Conn) readLoop(ctx context.Context, dispatch FrameDispatcher) {
	for ctx.Err() == nil {
		_ = c.ws.SetReadDeadline(time.Now().Add(readDeadline))
		mt, raw, err := c.ws.ReadMessage()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			c.closeAsync(closeGoingAway, "read timeout")
			return
		}
		_ = c.ws.SetReadDeadline(time.Now().Add(readDeadline))
		if mt != websocket.TextMessage {
			continue
		}
		var f InboundFrame
		if err := json.Unmarshal(raw, &f); err != nil || f.FrameType == "" {
			// 无法处理的帧一律回 error 帧，不静默丢弃（N44）。
			c.sendFrame(OutboundFrame{FrameType: FrameError, Payload: ErrorFrame{
				Code: apperr.ErrInvalidParam.Code, Message: "malformed frame envelope",
			}})
			continue
		}
		if dispatch != nil {
			dispatch(ctx, c, f)
		}
	}
}

// writeLoop 是唯一的并发写者（gorilla 只允许一个）：数据帧、30s ping、
// token 到期关闭与停机退出都在此串行化。每次写前设 10s deadline、写后清除（N8）。
// 关闭请求（Close）也在此排队：先写完已在队列中的帧，再发关闭帧。
func (c *Conn) writeLoop(ctx context.Context) {
	ticker := time.NewTicker(pingInterval)
	defer ticker.Stop()

	var expiry <-chan time.Time
	if !c.exp.IsZero() {
		d := time.Until(c.exp)
		if d <= 0 {
			c.closeWith(closeTokenExpired, "token expired")
			return
		}
		timer := time.NewTimer(d)
		defer timer.Stop()
		expiry = timer.C
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-c.done:
			return
		case req := <-c.closeReq:
			c.drainSend()
			c.closeWith(req.code, req.reason)
			return
		case <-expiry:
			c.closeWith(closeTokenExpired, "token expired")
			return
		case <-ticker.C:
			if err := c.ws.WriteControl(websocket.PingMessage, nil, time.Now().Add(writeDeadline)); err != nil {
				c.closeWith(closeInternalErr, "write timeout")
				return
			}
		case raw := <-c.send:
			if err := c.writeData(raw); err != nil {
				c.closeWith(closeInternalErr, "write timeout")
				return
			}
		}
	}
}

// drainSend 把写队列中已有的帧写完（非阻塞取空）；写失败即停，由调用方关闭连接。
func (c *Conn) drainSend() {
	for {
		select {
		case raw := <-c.send:
			if err := c.writeData(raw); err != nil {
				return
			}
		default:
			return
		}
	}
}

func (c *Conn) writeData(raw []byte) error {
	_ = c.ws.SetWriteDeadline(time.Now().Add(writeDeadline))
	err := c.ws.WriteMessage(websocket.TextMessage, raw)
	_ = c.ws.SetWriteDeadline(time.Time{}) // 写后清除，不留常驻 deadline
	return err
}
