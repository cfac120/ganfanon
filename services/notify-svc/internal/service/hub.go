package service

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"go.uber.org/zap"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/model"
)

// broadcastChannel 是 WS 多副本路由的全局频道（GC17 附表 A 为唯一源，N4）。
// 无持久化——故客户端必须实现 N24 ② 活连接跳号自愈。
const broadcastChannel = "notify:ws:broadcast"

// 重订退避（N4 底板自愈）：订阅通道关闭或订阅失败即退避重订，直至 ctx 结束。
const (
	resubscribeBaseBackoff = time.Second
	resubscribeMaxBackoff  = 30 * time.Second
	publishTimeout         = 2 * time.Second
)

// pubsub 是 Redis 底板的窄接口（*store.RedisStore 天然满足，测试可注入假底板）。
type pubsub interface {
	Publish(ctx context.Context, channel, payload string) error
	Subscribe(ctx context.Context, channel string) (<-chan string, func(), error)
}

// broadcast 是频道上的消息信封（消费侧）；origin 用于跳过自己发布的广播（不重复推送）。
type broadcast struct {
	Origin string        `json:"origin"`
	IDs    []string      `json:"ids"`
	Frame  OutboundFrame `json:"frame"`
}

// broadcastEnvelope 是发布侧的信封：Frame 直接内嵌已序列化的帧——与本地投递复用同一份线上字节，
// 不为发布再序列化一遍 payload。
type broadcastEnvelope struct {
	Origin string          `json:"origin"`
	IDs    []string        `json:"ids"`
	Frame  json.RawMessage `json:"frame"`
}

