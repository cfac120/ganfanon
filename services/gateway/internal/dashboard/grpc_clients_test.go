package dashboard

import (
	"context"
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/grpcx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/credentials/insecure"
)

// allStatsTargets 五个下游的合法目标；地址为 IP 字面量，grpc.NewClient 惰性建连、
// 本组件测试因此不会发起任何真实或 bufconn 连接。
func allStatsTargets() map[StatsService]string {
	return map[StatsService]string{
		StatsOrder:    "127.0.0.1:8083",
		StatsUser:     "127.0.0.1:8081",
		StatsProduct:  "127.0.0.1:8082",
		StatsPayment:  "127.0.0.1:8085",
		StatsSourcing: "127.0.0.1:8084",
	}
}

// dialRecord 记录一次下游 dial 的服务名、地址、标准链参数与额外选项。
type dialRecord struct {
	svc   StatsService
	addr  string
	opt   grpcx.ClientChainOpt
	extra []grpc.DialOption
}

// recordingDial 替换包内 dial 接缝：记录装配参数并返回真实的惰性 ClientConn，
// 使「独立 CB / 独立长连接 / 部分失败清理」可在不启 server 的前提下断言。
// failOn 非空时，对该服务返回构造错误。
func recordingDial(t *testing.T, failOn StatsService) *[]dialRecord {
	t.Helper()
	var mu sync.Mutex
	records := make([]dialRecord, 0, 5)
	orig := dialStatsConn
	dialStatsConn = func(svc StatsService, addr string, opt grpcx.ClientChainOpt, extra ...grpc.DialOption) (*grpc.ClientConn, error) {
		mu.Lock()
		records = append(records, dialRecord{svc: svc, addr: addr, opt: opt, extra: extra})
		mu.Unlock()
		if svc == failOn {
			return nil, errors.New("dial failed: " + string(svc))
		}
		return grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	}
	t.Cleanup(func() { dialStatsConn = orig })
	return &records
}

func TestStatsClients_Construction(t *testing.T) {
	for _, missing := range []StatsService{StatsOrder, StatsUser, StatsProduct, StatsPayment, StatsSourcing} {
		t.Run("缺 "+string(missing), func(t *testing.T) {
			recordingDial(t, "")
			targets := allStatsTargets()
			delete(targets, missing)
			c, err := NewStatsClients(targets)
			require.Error(t, err)
			assert.Nil(t, c)
			assert.Contains(t, err.Error(), string(missing))
		})
	}

	t.Run("五键齐备", func(t *testing.T) {
		records := recordingDial(t, "")
		c, err := NewStatsClients(allStatsTargets())
		require.NoError(t, err)
		require.NotNil(t, c)
		t.Cleanup(func() { _ = c.Close() })

		assert.NotNil(t, c.Order)
		assert.NotNil(t, c.User)
		assert.NotNil(t, c.Product)
		assert.NotNil(t, c.Payment)
		assert.NotNil(t, c.Sourcing)

		require.Len(t, *records, 5, "恰五条下游 dial")
		require.Len(t, c.conns, 5, "恰五条独立长连接")
		seen := make(map[*grpc.ClientConn]struct{}, 5)
		for _, conn := range c.conns {
			require.NotNil(t, conn)
			_, dup := seen[conn]
			assert.False(t, dup, "五个下游不得共享同一条 ClientConn")
			seen[conn] = struct{}{}
		}
	})

	t.Run("未知键拒绝", func(t *testing.T) {
		recordingDial(t, "")
		targets := allStatsTargets()
		targets[StatsService("ca-svc")] = "127.0.0.1:8086"
		c, err := NewStatsClients(targets)
		require.Error(t, err)
		assert.Nil(t, c)
	})

	t.Run("空目标拒绝", func(t *testing.T) {
		recordingDial(t, "")
		targets := allStatsTargets()
		targets[StatsPayment] = ""
		c, err := NewStatsClients(targets)
		require.Error(t, err)
		assert.Nil(t, c)
	})
}

