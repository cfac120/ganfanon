package service

import (
	"context"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	promtest "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zapcore"
	"google.golang.org/grpc/codes"

	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/client"
)

// fakeRoleCache 是 roleCache 替身，记录读写并支持故障注入。
type fakeRoleCache struct {
	stored     map[string][]string
	getErr     error
	setErr     error
	getCalls   int
	setCalls   int
	lastKey    string
	lastRegion uint32
}

func (c *fakeRoleCache) GetRoleMembers(_ context.Context, role string, region uint32) ([]string, bool, error) {
	c.getCalls++
	c.lastKey, c.lastRegion = role, region
	if c.getErr != nil {
		return nil, false, c.getErr
	}
	ids, ok := c.stored[role]
	return ids, ok, nil
}

func (c *fakeRoleCache) SetRoleMembers(_ context.Context, role string, region uint32, ids []string) error {
	c.setCalls++
	c.lastKey, c.lastRegion = role, region
	if c.setErr != nil {
		return c.setErr
	}
	if c.stored == nil {
		c.stored = map[string][]string{}
	}
	c.stored[role] = ids
	return nil
}

func newRoleSvc(t *testing.T, dir UserDirectory, cache roleCache) (*service, *Metrics) {
	t.Helper()
	reg := prometheus.NewRegistry()
	m := NewMetrics(reg)
	svc := New(Deps{
		Store: &fakeStore{}, Dir: dir, Mailer: &fakeMailer{}, Pusher: &fakePusher{},
		Metrics: m, Now: time.Now, RoleCache: cache,
	})
	return svc.(*service), m
}

// TestResolveRoles — N21：缓存命中不调 gRPC；未命中调且非空写缓存、空不写且 WARN；
// region_id 固定 0（不得从其他事件字段推导区域）。
func TestResolveRoles(t *testing.T) {
	t.Run("cache_hit_skips_grpc", func(t *testing.T) {
		testutil.ObserverLogger(t)
		dir := &fakeDir{}
		cache := &fakeRoleCache{stored: map[string][]string{"senior_admin": {"sa1", "sa2"}}}
		s, _ := newRoleSvc(t, dir, cache)
		got, err := s.resolveRoles(context.Background(), []string{"senior_admin"}, "src-1", "ev-1")
		require.NoError(t, err)
		require.Equal(t, []string{"sa1", "sa2"}, got)
		require.Zero(t, dir.roleCalls, "缓存命中不得打 gRPC")
		require.Equal(t, "senior_admin", cache.lastKey)
		require.Equal(t, uint32(0), cache.lastRegion, "键第三段恒 0")
	})

	t.Run("miss_calls_grpc_and_caches_nonempty", func(t *testing.T) {
		testutil.ObserverLogger(t)
		dir := &fakeDir{roleFn: func(_ context.Context, role string, region uint32) ([]string, error) {
			require.Equal(t, uint32(0), region, "固定传 0")
			return []string{"sa1"}, nil
		}}
		cache := &fakeRoleCache{}
		s, _ := newRoleSvc(t, dir, cache)
		got, err := s.resolveRoles(context.Background(), []string{"senior_admin"}, "src-1", "ev-1")
		require.NoError(t, err)
		require.Equal(t, []string{"sa1"}, got)
		require.Equal(t, 1, dir.roleCalls)
		require.Equal(t, 1, cache.setCalls, "非空成功结果须写缓存")
	})

	t.Run("empty_result_not_cached_and_warns", func(t *testing.T) {
		obs := testutil.ObserverLogger(t)
		dir := &fakeDir{roleFn: func(context.Context, string, uint32) ([]string, error) { return nil, nil }}
		cache := &fakeRoleCache{}
		s, _ := newRoleSvc(t, dir, cache)
		got, err := s.resolveRoles(context.Background(), []string{"senior_admin"}, "src-1", "ev-1")
		require.NoError(t, err, "解析为空只 WARN 不报错")
		require.Empty(t, got)
		require.Zero(t, cache.setCalls, "空结果不得缓存")
		require.NotEmpty(t, obs.FilterLevelExact(zapcore.WarnLevel).All())
	})

	t.Run("cache_read_failure_falls_back_to_grpc", func(t *testing.T) {
		testutil.ObserverLogger(t)
		dir := &fakeDir{roleFn: func(context.Context, string, uint32) ([]string, error) { return []string{"sa1"}, nil }}
		cache := &fakeRoleCache{getErr: errBoom}
		s, _ := newRoleSvc(t, dir, cache)
		got, err := s.resolveRoles(context.Background(), []string{"senior_admin"}, "src-1", "ev-1")
		require.NoError(t, err, "Redis 故障不得使事件失败")
		require.Equal(t, []string{"sa1"}, got)
		require.Equal(t, 1, dir.roleCalls)
	})

	t.Run("cache_write_failure_only_warns", func(t *testing.T) {
		obs := testutil.ObserverLogger(t)
		dir := &fakeDir{roleFn: func(context.Context, string, uint32) ([]string, error) { return []string{"sa1"}, nil }}
		cache := &fakeRoleCache{setErr: errBoom}
		s, _ := newRoleSvc(t, dir, cache)
		got, err := s.resolveRoles(context.Background(), []string{"senior_admin"}, "src-1", "ev-1")
		require.NoError(t, err)
		require.Equal(t, []string{"sa1"}, got, "写缓存失败不影响本次结果")
		require.NotEmpty(t, obs.FilterLevelExact(zapcore.WarnLevel).All())
	})

	t.Run("no_cache_configured", func(t *testing.T) {
		testutil.ObserverLogger(t)
		dir := &fakeDir{roleFn: func(context.Context, string, uint32) ([]string, error) { return []string{"sa1"}, nil }}
		s, _ := newRoleSvc(t, dir, nil)
		got, err := s.resolveRoles(context.Background(), []string{"senior_admin"}, "src-1", "ev-1")
		require.NoError(t, err)
		require.Equal(t, []string{"sa1"}, got)
	})
}

