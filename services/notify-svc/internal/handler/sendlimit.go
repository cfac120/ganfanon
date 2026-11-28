package handler

import (
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/time/rate"

	"github.com/cfac120/ganfanon/services/notify-svc/internal/model"
)

// send_message 上行限流（进程内、按 user_id）。/ws/chat 经 Ingress 直连不经 gateway，网关的
// IP / 角色令牌桶（GW3）覆盖不到 WS 帧；不设限时任一已认证用户可按服务端处理速度持续写库
// （每条消息 4 次 Mongo 往返、每帧 ≤64KB、保留 180 天）并向对端刷屏。
// 超限回 error 帧（code=42900），不断连（N44：error 帧的 code 取 Err* 码值）。
// 不落 Redis：GC17 附表 A 未给 notify-svc 登记限流 key；多副本下为「每实例一份」，实际阈值随副本数放大。
// 取值待登记（N30 / N10），登记前以本处常量为准；突发容量按 N10 的单用户连接上限取值——
// 同一用户最多 20 个标签页（FW19），重连风暴下每页各补发 1 条待发消息即 20 帧，
// 容量低于它会误伤正常的多标签用户（TestMust_ConversationConcurrentCreate 曾因此失败）。
const (
	sendMessagesPerSecond  = 5 // 聊天是人手节奏，选品清单是一帧一条
	sendBurst              = model.PerPageUserConns
	sendLimitSweepInterval = time.Minute      // 惰性清理的间隔
	sendLimitIdleTTL       = 10 * time.Minute // 用户多久没有发帧即回收其令牌桶
)

// sendLimitEntry 是一个用户的令牌桶；seen 是最近一次发帧时刻，供惰性清理。
type sendLimitEntry struct {
	lim  *rate.Limiter
	seen atomic.Int64
}

// sendLimiter 按 user_id 维护令牌桶；条目在发帧时惰性清理（不另起协程）。
type sendLimiter struct {
	entries   sync.Map // user_id -> *sendLimitEntry
	now       func() time.Time
	lastSweep atomic.Int64
}

func newSendLimiter(now func() time.Time) *sendLimiter {
	return &sendLimiter{now: now}
}

// allow 报告该用户此刻能否再发一帧。
func (l *sendLimiter) allow(userID string) bool {
	now := l.now()
	v, ok := l.entries.Load(userID)
	if !ok {
		// 先 Load 再 LoadOrStore：热路径不为已有用户重复构造令牌桶。
		v, _ = l.entries.LoadOrStore(userID, &sendLimitEntry{lim: rate.NewLimiter(sendMessagesPerSecond, sendBurst)})
	}
	e := v.(*sendLimitEntry)
	e.seen.Store(now.UnixNano())
	l.sweep(now)
	return e.lim.AllowN(now, 1)
}

// sweep 每隔 sendLimitSweepInterval 清理一次长期不发帧的用户（单飞：同一时刻只有一个调用方执行）。
func (l *sendLimiter) sweep(now time.Time) {
	last := l.lastSweep.Load()
	if now.Sub(time.Unix(0, last)) < sendLimitSweepInterval {
		return
	}
	if !l.lastSweep.CompareAndSwap(last, now.UnixNano()) {
		return
	}
	l.entries.Range(func(k, v any) bool {
		if now.Sub(time.Unix(0, v.(*sendLimitEntry).seen.Load())) > sendLimitIdleTTL {
			l.entries.Delete(k)
		}
		return true
	})
}
