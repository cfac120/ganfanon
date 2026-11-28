package service

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gorilla/websocket"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/model"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/store"
)

// fakeWS 是 wsConn 替身：记录写出的帧与控制帧，可注入写错误，
// 并按 SetReadDeadline 真实到点返回超时（synctest 假时钟驱动）。
// bubble 内不能用真实网络，故一律用本替身。
type fakeWS struct {
	mu        sync.Mutex
	written   [][]byte
	controls  []controlCall
	events    []string // 数据帧与控制帧的统一先后序："data" / "ctrl:<code>" / "close"
	closed    bool
	writeErr  error
	readCh    chan readResult
	limit     int64
	readDL    time.Time
	writeDL   time.Time
	pongFn    func(string) error
	pingFn    func(string) error
	writeHook func() // 每次写数据帧前调用（锁外，可阻塞）：模拟对端停止读取
	ctrlHook  func() // 每次写控制帧前调用（锁外，可阻塞）：模拟关闭帧写入卡住
}

type controlCall struct {
	code    int
	payload []byte
}

type readResult struct {
	mt  int
	buf []byte
	err error
}

// fakeTimeout 是 net.Error 形态的超时（读 / 写超时分类据此判定）。
type fakeTimeout struct{ what string }

func (e *fakeTimeout) Error() string   { return e.what + " timeout" }
func (e *fakeTimeout) Timeout() bool   { return true }
func (e *fakeTimeout) Temporary() bool { return true }

func newFakeWS() *fakeWS { return &fakeWS{readCh: make(chan readResult, 16)} }

func (f *fakeWS) SetReadLimit(n int64) { f.mu.Lock(); f.limit = n; f.mu.Unlock() }
func (f *fakeWS) SetReadDeadline(t time.Time) error {
	f.mu.Lock()
	f.readDL = t
	f.mu.Unlock()
	return nil
}
func (f *fakeWS) SetPongHandler(fn func(string) error) {
	f.mu.Lock()
	f.pongFn = fn
	f.mu.Unlock()
}
func (f *fakeWS) SetPingHandler(fn func(string) error) {
	f.mu.Lock()
	f.pingFn = fn
	f.mu.Unlock()
}
func (f *fakeWS) ReadMessage() (int, []byte, error) {
	// 真实 net.Conn 的 SetReadDeadline 对**在飞**的读也生效（pong handler 续期即靠此），
	// 故到点后须重读 deadline 再判：被续期则继续等，真到点才返回超时。
	for {
		f.mu.Lock()
		dl := f.readDL
		f.mu.Unlock()
		var timeout <-chan time.Time
		var timer *time.Timer
		if !dl.IsZero() {
			d := time.Until(dl)
			if d <= 0 {
				return 0, nil, &fakeTimeout{"read"}
			}
			timer = time.NewTimer(d)
			timeout = timer.C
		}
		select {
		case r, ok := <-f.readCh:
			if timer != nil {
				timer.Stop()
			}
			if !ok {
				return 0, nil, net.ErrClosed
			}
			return r.mt, r.buf, r.err
		case <-timeout:
			timer.Stop()
		}
	}
}

func (f *fakeWS) SetWriteDeadline(t time.Time) error {
	f.mu.Lock()
	f.writeDL = t
	f.mu.Unlock()
	return nil
}

// setHooks 原子替换写数据帧 / 控制帧前的钩子；hook 取当前钩子（均不持锁调用钩子本身）。
func (f *fakeWS) setHooks(write, ctrl func()) {
	f.mu.Lock()
	f.writeHook, f.ctrlHook = write, ctrl
	f.mu.Unlock()
}

func (f *fakeWS) hook(which *func()) func() {
	f.mu.Lock()
	h := *which
	f.mu.Unlock()
	return h
}

// events 返回数据帧与控制帧的统一先后序。
func (f *fakeWS) eventLog() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.events...)
}