// TestResolveRoles_Failure — N21 / N38：#22 解析失败不得静默丢弃——
// 指标 +1、审计 target_roles_resolve_failed（user_id=-）、返回 error 交 OB7 重试。
func TestResolveRoles_Failure(t *testing.T) {
	cases := []struct {
		name     string
		code     string
		wantFall bool
	}{
		{"unavailable", "unavailable", false},
		{"unknown_fallback", "unknown", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			obs := testutil.ObserverLogger(t)
			var dir UserDirectory
			if c.code == "unknown" {
				dir = newDirWithCode(t, codes.Unknown)
			} else {
				dir = newDirWithCode(t, codes.Unavailable)
			}
			s, m := newRoleSvc(t, dir, &fakeRoleCache{})
			_, err := s.resolveRoles(context.Background(), []string{"senior_admin"}, "src-9", "ev-9")
			require.Error(t, err, "#22 解析失败必须上抛")
			require.Equal(t, float64(1), promtest.ToFloat64(m.TargetRolesResolveFailed))

			audits := auditBy(obs, "target_roles_resolve_failed")
			require.Len(t, audits, 1)
			require.Equal(t, "-", fieldOf(audits[0], "user_id"))
			require.Equal(t, "sourcing:src-9", fieldOf(audits[0], "resource"))
			require.Equal(t, "ev-9", fieldOf(audits[0], "event_id"))
			require.Equal(t, "failed", fieldOf(audits[0], "result"))
			require.Equal(t, "audit_failure", audits[0].Message)
			require.Equal(t, c.wantFall, client.FellBack(err))
		})
	}
}

// TestResolveRoles_FailurePlaceholderResource — L20 ②：载荷不可解析、取不到
// sourcing_id 时 resource 取占位 "-" 并附 event_id。
func TestResolveRoles_FailurePlaceholderResource(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	dir := &fakeDir{roleFn: func(context.Context, string, uint32) ([]string, error) { return nil, errBoom }}
	s, _ := newRoleSvc(t, dir, nil)
	_, err := s.resolveRoles(context.Background(), []string{"senior_admin"}, "", "ev-10")
	require.Error(t, err)
	audits := auditBy(obs, "target_roles_resolve_failed")
	require.Len(t, audits, 1)
	require.Equal(t, "-", fieldOf(audits[0], "resource"))
	require.Equal(t, "ev-10", fieldOf(audits[0], "event_id"))
}

