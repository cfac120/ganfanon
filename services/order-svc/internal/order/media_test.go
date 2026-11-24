package order

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newMediaSvc(t *testing.T, o *model.Order) (*MediaService, *fakeStore, *miniredis.Miniredis, *fakeMedia, *callLog) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	d, fs, _, _, _, _, _, _, log := testDeps(t)
	mr.SetTime(d.Clock.Now())
	setupAdvance(t, &d, fs, o, nil)
	fm := &fakeMedia{log: log, putURL: "http://public/up", getURL: "http://public/down"}
	d.Media = fm
	svc := NewMediaService(d, rdb)
	return svc, fs, mr, fm, log
}

func qcOrder() *model.Order {
	o := productionOrderForMedia()
	o.Status = model.StatusInProduction
	return o
}

func productionOrderForMedia() *model.Order {
	insp, sales, sup := "i1", "s1", "sup1"
	return &model.Order{
		ID: "o1", OrderNo: "ORD-20261121-1", Status: model.StatusQcPassed, Version: 1,
		CustomerID: "u1", SalesID: &sales, SupplierID: &sup, InspectorID: &insp,
		CreatedAt: time.Date(2026, 11, 21, 8, 0, 0, 0, time.UTC),
	}
}

// TestPresign_Gates — GC29a 双闸门：日上限 50 / 并发 5，超限 429 且同 Lua 回滚
// 本次增量；Redis 故障 fail-closed 503 不签发。
func TestPresign_Gates(t *testing.T) {
	t.Run("happy → 登记行 + 服务端 key + 5min URL", func(t *testing.T) {
		svc, fs, _, fm, _ := newMediaSvc(t, qcOrder())
		var inserted []model.OrderMedia
		fs.insertMedia = func(_ context.Context, _ *sql.Tx, row model.OrderMedia) error {
			inserted = append(inserted, row)
			return nil
		}
		res, err := svc.Presign(context.Background(), "o1", model.Actor{UserID: "i1", Role: "inspector"}, "qc_report", "image/png")
		require.NoError(t, err)
		assert.True(t, strings.HasPrefix(res.ObjectKey, "order-media/o1/"))
		assert.True(t, strings.HasSuffix(res.ObjectKey, ".png"))
		assert.Equal(t, "http://public/up", res.UploadURL)
		require.Len(t, inserted, 1)
		assert.Equal(t, "i1", inserted[0].UploadedBy)
		assert.False(t, inserted[0].Usable)
		assert.Equal(t, "qc_report", inserted[0].Purpose)
		_ = fm
	})
	t.Run("日上限 50 → 第 51 次 429 且日计数不越界", func(t *testing.T) {
		svc, _, mr, _, _ := newMediaSvc(t, qcOrder())
		for i := 0; i < 50; i++ {
			_, err := svc.Presign(context.Background(), "o1", model.Actor{UserID: "i1", Role: "inspector"}, "qc_report", "image/png")
			require.NoError(t, err, "第 %d 次", i+1)
			svc.DecrPending(context.Background(), "i1") // 模拟回流判定释放并发额度
		}
		_, err := svc.Presign(context.Background(), "o1", model.Actor{UserID: "i1", Role: "inspector"}, "qc_report", "image/png")
		require.ErrorIs(t, err, apperr.ErrRateLimitExceeded)
		dayKey := "upload:presign:i1:" + svc.deps.Clock.Now().In(shanghai).Format("20060102")
		v, _ := mr.Get(dayKey)
		assert.Equal(t, "50", v, "被拒请求不烧当日配额")
		assert.Equal(t, 1, svc.deps.Metrics.(*fakeMetrics).get("presign_rejected:daily_quota"))
	})
	t.Run("并发上限 5 → 第 6 次 429 且双计数回滚", func(t *testing.T) {
		svc, _, mr, _, _ := newMediaSvc(t, qcOrder())
		for i := 0; i < 5; i++ {
			_, err := svc.Presign(context.Background(), "o1", model.Actor{UserID: "i1", Role: "inspector"}, "qc_report", "image/png")
			require.NoError(t, err)
		}
		_, err := svc.Presign(context.Background(), "o1", model.Actor{UserID: "i1", Role: "inspector"}, "qc_report", "image/png")
		require.ErrorIs(t, err, apperr.ErrRateLimitExceeded)
		pend, _ := mr.Get("upload:presign_pend:i1")
		assert.Equal(t, "5", pend, "在飞计数回滚")
		dayKey := "upload:presign:i1:" + svc.deps.Clock.Now().In(shanghai).Format("20060102")
		v, _ := mr.Get(dayKey)
		assert.Equal(t, "5", v, "日计数回滚")
		assert.Equal(t, 1, svc.deps.Metrics.(*fakeMetrics).get("presign_rejected:concurrent_limit"))
	})
	t.Run("Redis 故障 → 503 fail-closed", func(t *testing.T) {
		svc, _, mr, _, _ := newMediaSvc(t, qcOrder())
		mr.Close()
		_, err := svc.Presign(context.Background(), "o1", model.Actor{UserID: "i1", Role: "inspector"}, "qc_report", "image/png")
		require.ErrorIs(t, err, apperr.ErrServiceUnavailable)
	})
	t.Run("MIME 白名单外 → 400", func(t *testing.T) {
		svc, _, _, _, _ := newMediaSvc(t, qcOrder())
		_, err := svc.Presign(context.Background(), "o1", model.Actor{UserID: "i1", Role: "inspector"}, "qc_report", "image/gif")
		require.ErrorIs(t, err, apperr.ErrInvalidParam)
		svc2, _, _, _, _ := newMediaSvc(t, productionOrderForMedia()) // QC_PASSED 才到 bl MIME 门禁
		_, err = svc2.Presign(context.Background(), "o1", model.Actor{UserID: "s1", Role: "sales"}, "bl", "image/png")
		require.ErrorIs(t, err, apperr.ErrInvalidParam)
	})
	t.Run("严格角色与归属：QC 当前 I 或 A/SA 豁免，BL 仅 S/A/SA", func(t *testing.T) {
		svc, _, _, _, _ := newMediaSvc(t, qcOrder())
		for _, actor := range []model.Actor{
			{UserID: "u1", Role: "customer"},
			{UserID: "i2", Role: "inspector"},
			{UserID: "s1", Role: "sales"},
		} {
			_, err := svc.Presign(context.Background(), "o1", actor, "qc_report", "image/png")
			require.ErrorIs(t, err, apperr.ErrForbidden, actor.Role)
		}
		// §9.3 presign 行：admin / senior_admin 豁免归属校验，覆盖 qc_report 与 bl
		// 两个用途（2026-11-22 裁决）。
		for _, role := range []string{"admin", "senior_admin"} {
			_, err := svc.Presign(context.Background(), "o1", model.Actor{UserID: "a1", Role: role}, "qc_report", "image/png")
			require.NoError(t, err, role)
		}
		_, err := svc.Presign(context.Background(), "o1", model.Actor{UserID: "i1", Role: "inspector"}, "bl", "application/pdf")
		require.ErrorIs(t, err, apperr.ErrForbidden)
		blSvc, _, _, _, _ := newMediaSvc(t, productionOrderForMedia())
		_, err = blSvc.Presign(context.Background(), "o1", model.Actor{UserID: "i1", Role: "inspector"}, "bl", "application/pdf")
		require.ErrorIs(t, err, apperr.ErrForbidden)
		for _, role := range []string{"sales", "admin", "senior_admin"} {
			_, err = blSvc.Presign(context.Background(), "o1", model.Actor{UserID: "s1", Role: role}, "bl", "application/pdf")
			require.NoError(t, err, role)
		}
	})
}

