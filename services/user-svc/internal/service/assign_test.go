package service_test

import (
	"context"
	"errors"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/locale"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
	"github.com/cfac120/ganfanon/services/user-svc/internal/service"
	"github.com/cfac120/ganfanon/services/user-svc/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest/observer"
)

// --- mock store ---

// mockStore 内嵌 store.Store（未覆写的方法被调用即 panic），
// 仅覆写 Assigner 用到的 5 个方法。
type mockStore struct {
	store.Store

	empUsers   map[string]*model.User // employee_no → user
	empErr     error
	sales      []*model.User // ListActiveSales 返回的候选集（保持创建时间升序语义）
	salesErr   error
	loads      map[string]int64 // sales_id → 当前绑定 active 客户数
	loadsErr   error
	recents    map[string]int64 // sales_id → 近 90 天新绑定客户数
	recentsErr error

	lastRecentSince time.Time // 记录业绩窗口查询参数
}

func (m *mockStore) GetUserByEmployeeNo(_ context.Context, employeeNo string) (*model.User, error) {
	if m.empErr != nil {
		return nil, m.empErr
	}
	u, ok := m.empUsers[employeeNo]
	if !ok {
		return nil, model.ErrUserNotFound
	}
	return u, nil
}

func (m *mockStore) ListActiveSales(_ context.Context) ([]*model.User, error) {
	if m.salesErr != nil {
		return nil, m.salesErr
	}
	return m.sales, nil
}

func (m *mockStore) CountCustomersBySales(_ context.Context) (map[string]int64, error) {
	return m.loads, m.loadsErr
}

func (m *mockStore) CountNewCustomersBySalesSince(_ context.Context, since time.Time) (map[string]int64, error) {
	m.lastRecentSince = since
	return m.recents, m.recentsErr
}

// --- 测试助手 ---

// salesUser 构造 active 状态的 sales 角色候选。
func salesUser(id, language string, createdAt time.Time) *model.User {
	return &model.User{
		ID:        id,
		Email:     id + "@staff.example.com",
		Name:      id,
		Language:  language,
		Role:      jwtx.RoleSales,
		Status:    model.UserStatusActive,
		CreatedAt: createdAt,
	}
}

// newObserverLogger 注入 zaptest observer 作为全局 logger（审计/WARN 断言前提）。
// 实现已上移 pkg/testutil（跨服务单一事实源），此处转发保持既有测试调用稳定。
func newObserverLogger(t *testing.T) *observer.ObservedLogs {
	// 固定 pepper：审计 user_id 的伪匿名口径（L26）在测试中确定性可断言
	t.Setenv("AUDIT_PSEUDO_PEPPER", "test-pepper")
	return testutil.ObserverLogger(t)
}

// requireAuditAssigned 断言恰好一条 sales_assigned 成功审计（L17 四字段 + sales_id）。
// 注册路径此时 user_id 尚未生成，user_id 字段承载客户邮箱。
func requireAuditAssigned(t *testing.T, recorded *observer.ObservedLogs, email, salesID string) {
	t.Helper()
	entries := recorded.FilterMessage("audit").All()
	require.Len(t, entries, 1, "分配成功应恰好写一条审计")
	fields := entries[0].ContextMap()
	assert.Equal(t, logger.Pseudonymize(email), fields["user_id"],
		"L26：注册路径无 UUID，user_id 承载伪匿名标识")
	assert.Equal(t, "sales_assign", fields["action"])
	assert.Equal(t, "user:"+salesID, fields["resource"])
	assert.Equal(t, "success", fields["result"])
	assert.Equal(t, salesID, fields["sales_id"])
}

// --- U3 显式绑定 ---

// TestAssign_ExplicitSalesNo 工号查得 role=sales/active 员工 → 返回其 user_id，fallback=false；
// 显式绑定不校验语言（客户 fr，销售 zh 照样绑定）；成功路径写审计。
func TestAssign_ExplicitSalesNo(t *testing.T) {
	recorded := newObserverLogger(t)
	ms := &mockStore{
		empUsers: map[string]*model.User{
			"E-001": {
				ID:         "S-1",
				Email:      "s1@staff.example.com",
				Name:       "Sales One",
				Language:   "zh", // 与客户语言不同——显式绑定不做语言校验
				Role:       jwtx.RoleSales,
				Status:     model.UserStatusActive,
				EmployeeNo: new("E-001"),
			},
		},
	}
	a := service.NewAssigner(ms)

	got, fallback, err := a.Assign(t.Context(), "buyer@example.com", "fr", "E-001")
	require.NoError(t, err)
	assert.Equal(t, "S-1", got)
	assert.False(t, fallback, "显式绑定生效不应置回退标志")
	requireAuditAssigned(t, recorded, "buyer@example.com", "S-1")
}