// TestResolveRoles_UnionDedupe — GC18 / N21：target_user_ids 与解析结果取并集去重。
func TestResolveRoles_UnionDedupe(t *testing.T) {
	testutil.ObserverLogger(t)
	dir := &fakeDir{roleFn: func(context.Context, string, uint32) ([]string, error) {
		return []string{"sa1", "u1"}, nil // u1 与 target_user_ids 重叠
	}}
	s, _ := newRoleSvc(t, dir, nil)
	got, err := s.resolveTargets(context.Background(),
		Event{ID: "ev", Type: "sourcing.review.started"},
		commonPayload{TargetUserIDs: []string{"u1", "u2", "u1"}, TargetRoles: []string{"senior_admin"}})
	require.NoError(t, err)
	require.Equal(t, []string{"u1", "u2", "sa1"}, got, "并集去重且保持首次出现顺序")
}

// TestResolveRoles_TargetRoles — N21「仅 #22 使用 target_roles」：不带 target_roles 的事件不触发角色查询；
// 非 #22 事件即便误带 target_roles 也不展开（角色展开会把通知发给整个角色的全部成员，放大面须截住），
// 只按 target_user_ids 投递并告警；#22 才经目录解析并取并集。
func TestResolveRoles_TargetRoles(t *testing.T) {
	t.Run("no_target_roles_no_lookup", func(t *testing.T) {
		testutil.ObserverLogger(t)
		dir := &fakeDir{roleFn: func(context.Context, string, uint32) ([]string, error) { return []string{"sa1"}, nil }}
		s, _ := newRoleSvc(t, dir, nil)
		got, err := s.resolveTargets(context.Background(),
			Event{ID: "ev", Type: "order.deposit.paid"},
			commonPayload{TargetUserIDs: []string{"u1"}})
		require.NoError(t, err)
		require.Equal(t, []string{"u1"}, got)
		require.Zero(t, dir.roleCalls)
	})

	t.Run("non_22_event_carrying_target_roles_is_not_expanded", func(t *testing.T) {
		obs := testutil.ObserverLogger(t)
		dir := &fakeDir{roleFn: func(context.Context, string, uint32) ([]string, error) { return []string{"sa1"}, nil }}
		s, _ := newRoleSvc(t, dir, nil)
		got, err := s.resolveTargets(context.Background(),
			Event{ID: "ev", Type: "order.shipped"}, // 邮件事件：展开角色即群发
			commonPayload{TargetUserIDs: []string{"u1"}, TargetRoles: []string{"senior_admin"}})
		require.NoError(t, err)
		require.Equal(t, []string{"u1"}, got, "只按 target_user_ids 投递")
		require.Zero(t, dir.roleCalls, "不得为非 #22 事件调角色目录")
		var warned bool
		for _, e := range obs.FilterLevelExact(zapcore.WarnLevel).All() {
			if e.Message == "notify: target_roles on an event that must not carry it, ignored" {
				warned = true
			}
		}
		require.True(t, warned, "载荷误带 target_roles 须告警")
	})

	t.Run("review_started_is_resolved", func(t *testing.T) {
		testutil.ObserverLogger(t)
		dir := &fakeDir{roleFn: func(context.Context, string, uint32) ([]string, error) { return []string{"sa1"}, nil }}
		s, _ := newRoleSvc(t, dir, nil)
		got, err := s.resolveTargets(context.Background(),
			Event{ID: "ev", Type: "sourcing.review.started"},
			commonPayload{TargetRoles: []string{"senior_admin"}})
		require.NoError(t, err)
		require.Equal(t, []string{"sa1"}, got)
		require.Equal(t, 1, dir.roleCalls)
	})
}