// TestDownload — §9.3：usable=1 才放行（1h）；登记缺失 / 非本单 / 未复核 404；
// 已认领 409；purpose × 角色不符 403（供应商不得下载质检报告）。
func TestDownload(t *testing.T) {
	key := "order-media/o1/r.png"
	t.Run("usable=1 → 1h URL", func(t *testing.T) {
		svc, fs, _, _, _ := newMediaSvc(t, qcOrder())
		fs.getMedia = func(_ context.Context, _ string) (*model.OrderMedia, error) {
			return &model.OrderMedia{OrderID: "o1", ObjectKey: key, Purpose: "qc_report", Usable: true}, nil
		}
		res, err := svc.Download(context.Background(), "o1", key, model.Actor{UserID: "u1", Role: "customer"})
		require.NoError(t, err)
		assert.Equal(t, "http://public/down", res.DownloadURL)
	})
	t.Run("未复核 → 404", func(t *testing.T) {
		svc, fs, _, _, _ := newMediaSvc(t, qcOrder())
		fs.getMedia = func(_ context.Context, _ string) (*model.OrderMedia, error) {
			return &model.OrderMedia{OrderID: "o1", ObjectKey: key, Purpose: "qc_report", Usable: false}, nil
		}
		_, err := svc.Download(context.Background(), "o1", key, model.Actor{UserID: "u1", Role: "customer"})
		require.ErrorIs(t, err, apperr.ErrNotFound)
	})
	t.Run("已认领 → 409 media upload expired", func(t *testing.T) {
		svc, fs, _, _, _ := newMediaSvc(t, qcOrder())
		cl := time.Now()
		fs.getMedia = func(_ context.Context, _ string) (*model.OrderMedia, error) {
			return &model.OrderMedia{OrderID: "o1", ObjectKey: key, Purpose: "qc_report", Usable: true, CleanupClaimedAt: &cl}, nil
		}
		_, err := svc.Download(context.Background(), "o1", key, model.Actor{UserID: "u1", Role: "customer"})
		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		require.Contains(t, err.Error(), "media upload expired")
	})
	t.Run("已认领且不可用 → 404", func(t *testing.T) {
		svc, fs, _, _, _ := newMediaSvc(t, qcOrder())
		cl := time.Now()
		fs.getMedia = func(_ context.Context, _ string) (*model.OrderMedia, error) {
			return &model.OrderMedia{OrderID: "o1", ObjectKey: key, Purpose: "qc_report", Usable: false, CleanupClaimedAt: &cl}, nil
		}
		_, err := svc.Download(context.Background(), "o1", key, model.Actor{UserID: "u1", Role: "customer"})
		require.ErrorIs(t, err, apperr.ErrNotFound)
	})
	t.Run("供应商下载质检报告 → 403", func(t *testing.T) {
		svc, fs, _, _, _ := newMediaSvc(t, qcOrder())
		fs.getMedia = func(_ context.Context, _ string) (*model.OrderMedia, error) {
			return &model.OrderMedia{OrderID: "o1", ObjectKey: key, Purpose: "qc_report", Usable: true}, nil
		}
		_, err := svc.Download(context.Background(), "o1", key, model.Actor{UserID: "sup1", Role: "supplier"})
		require.ErrorIs(t, err, apperr.ErrForbidden)
	})
	t.Run("非本单 → 404", func(t *testing.T) {
		svc, fs, _, _, _ := newMediaSvc(t, qcOrder())
		fs.getMedia = func(_ context.Context, _ string) (*model.OrderMedia, error) {
			return &model.OrderMedia{OrderID: "other", ObjectKey: key, Purpose: "qc_report", Usable: true}, nil
		}
		_, err := svc.Download(context.Background(), "o1", key, model.Actor{UserID: "u1", Role: "customer"})
		require.ErrorIs(t, err, apperr.ErrNotFound)
	})
}