// UnmarshalJSON 恢复 chat_message 的具体 payload 类型，供跨副本补投闸门识别。
func (b *broadcast) UnmarshalJSON(data []byte) error {
	var wire struct {
		Origin string   `json:"origin"`
		IDs    []string `json:"ids"`
		Frame  struct {
			FrameType string          `json:"frame_type"`
			Payload   json.RawMessage `json:"payload"`
		} `json:"frame"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	b.Origin, b.IDs = wire.Origin, wire.IDs
	b.Frame.FrameType = wire.Frame.FrameType
	if wire.Frame.FrameType == FrameChatMessage {
		var message OutboundMessage
		if err := json.Unmarshal(wire.Frame.Payload, &message); err != nil {
			return err
		}
		b.Frame.Payload = message
		return nil
	}
	return json.Unmarshal(wire.Frame.Payload, &b.Frame.Payload)
}

// Hub 是进程内连接表 + Redis Pub/Sub 底板（N4 / N10 / N11）。
// 多副本部署时客户与销售可能连接不同实例：每实例订阅全局频道，
// 收到消息后只向本地连接表命中的用户推送。
type Hub struct {
	mu     sync.Mutex
	conns  map[string]map[*Conn]struct{}
	total  int
	max    int
	origin string
	ps     pubsub
	sleep  func(time.Duration)
	subOn  bool

	// pendingReserved 是本实例全部连接补投缓存已占用的字节数（见 hubPendingBudget）。
	pendingReserved atomic.Int64
}

// NewHub 构造连接表。max 为实例上限（WS_MAX_CONNECTIONS）；origin 为实例标识
// （cmd 用 uuid.NewString()）；ps 为 nil 时退化为单实例（不发布、不订阅）。
func NewHub(ps pubsub, max int, origin string) *Hub {
	return &Hub{
		conns: make(map[string]map[*Conn]struct{}),
		max:   max, origin: origin, ps: ps, sleep: defaultSleep,
	}
}

// tryReservePending 为一条连接的补投缓存占用 n 字节的实例级预算；超出返回 false（不占用）。
func (h *Hub) tryReservePending(n int) bool {
	if h == nil {
		return true
	}
	if h.pendingReserved.Add(int64(n)) > hubPendingBudget {
		h.pendingReserved.Add(-int64(n))
		return false
	}
	return true
}

// releasePending 归还补投缓存占用的实例级预算。
func (h *Hub) releasePending(n int) {
	if h != nil {
		h.pendingReserved.Add(-int64(n))
	}
}

// Admit 是升级前的上限判定（N10 顺序：先单用户 429、再实例 503）。
// **只判不占位**——占位在升级成功后的 Register，避免握手失败留下幽灵配额。
func (h *Hub) Admit(userID string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.admitLocked(userID)
}

func (h *Hub) admitLocked(userID string) error {
	if len(h.conns[userID]) >= model.PerPageUserConns {
		return apperr.ErrRateLimitExceeded
	}
	if h.total >= h.max {
		return apperr.ErrServiceUnavailable
	}
	return nil
}

// Register 在升级后登记连接，执行与 Admit 相同的判定；
// 与 Admit 之间的竞态下失败 → 调用方关闭该连接（close 1013）。
func (h *Hub) Register(c *Conn) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.admitLocked(c.userID); err != nil {
		return err
	}
	set, ok := h.conns[c.userID]
	if !ok {
		set = make(map[*Conn]struct{})
		h.conns[c.userID] = set
	}
	set[c] = struct{}{}
	h.total++
	return nil
}

// Unregister 摘除连接并释放配额（幂等：重复摘除不得把计数减成负数）。
func (h *Hub) Unregister(c *Conn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	set, ok := h.conns[c.userID]
	if !ok {
		return
	}
	if _, held := set[c]; !held {
		return
	}
	delete(set, c)
	h.total--
	if len(set) == 0 {
		delete(h.conns, c.userID)
	}
}

// Push 先向本地命中连接投递，再发布到全局频道（N4）。
// 帧只序列化一次：本地投递与广播信封复用同一份线上字节。
// Redis 失败仅由调用方 WARN——消息已先落库（N31），广播丢失由 N24 ② 跳号自愈兜底。
func (h *Hub) Push(ids []string, frame OutboundFrame) error {
	raw, err := json.Marshal(frame)
	if err != nil {
		return fmt.Errorf("ws: marshal frame: %w", err)
	}
	h.deliverRaw(ids, raw, frameMetaOf(frame))
	if h.ps == nil {
		return nil
	}
	env, err := json.Marshal(broadcastEnvelope{Origin: h.origin, IDs: ids, Frame: raw})
	if err != nil {
		return fmt.Errorf("ws: marshal broadcast: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), publishTimeout)
	defer cancel()
	return h.ps.Publish(ctx, broadcastChannel, string(env))
}

// deliverLocal 只向本地连接表命中的用户推送；**锁内不做网络 IO**——
// 先在锁内取快照，出锁后再逐个投递。同一帧只序列化一次，各连接复用。
func (h *Hub) deliverLocal(ids []string, frame OutboundFrame) {
	raw, err := json.Marshal(frame)
	if err != nil {
		logger.L().Warn("ws: frame marshal failed", zap.String("frame_type", frame.FrameType), zap.Error(err))
		return
	}
	h.deliverRaw(ids, raw, frameMetaOf(frame))
}

// deliverRaw 向本地命中连接投递已序列化的帧。对端停止读取的连接最多让调用方等待
// sendStallTimeout（见 Conn.sendRaw），不会拖住唯一订阅协程。
func (h *Hub) deliverRaw(ids []string, raw []byte, m frameMeta) {
	h.mu.Lock()
	targets := make([]*Conn, 0, len(ids))
	for _, id := range ids {
		for c := range h.conns[id] {
			targets = append(targets, c)
		}
	}
	h.mu.Unlock()
	for _, c := range targets {
		c.enqueueRaw(raw, m)
	}
}

// Run 订阅全局频道并转发远端广播；**订阅通道关闭即退避重订直至 ctx 结束**（N4）。
// 重订间隙丢失的广播由客户端跳号自愈兜底（Pub/Sub 无持久化）。
func (h *Hub) Run(ctx context.Context) {
	if h.ps == nil {
		return
	}
	backoff := resubscribeBaseBackoff
	for ctx.Err() == nil {
		ch, cancel, err := h.ps.Subscribe(ctx, broadcastChannel)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			logger.LFromContext(ctx).Warn("ws: subscribe broadcast channel failed",
				zap.String("channel", broadcastChannel), zap.Error(err))
			h.sleep(backoff)
			backoff = min(backoff*2, resubscribeMaxBackoff)
			continue
		}
		h.setSubscribed(true)
		backoff = resubscribeBaseBackoff
		h.consume(ctx, ch)
		cancel()
		h.setSubscribed(false)
		if ctx.Err() != nil {
			return
		}
		logger.LFromContext(ctx).Warn("ws: broadcast subscription closed, resubscribing",
			zap.String("channel", broadcastChannel))
		h.sleep(backoff)
		backoff = min(backoff*2, resubscribeMaxBackoff)
	}
}

func (h *Hub) setSubscribed(v bool) {
	h.mu.Lock()
	h.subOn = v
	h.mu.Unlock()
}

func (h *Hub) subscribed() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.subOn
}

func (h *Hub) consume(ctx context.Context, ch <-chan string) {
	for {
		select {
		case <-ctx.Done():
			return
		case raw, ok := <-ch:
			if !ok {
				return
			}
			var b broadcast
			if err := json.Unmarshal([]byte(raw), &b); err != nil {
				logger.LFromContext(ctx).Warn("ws: broadcast payload not parseable",
					zap.String("error_kind", "json_parse"))
				continue
			}
			if b.Origin == h.origin {
				continue // 自己发布的已在 Push 时本地投递，不重复推送
			}
			h.deliverLocal(b.IDs, b.Frame)
		}
	}
}

// CloseAll 向全部本地连接发关闭帧（GC53 ⑤，生产实参 1001 "going away"）并等待全部完成。
// 逐连接并发执行：每条连接写关闭帧受 writeDeadline 约束，并发后整体仍是这一个时限——
// 串行时 N 条无响应的连接要 N×writeDeadline，硬超时分支的再次调用还会阻塞在仍在执行的
// closeOnce.Do 上，「强制收尾」路径自身被卡住。
func (h *Hub) CloseAll(code int, reason string) {
	h.mu.Lock()
	targets := make([]*Conn, 0, h.total)
	for _, set := range h.conns {
		for c := range set {
			targets = append(targets, c)
		}
	}
	h.mu.Unlock()
	var wg sync.WaitGroup
	for _, c := range targets {
		wg.Go(func() { c.closeWith(code, reason) })
	}
	wg.Wait()
}