// TestStatsClients_ChainOptions 逐下游核对 G14 标准链参数与熔断器独立性：
// 五个下游各一个独立 CB 实例（§一弹性汇总表：gateway→5 个 Get*Stats 为三处独立实例之一）。
func TestStatsClients_ChainOptions(t *testing.T) {
	records := recordingDial(t, "")
	c, err := NewStatsClients(allStatsTargets())
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })

	breakers := make(map[*grpcx.CircuitBreaker]struct{}, 5)
	bySvc := make(map[StatsService]dialRecord, 5)
	for _, r := range *records {
		bySvc[r.svc] = r
	}
	for svc, addr := range allStatsTargets() {
		r, ok := bySvc[svc]
		require.True(t, ok, "下游 %s 未被 dial", svc)
		assert.Equal(t, addr, r.addr)
		assert.Equal(t, "gateway", r.opt.CallerService)
		assert.Equal(t, string(svc), r.opt.Downstream)
		assert.Equal(t, 3*time.Second, r.opt.Timeout)
		assert.Equal(t, 2, r.opt.MaxRetries)
		require.NotNil(t, r.opt.Breaker, "下游 %s 必须启用独立熔断器", svc)
		_, dup := breakers[r.opt.Breaker]
		assert.False(t, dup, "下游 %s 复用了其他下游的熔断器实例", svc)
		breakers[r.opt.Breaker] = struct{}{}
	}
	assert.Len(t, breakers, 5)
}

// TestStatsClients_ExtraDialOptsForwarded extraDialOpts 是组件 10 注入 bufconn
// context dialer 的唯一通道，必须原样转给每条下游连接。
func TestStatsClients_ExtraDialOptsForwarded(t *testing.T) {
	records := recordingDial(t, "")
	extra := grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) {
		return nil, errors.New("unused")
	})
	c, err := NewStatsClients(allStatsTargets(), extra)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	for _, r := range *records {
		assert.Len(t, r.extra, 1, "下游 %s 未收到 extraDialOpts", r.svc)
	}
}

func TestStatsClients_CloseIdempotent(t *testing.T) {
	recordingDial(t, "")
	c, err := NewStatsClients(allStatsTargets())
	require.NoError(t, err)

	require.NoError(t, c.Close())
	for _, conn := range c.conns {
		assert.Equal(t, connectivity.Shutdown, conn.GetState())
	}
	require.NoError(t, c.Close(), "重复 Close 必须幂等")
	require.NoError(t, c.Close())
}

func TestStatsClients_PartialFailureCleanup(t *testing.T) {
	records := recordingDial(t, StatsSourcing)
	c, err := NewStatsClients(allStatsTargets())
	require.Error(t, err)
	assert.Nil(t, c)
	assert.Contains(t, err.Error(), string(StatsSourcing))

	require.Len(t, *records, 5, "按固定顺序 dial 到第五个才失败")
	// 前四条已打开的连接必须全部关闭，不得泄漏。
	for _, r := range (*records)[:4] {
		assert.NotEqual(t, StatsSourcing, r.svc)
	}
	assert.Equal(t, StatsSourcing, (*records)[4].svc)
}

// TestStatsClients_PartialFailureClosesConns 用真实连接观测清理结果：
// 第五个下游构造失败时，前四条 ClientConn 均进入 Shutdown。
func TestStatsClients_PartialFailureClosesConns(t *testing.T) {
	var mu sync.Mutex
	opened := make([]*grpc.ClientConn, 0, 4)
	orig := dialStatsConn
	dialStatsConn = func(svc StatsService, addr string, _ grpcx.ClientChainOpt, _ ...grpc.DialOption) (*grpc.ClientConn, error) {
		if svc == StatsSourcing {
			return nil, errors.New("dial failed")
		}
		conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
		if err != nil {
			return nil, err
		}
		mu.Lock()
		opened = append(opened, conn)
		mu.Unlock()
		return conn, nil
	}
	t.Cleanup(func() { dialStatsConn = orig })

	_, err := NewStatsClients(allStatsTargets())
	require.Error(t, err)
	mu.Lock()
	defer mu.Unlock()
	require.Len(t, opened, 4)
	for _, conn := range opened {
		assert.Equal(t, connectivity.Shutdown, conn.GetState(), "部分构造失败后已打开连接未关闭")
	}
}