// TestDecrPending — GC29a：DECR 键归属取 uploaded_by；键过期跳过不建负值键。
func TestDecrPending(t *testing.T) {
	t.Run("存在且 >0 → 扣减", func(t *testing.T) {
		svc, _, mr, _, _ := newMediaSvc(t, qcOrder())
		require.NoError(t, mr.Set("upload:presign_pend:i1", "3"))
		svc.DecrPending(context.Background(), "i1")
		v, _ := mr.Get("upload:presign_pend:i1")
		assert.Equal(t, "2", v)
	})
	t.Run("键不存在 → 不建负值键", func(t *testing.T) {
		svc, _, mr, _, _ := newMediaSvc(t, qcOrder())
		svc.DecrPending(context.Background(), "i1")
		assert.False(t, mr.Exists("upload:presign_pend:i1"))
	})
}

// TestCleanupExpired — FF8：CAS 认领 → DeleteObject（不存在按成功）→ 删行；
// 删除失败保留行并清空认领。
func TestCleanupExpired(t *testing.T) {
	t.Run("成功 → 删登记行", func(t *testing.T) {
		svc, fs, _, fm, log := newMediaSvc(t, qcOrder())
		fs.listMediaCleanup = func(_ context.Context, _ int) ([]model.OrderMedia, error) {
			return []model.OrderMedia{{OrderID: "o1", ObjectKey: "order-media/o1/x.png", UploadedBy: "i1"}}, nil
		}
		var deleted []string
		fs.deleteMedia = func(_ context.Context, _ *sql.Tx, key string) error {
			deleted = append(deleted, key)
			return nil
		}
		require.NoError(t, svc.CleanupExpired(context.Background()))
		assert.Contains(t, log.names(), "ClaimMediaCleanupTx")
		assert.Equal(t, 1, fm.delCalls)
		assert.Equal(t, []string{"order-media/o1/x.png"}, deleted)
	})
	t.Run("对象删除失败 → 保留行清空认领", func(t *testing.T) {
		svc, fs, _, fm, log := newMediaSvc(t, qcOrder())
		fm.delErr = errors.New("rustfs down")
		fs.listMediaCleanup = func(_ context.Context, _ int) ([]model.OrderMedia, error) {
			return []model.OrderMedia{{OrderID: "o1", ObjectKey: "order-media/o1/x.png"}}, nil
		}
		err := svc.CleanupExpired(context.Background())
		require.ErrorContains(t, err, "delete expired media object")
		assert.Contains(t, log.names(), "ClearMediaCleanupClaimTx")
		assert.NotContains(t, log.names(), "DeleteMediaTx")
	})
	t.Run("认领数据库失败 → 返回错误且不删对象", func(t *testing.T) {
		svc, fs, _, fm, _ := newMediaSvc(t, qcOrder())
		fs.listMediaCleanup = func(_ context.Context, _ int) ([]model.OrderMedia, error) {
			return []model.OrderMedia{{OrderID: "o1", ObjectKey: "order-media/o1/x.png"}}, nil
		}
		fs.claimCleanup = func(_ context.Context, _ *sql.Tx, _ string) (bool, error) {
			return false, errors.New("db down")
		}
		err := svc.CleanupExpired(context.Background())
		require.ErrorContains(t, err, "claim media cleanup")
		assert.Zero(t, fm.delCalls)
	})
}

// TestParseQuotaResult — GR101：Lua 返回形态异常一律 fail-closed，
// 不得让首元素类型断言失败得到的 code=0 被当作放行。
func TestParseQuotaResult(t *testing.T) {
	for _, c := range []struct {
		name string
		res  any
		want int64
		bad  bool
	}{
		{"放行", []any{int64(0), int64(1), int64(1)}, 0, false},
		{"日上限", []any{int64(1), int64(51)}, 1, false},
		{"并发上限", []any{int64(2), int64(6)}, 2, false},
		{"非切片", "0", 0, true},
		{"长度不足", []any{int64(0)}, 0, true},
		{"首元素字符串", []any{"0", int64(1)}, 0, true},
		{"首元素 nil", []any{nil, int64(1)}, 0, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := parseQuotaResult(c.res)
			if c.bad {
				require.ErrorIs(t, err, apperr.ErrServiceUnavailable)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, c.want, got)
		})
	}
}