func (f *fakeWS) WriteMessage(_ int, b []byte) error {
	if hook := f.hook(&f.writeHook); hook != nil {
		hook()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.writeErr != nil {
		return f.writeErr
	}
	f.written = append(f.written, append([]byte(nil), b...))
	f.events = append(f.events, "data")
	return nil
}
func (f *fakeWS) WriteControl(messageType int, b []byte, _ time.Time) error {
	if hook := f.hook(&f.ctrlHook); hook != nil {
		hook()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	// 与 gorilla 同口径校验消息类型：只接受 Ping / Pong / Close。
	// 缺此校验时「把关闭码当消息类型传」的实现缺陷会在单测里假绿（曾漏检）。
	switch messageType {
	case websocket.PingMessage, websocket.PongMessage:
		f.controls = append(f.controls, controlCall{messageType, append([]byte(nil), b...)})
	case websocket.CloseMessage:
		code := 0
		if len(b) >= 2 {
			code = int(binary.BigEndian.Uint16(b[:2]))
		}
		f.controls = append(f.controls, controlCall{code, append([]byte(nil), b...)})
		f.events = append(f.events, fmt.Sprintf("ctrl:%d", code))
	default:
		return errors.New("websocket: bad write message type")
	}
	return f.writeErr
}
func (f *fakeWS) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, "close")
	if !f.closed {
		f.closed = true
		close(f.readCh)
	}
	return nil
}

func (f *fakeWS) frames() []OutboundFrame {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]OutboundFrame, 0, len(f.written))
	for _, raw := range f.written {
		var fr OutboundFrame
		if err := json.Unmarshal(raw, &fr); err == nil {
			out = append(out, fr)
		}
	}
	return out
}

func (f *fakeWS) controlCodes() []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]int, 0, len(f.controls))
	for _, c := range f.controls {
		out = append(out, c.code)
	}
	return out
}

func (f *fakeWS) readLimit() int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.limit
}

// newTestConn 造一个已登记到 Hub 的连接（不启动 I/O 循环）。
func newTestConn(h *Hub, userID string) (*Conn, *fakeWS) {
	ws := newFakeWS()
	c := NewConn(ws, ConnIdentity{UserID: userID, Role: "sales", Exp: time.Now().Add(time.Hour)}, h)
	_ = h.Register(c)
	return c, ws
}

// pump 是写循环的测试替身：组件④步9 才实现 Conn.writeLoop，本步只验 Hub 的路由与
// 上限判定，故把 send 队列泵到假连接上（不引入真实网络）。
func pump(t *testing.T, c *Conn, ws *fakeWS) {
	t.Helper()
	stop := make(chan struct{})
	go func() {
		for {
			select {
			case raw := <-c.send:
				_ = ws.WriteMessage(1, raw)
			case <-c.done:
				return
			case <-stop:
				return
			}
		}
	}()
	t.Cleanup(func() { close(stop) })
}

// TestHub — N10：连接上限判定顺序（先单用户 429、再实例 503），Admit 只判不占位。
func TestHub(t *testing.T) {
	testutil.ObserverLogger(t)

	t.Run("per_user_limit_429_before_instance_503", func(t *testing.T) {
		h := NewHub(nil, 1000, "a")
		for range model.PerPageUserConns {
			require.NoError(t, h.Admit("u1"))
			_, _ = newTestConn(h, "u1")
		}
		err := h.Admit("u1")
		require.ErrorIs(t, err, apperr.ErrRateLimitExceeded, "第 21 个同用户连接 → 429")
		// 其他用户仍可进（单账号不得占满实例配额）
		require.NoError(t, h.Admit("u2"))
	})

	t.Run("instance_limit_503", func(t *testing.T) {
		h := NewHub(nil, 2, "a")
		_, _ = newTestConn(h, "u1")
		_, _ = newTestConn(h, "u2")
		require.ErrorIs(t, h.Admit("u3"), apperr.ErrServiceUnavailable)
	})

	t.Run("zero_max_rejects_all", func(t *testing.T) {
		h := NewHub(nil, 0, "test")
		require.ErrorIs(t, h.Admit("u1"), apperr.ErrServiceUnavailable)
	})

	t.Run("admit_does_not_reserve", func(t *testing.T) {
		h := NewHub(nil, 1, "a")
		require.NoError(t, h.Admit("u1"))
		require.NoError(t, h.Admit("u1"), "Admit 只判不占位")
		_, _ = newTestConn(h, "u1")
		require.ErrorIs(t, h.Admit("u2"), apperr.ErrServiceUnavailable)
	})

	t.Run("register_race_closes_connection", func(t *testing.T) {
		h := NewHub(nil, 1, "a")
		require.NoError(t, h.Admit("u1"))
		require.NoError(t, h.Admit("u2"))
		_, _ = newTestConn(h, "u1")
		ws := newFakeWS()
		c := NewConn(ws, ConnIdentity{UserID: "u2"}, h)
		err := h.Register(c)
		require.ErrorIs(t, err, apperr.ErrServiceUnavailable, "升级后同一判定")
	})

	t.Run("unregister_frees_capacity", func(t *testing.T) {
		h := NewHub(nil, 1, "a")
		c, _ := newTestConn(h, "u1")
		require.ErrorIs(t, h.Admit("u2"), apperr.ErrServiceUnavailable)
		h.Unregister(c)
		require.NoError(t, h.Admit("u2"))
		h.Unregister(c) // 幂等
		require.NoError(t, h.Admit("u3"))
	})
}