// TestAssign_ExplicitInvalid_FallsBackToAuto 工号不存在/非销售/已禁用 → 不返 400，
// 记 WARN（含 sales_no 与原因）后回退自动分配（fallback=true，不阻塞注册）；
// 审计对实际分配到的销售写。
func TestAssign_ExplicitInvalid_FallsBackToAuto(t *testing.T) {
	now := time.Now()
	disabledSales := &model.User{ID: "S-2", Role: jwtx.RoleSales, Status: model.UserStatusDisabled, EmployeeNo: new("E-002")}
	adminStaff := &model.User{ID: "A-1", Role: jwtx.RoleAdmin, Status: model.UserStatusActive, EmployeeNo: new("E-003")}

	tests := []struct {
		name     string
		empUsers map[string]*model.User
		salesNo  string
	}{
		{
			name:    "工号不存在",
			salesNo: "E-404",
		},
		{
			name:     "非销售角色",
			empUsers: map[string]*model.User{"E-003": adminStaff},
			salesNo:  "E-003",
		},
		{
			name:     "已禁用",
			empUsers: map[string]*model.User{"E-002": disabledSales},
			salesNo:  "E-002",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			recorded := newObserverLogger(t)
			ms := &mockStore{
				empUsers: tt.empUsers,
				// 回退自动分配的候选：语言匹配、负载最低者入选
				sales:   []*model.User{salesUser("S-AUTO", "fr", now)},
				loads:   map[string]int64{},
				recents: map[string]int64{},
			}
			a := service.NewAssigner(ms)

			got, fallback, err := a.Assign(t.Context(), "buyer@example.com", "fr", tt.salesNo)
			require.NoError(t, err, "无效工号不得阻塞注册")
			assert.Equal(t, "S-AUTO", got, "应回退自动分配")
			assert.True(t, fallback, "回退标志供注册响应 sales_bind_fallback 透传")

			warns := recorded.FilterMessage("assign: explicit sales binding invalid, fallback to auto assignment").All()
			require.Len(t, warns, 1, "回退必须记 WARN")
			fields := warns[0].ContextMap()
			assert.Equal(t, tt.salesNo, fields["sales_no"])
			assert.NotEmpty(t, fields["reason"], "WARN 应携带无效原因")

			requireAuditAssigned(t, recorded, "buyer@example.com", "S-AUTO")
		})
	}
}

// TestAssign_ExplicitInvalid_NoCandidate 无效工号且自动分配也无候选 →
// 返空不报错，fallback 仍为 true（前端据 sales_id 空与否选文案），不写审计。
func TestAssign_ExplicitInvalid_NoCandidate(t *testing.T) {
	recorded := newObserverLogger(t)
	ms := &mockStore{
		sales:   []*model.User{}, // 无任何候选
		loads:   map[string]int64{},
		recents: map[string]int64{},
	}
	a := service.NewAssigner(ms)

	got, fallback, err := a.Assign(t.Context(), "buyer@example.com", "fr", "E-404")
	require.NoError(t, err)
	assert.Empty(t, got)
	assert.True(t, fallback)

	// 两条 WARN：显式绑定无效 + 无候选；均不写审计
	assert.Equal(t, 1, recorded.FilterMessage("assign: explicit sales binding invalid, fallback to auto assignment").Len())
	assert.Equal(t, 1, recorded.FilterMessage("assign: no sales candidates match language").Len())
	assert.Zero(t, recorded.FilterMessage("audit").Len())
}

// --- U8 自动分配 ---

// TestAssign_AutoLeastLoadedWins 3 个语言均匹配的候选负载 5/2/8 → 选负载 2 者；
// 成功路径写审计（自动分配与显式绑定共用 sales_assigned）。
func TestAssign_AutoLeastLoadedWins(t *testing.T) {
	recorded := newObserverLogger(t)
	now := time.Now()
	ms := &mockStore{
		sales: []*model.User{
			salesUser("S-A", "fr", now.Add(-3*time.Hour)),
			salesUser("S-B", "fr", now.Add(-2*time.Hour)),
			salesUser("S-C", "fr", now.Add(-1*time.Hour)),
		},
		loads:   map[string]int64{"S-A": 5, "S-B": 2, "S-C": 8},
		recents: map[string]int64{},
	}
	a := service.NewAssigner(ms)

	got, fallback, err := a.Assign(t.Context(), "buyer@example.com", "fr", "")
	require.NoError(t, err)
	assert.Equal(t, "S-B", got, "应选负载最低者")
	assert.False(t, fallback)
	requireAuditAssigned(t, recorded, "buyer@example.com", "S-B")
	// 业绩窗口查询参数应约为近 90 天
	assert.WithinDuration(t, now.Add(-90*24*time.Hour), ms.lastRecentSince, 24*time.Hour)
}