// TestHub_MultiInstance — N4：两个 Hub 经同一 Redis 底板互推；origin==self 不重复推送。
func TestHub_MultiInstance(t *testing.T) {
	testutil.ObserverLogger(t)
	mr := miniredis.RunT(t)
	newRedis := func() *store.RedisStore {
		rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
		t.Cleanup(func() { _ = rdb.Close() })
		return store.NewRedis(rdb)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	h1 := NewHub(newRedis(), 100, "inst-1")
	h2 := NewHub(newRedis(), 100, "inst-2")
	go h1.Run(ctx)
	go h2.Run(ctx)

	c1, ws1 := newTestConn(h1, "u1")
	c2, ws2 := newTestConn(h2, "u1")
	cOther, wsOther := newTestConn(h2, "u2")
	pump(t, c1, ws1)
	pump(t, c2, ws2)
	pump(t, cOther, wsOther)

	// 等两侧订阅就绪（真实 Redis I/O，不能进 synctest bubble）。
	require.Eventually(t, func() bool {
		return h1.subscribed() && h2.subscribed()
	}, 3*time.Second, 10*time.Millisecond)

	frame := OutboundFrame{FrameType: FrameChatMessage, Payload: OutboundMessage{
		ConversationID: testConvID, Seq: 1, Kind: model.KindText, Payload: "hi", SenderID: "u2",
	}}
	require.NoError(t, h1.Push([]string{"u1"}, frame))

	require.Eventually(t, func() bool { return len(ws2.frames()) == 1 }, 3*time.Second, 10*time.Millisecond)
	require.Len(t, ws1.frames(), 1, "本地连接也须收到")
	require.Empty(t, wsOther.frames(), "非目标用户零帧")

	// origin==self：h1 自己发布的广播回到 h1 时不得重复推送。
	// 再发一条只命中 h2 的帧并等其到达——同一频道按序投递，故此刻 h1 必已处理完
	// 第一条自发布广播（若未跳过 origin，ws1 会收到第二帧）。不用 sleep 型等待。
	require.NoError(t, h1.Push([]string{"u2"}, OutboundFrame{
		FrameType: FrameUnreadCount, Payload: UnreadCountFrame{UnreadCount: 2},
	}))
	require.Eventually(t, func() bool { return len(wsOther.frames()) == 1 }, 3*time.Second, 10*time.Millisecond)
	require.Len(t, ws1.frames(), 1, "origin==self 不得重复推送")

	h1.CloseAll(1001, "going away")
	require.Eventually(t, func() bool {
		for _, code := range ws1.controlCodes() {
			if code == 1001 {
				return true
			}
		}
		return false
	}, 3*time.Second, 10*time.Millisecond)
}

func TestHub_MultiInstance_CatchupBuffersRemoteChat(t *testing.T) {
	testutil.ObserverLogger(t)
	ps := &fakePubSub{}
	sender := NewHub(ps, 100, "inst-1")
	receiver := NewHub(ps, 100, "inst-2")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go receiver.Run(ctx)
	require.Eventually(t, func() bool { return ps.count() >= 1 }, 3*time.Second, 10*time.Millisecond)

	conn, ws := newTestConn(receiver, "u1")
	pump(t, conn, ws)
	conn.BeginCatchup()
	require.NoError(t, sender.Push([]string{"u1"}, OutboundFrame{
		FrameType: FrameChatMessage,
		Payload: OutboundMessage{
			ConversationID: testConvID, Seq: 7, Kind: model.KindText, Payload: "remote", SenderID: "u2",
		},
	}))

	require.Eventually(t, func() bool {
		conn.mu.Lock()
		defer conn.mu.Unlock()
		return len(conn.pendingRealtime) == 1
	}, 3*time.Second, 10*time.Millisecond, "远端 chat_message 必须进入补投缓存")
	require.Empty(t, ws.frames(), "补投末批前不得下发远端实时帧")

	conn.SendCatchup(nil, false)
	require.Eventually(t, func() bool { return len(ws.frames()) == 2 }, 3*time.Second, 10*time.Millisecond)
	require.Equal(t, []uint64{7}, seqsOf(ws.frames()))
}

// fakePubSub 是可控制订阅通道关闭的假底板（synctest bubble 内用）。
type fakePubSub struct {
	mu        sync.Mutex
	subs      int
	channels  []chan string
	published []string
	subErr    error
}

func (f *fakePubSub) Publish(_ context.Context, _, payload string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.published = append(f.published, payload)
	for _, ch := range f.channels {
		select {
		case ch <- payload:
		default:
		}
	}
	return nil
}

func (f *fakePubSub) Subscribe(context.Context, string) (<-chan string, func(), error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.subs++
	if f.subErr != nil {
		return nil, nil, f.subErr
	}
	ch := make(chan string, 8)
	f.channels = append(f.channels, ch)
	return ch, func() {}, nil
}

func (f *fakePubSub) closeCurrent() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, ch := range f.channels {
		close(ch)
	}
	f.channels = nil
}

func (f *fakePubSub) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.subs
}

// TestHub_Resubscribe — N4 底板自愈：订阅通道关闭即退避重订直至 ctx 结束。
// synctest.Wait 只等「全部 goroutine durable blocked」，**不推进假时钟**——
// 故用 bubble 内的 time.Sleep 显式拨动假时钟越过退避（这不是真实等待）。
// bubble 函数返回前 Run 必须已退出，否则 synctest 判死锁。
func TestHub_Resubscribe(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		ps := &fakePubSub{}
		h := NewHub(ps, 10, "inst-1")
		ctx, cancel := context.WithCancel(context.Background())
		go h.Run(ctx)

		synctest.Wait()
		require.Equal(t, 1, ps.count(), "首次订阅")

		ps.closeCurrent()
		time.Sleep(resubscribeBaseBackoff)
		synctest.Wait()
		require.GreaterOrEqual(t, ps.count(), 2, "通道关闭后须重订")

		ps.closeCurrent()
		time.Sleep(resubscribeMaxBackoff)
		synctest.Wait()
		require.GreaterOrEqual(t, ps.count(), 3, "再次闪断仍须重订")

		cancel()
		time.Sleep(resubscribeMaxBackoff)
		synctest.Wait()
		n := ps.count()
		time.Sleep(10 * time.Second)
		synctest.Wait()
		require.Equal(t, n, ps.count(), "ctx 结束后不得继续重订")
	})
}

// TestHub_SubscribeErrorBackoff — 订阅失败也须退避重试，不得忙循环。
func TestHub_SubscribeErrorBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		ps := &fakePubSub{subErr: errBoom}
		h := NewHub(ps, 10, "inst-1")
		ctx, cancel := context.WithCancel(context.Background())
		go h.Run(ctx)

		synctest.Wait()
		first := ps.count()
		require.GreaterOrEqual(t, first, 1)
		time.Sleep(100 * time.Millisecond)
		synctest.Wait()
		require.Equal(t, first, ps.count(), "退避未到点不得重订（非忙循环）")

		cancel()
		time.Sleep(resubscribeMaxBackoff)
		synctest.Wait()
	})
}

// TestHub_PublishFailureOnlyWarns — N22 / H 表：Pub/Sub 失败仅 WARN，
// 本地投递已完成、消息已先落库，不影响可达性。
func TestHub_PublishFailureOnlyWarns(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	_ = obs
	ps := &fakePubSub{subErr: errBoom}
	h := NewHub(&failingPubSub{fakePubSub: ps}, 10, "inst-1")
	c, ws := newTestConn(h, "u1")
	pump(t, c, ws)
	err := h.Push([]string{"u1"}, OutboundFrame{FrameType: FrameUnreadCount, Payload: UnreadCountFrame{UnreadCount: 1}})
	require.Error(t, err, "Publish 失败上抛供调用方 WARN")
	require.Eventually(t, func() bool { return len(ws.frames()) == 1 }, 2*time.Second, 5*time.Millisecond,
		"本地投递不受 Publish 失败影响")
	// Hub 只上抛错误，WARN 由调用方（service 的 pushWS / HandleSend）落——
	// 此处断言错误可被调用方观测，而非 Hub 自己写日志。
	require.ErrorIs(t, err, errBoom)
	require.Empty(t, obs.All(), "Hub 层不自行落日志")
}

type failingPubSub struct{ *fakePubSub }

func (f *failingPubSub) Publish(context.Context, string, string) error { return errBoom }