// TestAssign_LanguageMismatch_Excluded 语言不匹配候选即使负载为 0 也不入选
// （语言是必要条件，过滤优先于均衡）。
func TestAssign_LanguageMismatch_Excluded(t *testing.T) {
	newObserverLogger(t)
	now := time.Now()
	ms := &mockStore{
		sales: []*model.User{
			salesUser("S-ZH", "zh", now.Add(-2*time.Hour)), // 负载 0 但语言不通
			salesUser("S-FR", "fr", now.Add(-1*time.Hour)), // 语言匹配但负载 7
		},
		loads:   map[string]int64{"S-ZH": 0, "S-FR": 7},
		recents: map[string]int64{},
	}
	a := service.NewAssigner(ms)

	got, fallback, err := a.Assign(t.Context(), "buyer@example.com", "fr", "")
	require.NoError(t, err)
	assert.Equal(t, "S-FR", got, "语言不匹配候选必须被过滤，即使负载更低")
	assert.False(t, fallback)
}

// TestAssign_LanguageFallbackToEnglish 无语言匹配销售、存在英语销售 →
// 英语销售按负载/业绩打分入选（两级匹配的第二级）。
func TestAssign_LanguageFallbackToEnglish(t *testing.T) {
	newObserverLogger(t)
	now := time.Now()
	ms := &mockStore{
		sales: []*model.User{
			salesUser("S-ZH", "zh", now.Add(-3*time.Hour)),
			salesUser("S-EN1", locale.LanguageEnglish, now.Add(-2*time.Hour)),
			salesUser("S-EN2", locale.LanguageEnglish, now.Add(-1*time.Hour)),
		},
		loads:   map[string]int64{"S-ZH": 0, "S-EN1": 4, "S-EN2": 1},
		recents: map[string]int64{},
	}
	a := service.NewAssigner(ms)

	got, fallback, err := a.Assign(t.Context(), "buyer@example.com", "fr", "")
	require.NoError(t, err)
	assert.Equal(t, "S-EN2", got, "回退英语候选后仍按负载打分选最优")
	assert.False(t, fallback)
}

// TestAssign_NoExactNoEnglish_Null 无语言匹配且无英语销售 → 返空不报错
// （注册不阻塞，后台人工后补），记 WARN 不审计。
func TestAssign_NoExactNoEnglish_Null(t *testing.T) {
	recorded := newObserverLogger(t)
	now := time.Now()
	ms := &mockStore{
		sales: []*model.User{
			salesUser("S-ZH", "zh", now.Add(-2*time.Hour)),
			salesUser("S-DE", "de", now.Add(-1*time.Hour)),
		},
		loads:   map[string]int64{},
		recents: map[string]int64{},
	}
	a := service.NewAssigner(ms)

	got, fallback, err := a.Assign(t.Context(), "buyer@example.com", "fr", "")
	require.NoError(t, err, "无候选不得阻塞注册")
	assert.Empty(t, got)
	assert.False(t, fallback, "未填工号不算回退")

	warns := recorded.FilterMessage("assign: no sales candidates match language").All()
	require.Len(t, warns, 1, "无候选应记一条 WARN")
	fields := warns[0].ContextMap()
	assert.Equal(t, "fr", fields["language"])
	assert.Equal(t, logger.MaskEmail("buyer@example.com"), fields["customer_email"])
	// U8 可观测性：无候选审计 sales_assign result=unassigned（AuditFailure，Warn 级）
	audits := recorded.FilterMessage("audit_failure").All()
	require.Len(t, audits, 1)
	assert.Equal(t, "sales_assign", audits[0].ContextMap()["action"])
	assert.Equal(t, "unassigned", audits[0].ContextMap()["result"])
}

// TestAssign_PerformanceMinorWeight 业绩为微调因子：
// ① 负载相同，近 90 天新绑客户多者微胜；
// ② 负载权重高于业绩——负载多 1 个（-10 分）业绩满格（+5 分）也追不回。
func TestAssign_PerformanceMinorWeight(t *testing.T) {
	now := time.Now()

	t.Run("负载相同业绩多者胜", func(t *testing.T) {
		newObserverLogger(t)
		ms := &mockStore{
			sales: []*model.User{
				salesUser("S-A", "fr", now.Add(-2*time.Hour)),
				salesUser("S-B", "fr", now.Add(-1*time.Hour)),
			},
			loads:   map[string]int64{"S-A": 3, "S-B": 3},
			recents: map[string]int64{"S-A": 1, "S-B": 6},
		}
		a := service.NewAssigner(ms)

		got, _, err := a.Assign(t.Context(), "buyer@example.com", "fr", "")
		require.NoError(t, err)
		assert.Equal(t, "S-B", got)
	})

	t.Run("负载因子压倒业绩因子", func(t *testing.T) {
		newObserverLogger(t)
		ms := &mockStore{
			sales: []*model.User{
				// S-A：负载 1（-10）+ 业绩满格 10（+5）= -5
				// S-B：负载 0（0）+ 业绩 0 = 0 → S-B 胜
				salesUser("S-A", "fr", now.Add(-2*time.Hour)),
				salesUser("S-B", "fr", now.Add(-1*time.Hour)),
			},
			loads:   map[string]int64{"S-A": 1, "S-B": 0},
			recents: map[string]int64{"S-A": 25, "S-B": 0}, // 25 > recentCap，验证封顶
		}
		a := service.NewAssigner(ms)

		got, _, err := a.Assign(t.Context(), "buyer@example.com", "fr", "")
		require.NoError(t, err)
		assert.Equal(t, "S-B", got, "业绩封顶 10 且权重低于负载，负载低者仍胜")
	})
}

// TestAssign_TieBreak_EarliestCreated 平分取先创建者（确定性）。
func TestAssign_TieBreak_EarliestCreated(t *testing.T) {
	newObserverLogger(t)
	now := time.Now()
	ms := &mockStore{
		sales: []*model.User{
			salesUser("S-OLD", "fr", now.Add(-48*time.Hour)), // 先创建
			salesUser("S-NEW", "fr", now.Add(-1*time.Hour)),
		},
		loads:   map[string]int64{"S-OLD": 2, "S-NEW": 2},
		recents: map[string]int64{"S-OLD": 1, "S-NEW": 1},
	}
	a := service.NewAssigner(ms)

	got, fallback, err := a.Assign(t.Context(), "buyer@example.com", "fr", "")
	require.NoError(t, err)
	assert.Equal(t, "S-OLD", got, "平分应取创建时间更早者")
	assert.False(t, fallback)
}

// --- 错误路径透传 ---

// TestAssign_StoreErrors store 故障返回包装错误（注册入口映射 5xx），
// 不误判为"无候选"也不静默回退自动分配。
func TestAssign_StoreErrors(t *testing.T) {
	dbDown := errors.New("db down")

	t.Run("候选查询失败", func(t *testing.T) {
		newObserverLogger(t)
		a := service.NewAssigner(&mockStore{salesErr: dbDown})

		_, _, err := a.Assign(t.Context(), "buyer@example.com", "fr", "")
		require.Error(t, err)
		assert.ErrorIs(t, err, dbDown)
	})

	t.Run("负载统计失败", func(t *testing.T) {
		newObserverLogger(t)
		ms := &mockStore{
			sales:    []*model.User{salesUser("S-A", "fr", time.Now())},
			loadsErr: dbDown,
		}
		a := service.NewAssigner(ms)

		_, _, err := a.Assign(t.Context(), "buyer@example.com", "fr", "")
		require.Error(t, err)
		assert.ErrorIs(t, err, dbDown)
	})

	t.Run("显式绑定工号查询失败透传不回退", func(t *testing.T) {
		newObserverLogger(t)
		ms := &mockStore{
			empErr: dbDown,
			// 即使存在候选也不得回退：DB 故障时自动分配同样不可用，静默降级会掩盖故障
			sales: []*model.User{salesUser("S-A", "fr", time.Now())},
		}
		a := service.NewAssigner(ms)

		got, fallback, err := a.Assign(t.Context(), "buyer@example.com", "fr", "E-001")
		require.Error(t, err)
		assert.ErrorIs(t, err, dbDown)
		assert.Empty(t, got)
		assert.False(t, fallback)
	})
}
