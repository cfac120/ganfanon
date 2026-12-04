package fulfillment

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/testutil"
	userv1 "github.com/cfac120/ganfanon/proto/gen/go/user/v1"
	"github.com/cfac120/ganfanon/services/order-svc/internal/event"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/cfac120/ganfanon/services/order-svc/internal/order"
	"github.com/cfac120/ganfanon/services/order-svc/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest/observer"
)

// 履约测试复用 order 包 fake 套件不可行（internal 跨包不导出测试 fake）——
// 本包自建最小 fake（嵌入 order 的窄端口接口，只覆写被测方法）。

type fakeStore struct {
	store.Store
	log *[]string

	getOrder    func(ctx context.Context, id string) (*model.Order, error)
	getOrderTx  func(ctx context.Context, tx *sql.Tx, id string, lock bool) (*model.Order, error)
	getDetail   func(ctx context.Context, id string) (*model.OrderDetail, error)
	assign      func(ctx context.Context, tx *sql.Tx, id string, version int, inspectorID string) (bool, error)
	advance     func(ctx context.Context, tx *sql.Tx, id string, from model.Status, version int, col string) (bool, error)
	insertProg  func(ctx context.Context, tx *sql.Tx, row model.FulfillmentProgress) error
	latestQC    func(ctx context.Context, tx *sql.Tx, orderID string) (*model.QCReport, error)
	insertQC    func(ctx context.Context, tx *sql.Tx, row model.QCReport) error
	getMedia    func(ctx context.Context, key string) (*model.OrderMedia, error)
	judgeMedia  func(ctx context.Context, tx *sql.Tx, key string, usable bool, at time.Time) (bool, error)
	getShipping func(ctx context.Context, tx *sql.Tx, orderID string) (*model.Shipping, error)
	insertShip  func(ctx context.Context, tx *sql.Tx, row model.Shipping) error
	touchOrder  func(ctx context.Context, tx *sql.Tx, id string, from model.Status, version int) (bool, error)
	updateBL    func(ctx context.Context, tx *sql.Tx, orderID, key string) error
}

func (f *fakeStore) add(n string) { *f.log = append(*f.log, n) }
func (f *fakeStore) GetOrder(ctx context.Context, id string) (*model.Order, error) {
	f.add("GetOrder")
	if f.getOrder != nil {
		return f.getOrder(ctx, id)
	}
	return nil, nil
}
func (f *fakeStore) GetOrderTx(ctx context.Context, tx *sql.Tx, id string, lock bool) (*model.Order, error) {
	f.add("GetOrderTx")
	if f.getOrderTx != nil {
		return f.getOrderTx(ctx, tx, id, lock)
	}
	return nil, nil
}
func (f *fakeStore) GetOrderDetail(ctx context.Context, id string) (*model.OrderDetail, error) {
	f.add("GetOrderDetail")
	if f.getDetail != nil {
		return f.getDetail(ctx, id)
	}
	return nil, nil
}
func (f *fakeStore) AssignInspectorTx(ctx context.Context, tx *sql.Tx, id string, v int, i string) (bool, error) {
	f.add("AssignInspectorTx")
	if f.assign != nil {
		return f.assign(ctx, tx, id, v, i)
	}
	return true, nil
}
func (f *fakeStore) AdvanceOrderTx(ctx context.Context, tx *sql.Tx, id string, from model.Status, v int, col string) (bool, error) {
	f.add("Advance:" + col)
	if f.advance != nil {
		return f.advance(ctx, tx, id, from, v, col)
	}
	return true, nil
}
func (f *fakeStore) InsertProgressTx(ctx context.Context, tx *sql.Tx, row model.FulfillmentProgress) error {
	f.add("InsertProgressTx")
	if f.insertProg != nil {
		return f.insertProg(ctx, tx, row)
	}
	return nil
}
func (f *fakeStore) GetLatestQCReportTx(ctx context.Context, tx *sql.Tx, orderID string) (*model.QCReport, error) {
	f.add("GetLatestQCReportTx")
	if f.latestQC != nil {
		return f.latestQC(ctx, tx, orderID)
	}
	return nil, nil
}
func (f *fakeStore) InsertQCReportTx(ctx context.Context, tx *sql.Tx, row model.QCReport) error {
	f.add("InsertQCReportTx")
	if f.insertQC != nil {
		return f.insertQC(ctx, tx, row)
	}
	return nil
}
func (f *fakeStore) GetMedia(ctx context.Context, key string) (*model.OrderMedia, error) {
	f.add("GetMedia")
	if f.getMedia != nil {
		return f.getMedia(ctx, key)
	}
	return &model.OrderMedia{OrderID: "o1", ObjectKey: key, Purpose: model.MediaPurposeQCReport, Usable: true}, nil
}
func (f *fakeStore) JudgeMediaTx(ctx context.Context, tx *sql.Tx, key string, usable bool, at time.Time) (bool, error) {
	f.add("JudgeMediaTx")
	if f.judgeMedia != nil {
		return f.judgeMedia(ctx, tx, key, usable, at)
	}
	return true, nil
}
func (f *fakeStore) GetShippingTx(ctx context.Context, tx *sql.Tx, orderID string) (*model.Shipping, error) {
	f.add("GetShippingTx")
	if f.getShipping != nil {
		return f.getShipping(ctx, tx, orderID)
	}
	return nil, nil
}
func (f *fakeStore) InsertShippingTx(ctx context.Context, tx *sql.Tx, row model.Shipping) error {
	f.add("InsertShippingTx")
	if f.insertShip != nil {
		return f.insertShip(ctx, tx, row)
	}
	return nil
}
func (f *fakeStore) TouchOrderTx(ctx context.Context, tx *sql.Tx, id string, from model.Status, version int) (bool, error) {
	f.add("TouchOrderTx")
	if f.touchOrder != nil {
		return f.touchOrder(ctx, tx, id, from, version)
	}
	return true, nil
}
func (f *fakeStore) UpdateShippingBLTx(ctx context.Context, tx *sql.Tx, orderID, key string) error {
	f.add("UpdateShippingBLTx")
	if f.updateBL != nil {
		return f.updateBL(ctx, tx, orderID, key)
	}
	return nil
}

type fakeUsers struct {
	role string
	err  error
}

func (f *fakeUsers) GetUser(_ context.Context, req *userv1.GetUserRequest) (*userv1.GetUserResponse, error) {
	if f.err != nil {
		return nil, f.err
	}
	return &userv1.GetUserResponse{User: &userv1.User{UserId: req.GetUserId(), Role: f.role}}, nil
}

type fakeMedia struct {
	size    int64
	mime    string
	headErr error
}

func (f *fakeMedia) PresignPut(_ context.Context, _, _, _ string, ttl time.Duration) (string, time.Time, error) {
	return "http://up", time.Now().Add(ttl), nil
}
func (f *fakeMedia) PresignGet(_ context.Context, _, _ string, ttl time.Duration) (string, time.Time, error) {
	return "http://down", time.Now().Add(ttl), nil
}
func (f *fakeMedia) HeadObject(_ context.Context, _, _ string) (int64, string, error) {
	if f.headErr != nil {
		return 0, "", f.headErr
	}
	return f.size, f.mime, nil
}
func (f *fakeMedia) DeleteObject(_ context.Context, _, _ string) error { return nil }

func newSvc(t *testing.T, o *model.Order) (*Service, *fakeStore, *[]string, *[]string) {
	svc, fs, log, events, _ := newSvcObs(t, o)
	return svc, fs, log, events
}

func newSvcObs(t *testing.T, o *model.Order) (*Service, *fakeStore, *[]string, *[]string, *observer.ObservedLogs) {
	t.Helper()
	obs := testutil.ObserverLogger(t)
	var log, events []string
	fs := &fakeStore{log: &log}
	fs.getOrder = func(_ context.Context, _ string) (*model.Order, error) { return o, nil }
	fs.getOrderTx = func(_ context.Context, _ *sql.Tx, _ string, _ bool) (*model.Order, error) { return o, nil }
	fs.getDetail = func(_ context.Context, _ string) (*model.OrderDetail, error) {
		return &model.OrderDetail{Order: *o}, nil
	}
	d := order.Deps{
		Store: fs,
		Tx: func(ctx context.Context, fn func(tx *sql.Tx) error) error {
			log = append(log, "TxBegin")
			err := fn(nil)
			log = append(log, "TxEnd")
			return err
		},
		Users: &fakeUsers{role: "inspector"},
		Media: &fakeMedia{size: 1024, mime: "application/pdf"},
		Clock: fixedClock{t: time.Date(2026, 11, 21, 8, 0, 0, 0, time.UTC)},
		InsertEvent: func(_ context.Context, _ *sql.Tx, _, pt string, _ any) error {
			events = append(events, pt)
			return nil
		},
	}
	return NewService(d), fs, &log, &events, obs
}

type fixedClock struct{ t time.Time }

func (c fixedClock) Now() time.Time { return c.t }

func productionOrder() *model.Order {
	insp := "i1"
	sales := "s1"
	sup := "sup1"
	return &model.Order{
		ID: "o1", OrderNo: "ORD-20261121-1", Status: model.StatusSupplierSelected, Version: 3,
		CustomerID: "u1", SalesID: &sales, SupplierID: &sup, InspectorID: &insp,
		TotalAmount: "100.00", CurrencyCode: "USD",
		CreatedAt: time.Date(2026, 11, 21, 8, 0, 0, 0, time.UTC),
	}
}

// TestAssignInspector — OR15：错角色 400 / 非可指派状态 409 均不写字段；
// CONFIRMED 至 IN_PRODUCTION 可指派；同值幂等无 CAS；改派 CAS 覆盖；取消声明 409。
func TestAssignInspector(t *testing.T) {
	t.Run("错角色 → 400 不写字段", func(t *testing.T) {
		o := productionOrder()
		svc, _, log, _ := newSvc(t, o)
		svc.deps.Users = &fakeUsers{role: "sales"}
		_, err := svc.AssignInspector(context.Background(), "o1", model.Actor{UserID: "a1", Role: "admin"}, "i2")
		require.ErrorIs(t, err, apperr.ErrInvalidParam)
		assert.NotContains(t, *log, "AssignInspectorTx")
	})
	t.Run("CONFIRMED 至 IN_PRODUCTION 均可指派", func(t *testing.T) {
		for _, status := range []model.Status{
			model.StatusConfirmed, model.StatusSourcing, model.StatusSourcingReview,
			model.StatusSupplierSelected, model.StatusInProduction,
		} {
			t.Run(string(status), func(t *testing.T) {
				o := productionOrder()
				o.Status = status
				svc, _, log, _ := newSvc(t, o)
				_, err := svc.AssignInspector(context.Background(), "o1", model.Actor{UserID: "a1", Role: "admin"}, "i2")
				require.NoError(t, err)
				assert.Contains(t, *log, "AssignInspectorTx")
			})
		}
	})
	t.Run("非可指派状态 → 409 不写字段", func(t *testing.T) {
		for _, status := range []model.Status{
			model.StatusPending, model.StatusQcPassed, model.StatusShipped,
			model.StatusCompleted, model.StatusCancelled,
		} {
			t.Run(string(status), func(t *testing.T) {
				o := productionOrder()
				o.Status = status
				svc, _, log, _ := newSvc(t, o)
				_, err := svc.AssignInspector(context.Background(), "o1", model.Actor{UserID: "a1", Role: "admin"}, "i2")
				require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
				assert.NotContains(t, *log, "AssignInspectorTx")
			})
		}
	})
	t.Run("同值幂等 → 无 CAS 无审计", func(t *testing.T) {
		o := productionOrder()
		svc, _, log, _ := newSvc(t, o)
		_, err := svc.AssignInspector(context.Background(), "o1", model.Actor{UserID: "a1", Role: "admin"}, "i1")
		require.NoError(t, err)
		assert.NotContains(t, *log, "AssignInspectorTx")
	})
	t.Run("改派 → CAS 覆盖", func(t *testing.T) {
		o := productionOrder()
		svc, fs, log, _ := newSvc(t, o)
		var got string
		fs.assign = func(_ context.Context, _ *sql.Tx, _ string, _ int, inspectorID string) (bool, error) {
			got = inspectorID
			return true, nil
		}
		_, err := svc.AssignInspector(context.Background(), "o1", model.Actor{UserID: "a1", Role: "admin"}, "i2")
		require.NoError(t, err)
		assert.Equal(t, "i2", got)
		assert.Contains(t, *log, "AssignInspectorTx")
	})
	t.Run("同值指派遇取消声明 → 409", func(t *testing.T) {
		o := productionOrder()
		now := time.Now()
		o.CancelRequestedAt = &now
		svc, _, log, _ := newSvc(t, o)
		_, err := svc.AssignInspector(context.Background(), "o1", model.Actor{UserID: "a1", Role: "admin"}, "i1")
		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		assert.NotContains(t, *log, "GetOrderDetail")
	})
}

// TestStartProduction — FF1：当前 inspector 本人；未指派 409；推进 + #11。
func TestStartProduction(t *testing.T) {
	t.Run("本人确认 → IN_PRODUCTION + #11", func(t *testing.T) {
		o := productionOrder()
		svc, _, _, events := newSvc(t, o)
		_, err := svc.StartProduction(context.Background(), "o1", model.Actor{UserID: "i1", Role: "inspector"})
		require.NoError(t, err)
		assert.Contains(t, *events, event.TypeOrderProductionStarted)
	})
	t.Run("非本人 → 403", func(t *testing.T) {
		o := productionOrder()
		svc, _, _, _ := newSvc(t, o)
		_, err := svc.StartProduction(context.Background(), "o1", model.Actor{UserID: "i2", Role: "inspector"})
		require.ErrorIs(t, err, apperr.ErrForbidden)
	})
	t.Run("未指派 → 409", func(t *testing.T) {
		o := productionOrder()
		o.InspectorID = nil
		svc, _, _, _ := newSvc(t, o)
		_, err := svc.StartProduction(context.Background(), "o1", model.Actor{UserID: "i1", Role: "inspector"})
		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	})
}

func TestAddProgressConcurrency(t *testing.T) {
	in := ProgressInput{StageName: "烧制", Percent: 60}
	t.Run("锁行重读并使用当前版本 CAS", func(t *testing.T) {
		o := productionOrder()
		o.Status = model.StatusInProduction
		svc, fs, log, _ := newSvc(t, o)
		cur := *o
		cur.Version = 8
		fs.getOrderTx = func(_ context.Context, _ *sql.Tx, _ string, lock bool) (*model.Order, error) {
			require.True(t, lock)
			return &cur, nil
		}
		fs.touchOrder = func(_ context.Context, _ *sql.Tx, _ string, from model.Status, version int) (bool, error) {
			assert.Equal(t, model.StatusInProduction, from)
			assert.Equal(t, 8, version)
			return true, nil
		}
		_, err := svc.AddProgress(context.Background(), "o1", model.Actor{UserID: "i1", Role: "inspector"}, in)
		require.NoError(t, err)
		assert.Contains(t, *log, "TouchOrderTx")
	})
	t.Run("sales_id 空 → 进度照常追加、#12 跳过 + WARN（O1 防御口径）", func(t *testing.T) {
		o := productionOrder()
		o.Status = model.StatusInProduction
		o.SalesID = nil // 防御分支：CR2 ① 不可达
		svc, fs, log, events, obs := newSvcObs(t, o)
		fs.latestQC = func(_ context.Context, _ *sql.Tx, _ string) (*model.QCReport, error) { return nil, nil }
		_, err := svc.AddProgress(context.Background(), "o1", model.Actor{UserID: "i1", Role: "inspector"}, in)
		require.NoError(t, err)
		assert.Contains(t, *log, "InsertProgressTx", "进度追加不受通知跳过影响")
		assert.NotContains(t, *events, event.TypeOrderProgressUpdated, "#12 跳过（无路由目标，GC18 要求 target 二者之一）")
		warned := false
		for _, e := range obs.All() {
			if e.Message == "order: sales notification skipped: sales_id is empty" {
				warned = true
			}
		}
		assert.True(t, warned, "跳过须记 WARN")
	})
	t.Run("改派竞态 → 403 不追加", func(t *testing.T) {
		o := productionOrder()
		o.Status = model.StatusInProduction
		svc, fs, log, _ := newSvc(t, o)
		cur := *o
		other := "i2"
		cur.InspectorID = &other
		fs.getOrderTx = func(_ context.Context, _ *sql.Tx, _ string, _ bool) (*model.Order, error) { return &cur, nil }
		_, err := svc.AddProgress(context.Background(), "o1", model.Actor{UserID: "i1", Role: "inspector"}, in)
		require.ErrorIs(t, err, apperr.ErrForbidden)
		assert.NotContains(t, *log, "InsertProgressTx")
	})
	t.Run("取消声明或版本冲突 → 409 不追加", func(t *testing.T) {
		for _, conflict := range []string{"cancel", "version"} {
			t.Run(conflict, func(t *testing.T) {
				o := productionOrder()
				o.Status = model.StatusInProduction
				svc, fs, log, _ := newSvc(t, o)
				cur := *o
				if conflict == "cancel" {
					now := time.Now()
					cur.CancelRequestedAt = &now
				}
				fs.getOrderTx = func(_ context.Context, _ *sql.Tx, _ string, _ bool) (*model.Order, error) { return &cur, nil }
				if conflict == "version" {
					fs.touchOrder = func(_ context.Context, _ *sql.Tx, _ string, _ model.Status, _ int) (bool, error) { return false, nil }
				}
				_, err := svc.AddProgress(context.Background(), "o1", model.Actor{UserID: "i1", Role: "inspector"}, in)
				require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
				assert.NotContains(t, *log, "InsertProgressTx")
			})
		}
	})
}

// qcOrder 质检用例的 IN_PRODUCTION 订单。
func qcOrder() *model.Order {
	o := productionOrder()
	o.Status = model.StatusInProduction
	return o
}

// qcKeys 质检用例的报告键集合。
var qcKeys = []string{"order-media/o1/r1.pdf"}

// TestRecordQC_Entry — FF5 / FF6：passed 推进 QC_PASSED、failed 留 IN_PRODUCTION；
// sales_id 空录入照常、#13 跳过；failed 空原因 400。
func TestRecordQC_Entry(t *testing.T) {
	t.Run("passed 新录入 → 追加 + #13 + QC_PASSED", func(t *testing.T) {
		svc, fs, log, events := newSvc(t, qcOrder())
		fs.latestQC = func(_ context.Context, _ *sql.Tx, _ string) (*model.QCReport, error) { return nil, nil }
		_, err := svc.RecordQC(context.Background(), "o1", model.Actor{UserID: "i1", Role: "inspector"}, QCInput{Result: "passed", ReportObjectKeys: qcKeys})
		require.NoError(t, err)
		assert.Contains(t, *log, "InsertQCReportTx")
		assert.Contains(t, *log, "Advance:qc_passed_at")
		assert.Contains(t, *events, event.TypeOrderQcRecorded)
	})
	t.Run("failed 留 IN_PRODUCTION 不推进", func(t *testing.T) {
		svc, _, log, events := newSvc(t, qcOrder())
		reason := "釉面缺陷"
		_, err := svc.RecordQC(context.Background(), "o1", model.Actor{UserID: "i1", Role: "inspector"}, QCInput{Result: "failed", ReworkReason: &reason, ReportObjectKeys: qcKeys})
		require.NoError(t, err)
		assert.NotContains(t, *log, "Advance:qc_passed_at")
		assert.Contains(t, *events, event.TypeOrderQcRecorded)
	})
	t.Run("sales_id 空 → 录入照常、#13 跳过 + WARN（O1 防御口径）", func(t *testing.T) {
		o := qcOrder()
		o.SalesID = nil // 防御分支：CR2 ① 不可达
		svc, fs, log, events, obs := newSvcObs(t, o)
		fs.latestQC = func(_ context.Context, _ *sql.Tx, _ string) (*model.QCReport, error) { return nil, nil }
		_, err := svc.RecordQC(context.Background(), "o1", model.Actor{UserID: "i1", Role: "inspector"}, QCInput{Result: "failed", ReworkReason: ptr("釉面缺陷"), ReportObjectKeys: qcKeys})
		require.NoError(t, err)
		assert.Contains(t, *log, "InsertQCReportTx", "质检录入不受通知跳过影响")
		assert.NotContains(t, *events, event.TypeOrderQcRecorded, "#13 跳过（无路由目标）")
		warned := false
		for _, e := range obs.All() {
			if e.Message == "order: sales notification skipped: sales_id is empty" {
				warned = true
			}
		}
		assert.True(t, warned, "跳过须记 WARN")
	})
	t.Run("failed 空原因 → 400", func(t *testing.T) {
		svc, _, _, _ := newSvc(t, qcOrder())
		_, err := svc.RecordQC(context.Background(), "o1", model.Actor{UserID: "i1", Role: "inspector"}, QCInput{Result: "failed", ReportObjectKeys: qcKeys})
		require.ErrorIs(t, err, apperr.ErrInvalidParam)
	})
}

// TestRecordQC_Fingerprint — FF5 / FF6：同指纹重复幂等 / 同键异结论 409 /
// 报告键未通过复核 404 / passed 后同指纹重放且键集合去重仍幂等。
func TestRecordQC_Fingerprint(t *testing.T) {
	t.Run("同指纹重复 → 幂等不追加不发事件", func(t *testing.T) {
		svc, fs, log, events := newSvc(t, qcOrder())
		fs.latestQC = func(_ context.Context, _ *sql.Tx, _ string) (*model.QCReport, error) {
			return &model.QCReport{ID: "qc0", OrderID: "o1", Result: "passed", ReportObjectKeys: qcKeys}, nil
		}
		_, err := svc.RecordQC(context.Background(), "o1", model.Actor{UserID: "i1", Role: "inspector"}, QCInput{Result: "passed", ReportObjectKeys: qcKeys})
		require.NoError(t, err)
		assert.NotContains(t, *log, "InsertQCReportTx")
		assert.Empty(t, *events)
	})
	t.Run("同键异结论 → 409", func(t *testing.T) {
		svc, fs, _, _ := newSvc(t, qcOrder())
		fs.latestQC = func(_ context.Context, _ *sql.Tx, _ string) (*model.QCReport, error) {
			return &model.QCReport{ID: "qc0", OrderID: "o1", Result: "passed", ReportObjectKeys: qcKeys}, nil
		}
		reason := "缺陷"
		_, err := svc.RecordQC(context.Background(), "o1", model.Actor{UserID: "i1", Role: "inspector"}, QCInput{Result: "failed", ReworkReason: &reason, ReportObjectKeys: qcKeys})
		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	})
	t.Run("报告键未通过复核 → 404", func(t *testing.T) {
		svc, fs, _, _ := newSvc(t, qcOrder())
		now := time.Now()
		fs.getMedia = func(_ context.Context, _ string) (*model.OrderMedia, error) {
			// 已首次判定为失败（judged_at 非空 + usable=0）：GC39「写失败判定行且不得进入展示」。
			return &model.OrderMedia{OrderID: "o1", ObjectKey: qcKeys[0], Purpose: model.MediaPurposeQCReport, Usable: false, JudgedAt: &now}, nil
		}
		_, err := svc.RecordQC(context.Background(), "o1", model.Actor{UserID: "i1", Role: "inspector"}, QCInput{Result: "passed", ReportObjectKeys: qcKeys})
		require.ErrorIs(t, err, apperr.ErrNotFound)
	})
	t.Run("passed 后同指纹重放且键集合去重 → 幂等", func(t *testing.T) {
		o := qcOrder()
		o.Status = model.StatusQcPassed
		svc, fs, log, events := newSvc(t, o)
		fs.latestQC = func(_ context.Context, _ *sql.Tx, _ string) (*model.QCReport, error) {
			return &model.QCReport{ID: "qc0", OrderID: "o1", Result: "passed", ReportObjectKeys: []string{qcKeys[0], qcKeys[0]}}, nil
		}
		_, err := svc.RecordQC(context.Background(), "o1", model.Actor{UserID: "i1", Role: "inspector"}, QCInput{Result: "passed", ReportObjectKeys: []string{qcKeys[0], qcKeys[0]}})
		require.NoError(t, err)
		assert.NotContains(t, *log, "InsertQCReportTx")
		assert.NotContains(t, *log, "Advance:qc_passed_at")
		assert.Empty(t, *events)
	})
}

// TestRecordQC_GuardsAndConcurrency — 锁行后发现改派 403 / 取消声明存在不执行媒体判定 /
// 媒体判定 DB 错误与 CAS 未命中均不得成功 / 并发同结论 CAS 未命中重读后幂等成功。
func TestRecordQC_GuardsAndConcurrency(t *testing.T) {
	t.Run("锁行后发现改派 → 403", func(t *testing.T) {
		svc, fs, log, _ := newSvc(t, qcOrder())
		cur := qcOrder()
		other := "i2"
		cur.InspectorID = &other
		fs.getOrderTx = func(_ context.Context, _ *sql.Tx, _ string, _ bool) (*model.Order, error) { return cur, nil }
		_, err := svc.RecordQC(context.Background(), "o1", model.Actor{UserID: "i1", Role: "inspector"}, QCInput{Result: "failed", ReworkReason: ptr("缺陷"), ReportObjectKeys: qcKeys})
		require.ErrorIs(t, err, apperr.ErrForbidden)
		assert.NotContains(t, *log, "InsertQCReportTx")
	})
	t.Run("取消声明存在 → 不执行媒体判定", func(t *testing.T) {
		o := qcOrder()
		now := time.Now()
		o.CancelRequestedAt = &now
		svc, fs, log, _ := newSvc(t, o)
		fs.getMedia = func(_ context.Context, _ string) (*model.OrderMedia, error) {
			return &model.OrderMedia{OrderID: "o1", ObjectKey: qcKeys[0], Purpose: model.MediaPurposeQCReport}, nil
		}
		_, err := svc.RecordQC(context.Background(), "o1", model.Actor{UserID: "i1", Role: "inspector"}, QCInput{Result: "passed", ReportObjectKeys: qcKeys})
		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		assert.NotContains(t, *log, "JudgeMediaTx")
	})
	t.Run("媒体判定 DB 错误与 CAS 未命中均不得成功", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			err  error
			ok   bool
		}{{"db", errors.New("db down"), true}, {"cas", nil, false}} {
			t.Run(tc.name, func(t *testing.T) {
				svc, fs, log, events := newSvc(t, qcOrder())
				fs.getMedia = func(_ context.Context, _ string) (*model.OrderMedia, error) {
					return &model.OrderMedia{OrderID: "o1", ObjectKey: qcKeys[0], Purpose: model.MediaPurposeQCReport}, nil
				}
				fs.judgeMedia = func(_ context.Context, _ *sql.Tx, _ string, _ bool, _ time.Time) (bool, error) { return tc.ok, tc.err }
				_, err := svc.RecordQC(context.Background(), "o1", model.Actor{UserID: "i1", Role: "inspector"}, QCInput{Result: "passed", ReportObjectKeys: qcKeys})
				if tc.err != nil {
					require.ErrorIs(t, err, tc.err)
				} else {
					require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
				}
				assert.NotContains(t, *log, "InsertQCReportTx")
				assert.Empty(t, *events)
			})
		}
	})
	t.Run("并发同结论 CAS 未命中 → 重读后幂等成功", func(t *testing.T) {
		svc, fs, log, events := newSvc(t, qcOrder())
		now := time.Now().UTC()
		reads := 0
		fs.getMedia = func(_ context.Context, _ string) (*model.OrderMedia, error) {
			reads++
			if reads == 1 {
				return &model.OrderMedia{OrderID: "o1", ObjectKey: qcKeys[0], Purpose: model.MediaPurposeQCReport}, nil
			}
			return &model.OrderMedia{OrderID: "o1", ObjectKey: qcKeys[0], Purpose: model.MediaPurposeQCReport, Usable: true, JudgedAt: &now}, nil
		}
		fs.judgeMedia = func(_ context.Context, _ *sql.Tx, _ string, _ bool, _ time.Time) (bool, error) { return false, nil }
		fs.latestQC = func(_ context.Context, _ *sql.Tx, _ string) (*model.QCReport, error) {
			return &model.QCReport{OrderID: "o1", Result: "passed", ReportObjectKeys: qcKeys}, nil
		}
		_, err := svc.RecordQC(context.Background(), "o1", model.Actor{UserID: "i1", Role: "inspector"}, QCInput{Result: "passed", ReportObjectKeys: qcKeys})
		require.NoError(t, err)
		assert.NotContains(t, *log, "InsertQCReportTx")
		assert.Empty(t, *events)
	})
}

// TestRecordQC_MediaAuthorization — 已认领媒体前置 409 / 用途不符 403 / 非本订单登记行 404。
func TestRecordQC_MediaAuthorization(t *testing.T) {
	t.Run("已认领媒体前置 → 409", func(t *testing.T) {
		svc, fs, _, _ := newSvc(t, qcOrder())
		now := time.Now()
		fs.getMedia = func(_ context.Context, _ string) (*model.OrderMedia, error) {
			return &model.OrderMedia{OrderID: "o1", ObjectKey: qcKeys[0], Purpose: model.MediaPurposeQCReport, Usable: true, CleanupClaimedAt: &now}, nil
		}
		_, err := svc.RecordQC(context.Background(), "o1", model.Actor{UserID: "i1", Role: "inspector"}, QCInput{Result: "passed", ReportObjectKeys: qcKeys})
		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	})
	t.Run("用途不符（bl 键提交到质检）→ 403 而非 404", func(t *testing.T) {
		svc, fs, log, events := newSvc(t, qcOrder())
		fs.getMedia = func(_ context.Context, _ string) (*model.OrderMedia, error) {
			return &model.OrderMedia{OrderID: "o1", ObjectKey: qcKeys[0], Purpose: model.MediaPurposeBL, Usable: true}, nil
		}
		_, err := svc.RecordQC(context.Background(), "o1", model.Actor{UserID: "i1", Role: "inspector"}, QCInput{Result: "passed", ReportObjectKeys: qcKeys})
		require.ErrorIs(t, err, apperr.ErrForbidden, "§9.3：用途不符一律 403")
		assert.NotContains(t, *log, "InsertQCReportTx")
		assert.Empty(t, *events)
	})
	t.Run("非本订单登记行 → 仍 404", func(t *testing.T) {
		svc, fs, _, _ := newSvc(t, qcOrder())
		fs.getMedia = func(_ context.Context, _ string) (*model.OrderMedia, error) {
			return &model.OrderMedia{OrderID: "other", ObjectKey: qcKeys[0], Purpose: model.MediaPurposeQCReport, Usable: true}, nil
		}
		_, err := svc.RecordQC(context.Background(), "o1", model.Actor{UserID: "i1", Role: "inspector"}, QCInput{Result: "passed", ReportObjectKeys: qcKeys})
		require.ErrorIs(t, err, apperr.ErrNotFound)
	})
}

func ptr(v string) *string { return &v }

// TestBookShipment — FF7：同内容重放 200 / 异内容 409 / SHIPPED 固定 409。
func TestBookShipment(t *testing.T) {
	in := ShipmentInput{VesselName: "EVER GIVEN", VoyageNo: "V001", ContainerNo: "CSLU1234567", Etd: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
	t.Run("QC_PASSED 首次订舱 → 200 bl=null", func(t *testing.T) {
		o := productionOrder()
		o.Status = model.StatusQcPassed
		svc, _, _, _ := newSvc(t, o)
		view, err := svc.BookShipment(context.Background(), "o1", model.Actor{UserID: "s1", Role: "sales"}, in)
		require.NoError(t, err)
		assert.Equal(t, "EVER GIVEN", view.VesselName)
		assert.Nil(t, view.BlObjectKey)
	})
	t.Run("同内容重放 → 200 既有记录", func(t *testing.T) {
		o := productionOrder()
		o.Status = model.StatusQcPassed
		svc, fs, log, _ := newSvc(t, o)
		fs.getShipping = func(_ context.Context, _ *sql.Tx, _ string) (*model.Shipping, error) {
			return &model.Shipping{OrderID: "o1", VesselName: in.VesselName, VoyageNo: in.VoyageNo, ContainerNo: in.ContainerNo, Etd: in.Etd}, nil
		}
		_, err := svc.BookShipment(context.Background(), "o1", model.Actor{UserID: "s1", Role: "sales"}, in)
		require.NoError(t, err)
		assert.NotContains(t, *log, "InsertShippingTx")
	})
	t.Run("remark 空白差异 → 409", func(t *testing.T) {
		o := productionOrder()
		o.Status = model.StatusQcPassed
		svc, fs, _, _ := newSvc(t, o)
		withRemark := in
		withRemark.Remark = ptr("x")
		fs.getShipping = func(_ context.Context, _ *sql.Tx, _ string) (*model.Shipping, error) {
			return &model.Shipping{OrderID: "o1", VesselName: in.VesselName, VoyageNo: in.VoyageNo, ContainerNo: in.ContainerNo, Etd: in.Etd, Remark: ptr(" x ")}, nil
		}
		_, err := svc.BookShipment(context.Background(), "o1", model.Actor{UserID: "s1", Role: "sales"}, withRemark)
		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	})
	t.Run("GR102 亚毫秒 Etd 重放 → 200（毫秒归一后同内容）", func(t *testing.T) {
		o := productionOrder()
		o.Status = model.StatusQcPassed
		svc, fs, log, _ := newSvc(t, o)
		subMs := in
		subMs.Etd = time.Date(2026, 12, 1, 0, 0, 0, 123900000, time.UTC) // .1239 → 落库舍入 .124
		fs.getShipping = func(_ context.Context, _ *sql.Tx, _ string) (*model.Shipping, error) {
			return &model.Shipping{OrderID: "o1", VesselName: in.VesselName, VoyageNo: in.VoyageNo, ContainerNo: in.ContainerNo, Etd: time.Date(2026, 12, 1, 0, 0, 0, 124000000, time.UTC)}, nil
		}
		_, err := svc.BookShipment(context.Background(), "o1", model.Actor{UserID: "s1", Role: "sales"}, subMs)
		require.NoError(t, err, "亚毫秒入参归一后与落库值同内容")
		assert.NotContains(t, *log, "InsertShippingTx")
	})
	t.Run("异内容 → 409", func(t *testing.T) {
		o := productionOrder()
		o.Status = model.StatusQcPassed
		svc, fs, _, _ := newSvc(t, o)
		fs.getShipping = func(_ context.Context, _ *sql.Tx, _ string) (*model.Shipping, error) {
			return &model.Shipping{OrderID: "o1", VesselName: "OTHER", VoyageNo: in.VoyageNo, ContainerNo: in.ContainerNo, Etd: in.Etd}, nil
		}
		_, err := svc.BookShipment(context.Background(), "o1", model.Actor{UserID: "s1", Role: "sales"}, in)
		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	})
	t.Run("SHIPPED 重放 → 409 order already shipped", func(t *testing.T) {
		o := productionOrder()
		o.Status = model.StatusShipped
		svc, _, _, _ := newSvc(t, o)
		_, err := svc.BookShipment(context.Background(), "o1", model.Actor{UserID: "s1", Role: "sales"}, in)
		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		require.Contains(t, err.Error(), "order already shipped")
	})
	t.Run("非快照销售 → 403（A/SA 豁免）", func(t *testing.T) {
		o := productionOrder()
		o.Status = model.StatusQcPassed
		svc, _, _, _ := newSvc(t, o)
		_, err := svc.BookShipment(context.Background(), "o1", model.Actor{UserID: "s2", Role: "sales"}, in)
		require.ErrorIs(t, err, apperr.ErrForbidden)
		_, err = svc.BookShipment(context.Background(), "o1", model.Actor{UserID: "a1", Role: "admin"}, in)
		require.NoError(t, err)
	})
	t.Run("锁行后取消或销售变更 → 拒绝且不插入", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			cancel  bool
			salesID string
			want    error
		}{{"cancel", true, "s1", apperr.ErrFailedPrecondition}, {"sales", false, "s2", apperr.ErrForbidden}} {
			t.Run(tc.name, func(t *testing.T) {
				o := productionOrder()
				o.Status = model.StatusQcPassed
				svc, fs, log, _ := newSvc(t, o)
				cur := *o
				if tc.cancel {
					now := time.Now()
					cur.CancelRequestedAt = &now
				}
				cur.SalesID = &tc.salesID
				fs.getOrderTx = func(_ context.Context, _ *sql.Tx, _ string, lock bool) (*model.Order, error) {
					require.True(t, lock)
					return &cur, nil
				}
				_, err := svc.BookShipment(context.Background(), "o1", model.Actor{UserID: "s1", Role: "sales"}, in)
				require.ErrorIs(t, err, tc.want)
				assert.NotContains(t, *log, "InsertShippingTx")
			})
		}
	})
	t.Run("版本 CAS 失败 → 409 整体回滚", func(t *testing.T) {
		o := productionOrder()
		o.Status = model.StatusQcPassed
		svc, fs, _, _ := newSvc(t, o)
		fs.touchOrder = func(_ context.Context, _ *sql.Tx, _ string, _ model.Status, version int) (bool, error) {
			assert.Equal(t, o.Version, version)
			return false, nil
		}
		_, err := svc.BookShipment(context.Background(), "o1", model.Actor{UserID: "s1", Role: "sales"}, in)
		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	})
}

// TestSubmitBL — FF8：复核成功才同事务 shipping+media+CAS SHIPPED+#16/#17；
// 已 SHIPPED 409 不重复事件；PDF 超限拒绝。
func TestSubmitBL(t *testing.T) {
	blOrder := func() *model.Order {
		o := productionOrder()
		o.Status = model.StatusQcPassed
		return o
	}
	key := "order-media/o1/bl.pdf"
	t.Run("成功 → SHIPPED + #16 + #17 两独立事件", func(t *testing.T) {
		svc, fs, log, events := newSvc(t, blOrder())
		fs.getMedia = func(_ context.Context, _ string) (*model.OrderMedia, error) {
			return &model.OrderMedia{OrderID: "o1", ObjectKey: key, Purpose: model.MediaPurposeBL, UploadedBy: "s1"}, nil
		}
		fs.getShipping = func(_ context.Context, _ *sql.Tx, _ string) (*model.Shipping, error) {
			return &model.Shipping{OrderID: "o1", VesselName: "v", VoyageNo: "voy", ContainerNo: "c", Etd: time.Now()}, nil
		}
		view, err := svc.SubmitBL(context.Background(), "o1", model.Actor{UserID: "s1", Role: "sales"}, key)
		require.NoError(t, err)
		assert.Equal(t, "SHIPPED", view.Status)
		assert.Equal(t, key, view.BlObjectKey)
		assert.Contains(t, *log, "UpdateShippingBLTx")
		assert.Contains(t, *log, "Advance:shipped_at")
		assert.Contains(t, *events, event.TypeOrderBlGenerated)
		assert.Contains(t, *events, event.TypeOrderShipped)
	})
	t.Run("已 SHIPPED → 409 不重复事件", func(t *testing.T) {
		o := blOrder()
		o.Status = model.StatusShipped
		svc, _, _, events := newSvc(t, o)
		_, err := svc.SubmitBL(context.Background(), "o1", model.Actor{UserID: "s1", Role: "sales"}, key)
		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		assert.Empty(t, *events)
	})
	t.Run("PDF 超 20MB → 拒绝", func(t *testing.T) {
		svc, fs, _, _ := newSvc(t, blOrder())
		svc.deps.Media = &fakeMedia{size: 20*1024*1024 + 1, mime: "application/pdf"}
		fs.getMedia = func(_ context.Context, _ string) (*model.OrderMedia, error) {
			return &model.OrderMedia{OrderID: "o1", ObjectKey: key, Purpose: model.MediaPurposeBL}, nil
		}
		_, err := svc.SubmitBL(context.Background(), "o1", model.Actor{UserID: "s1", Role: "sales"}, key)
		require.ErrorIs(t, err, apperr.ErrInvalidParam)
	})
	t.Run("取消声明存在 → 不执行提单媒体判定", func(t *testing.T) {
		o := blOrder()
		now := time.Now()
		o.CancelRequestedAt = &now
		svc, fs, log, _ := newSvc(t, o)
		fs.getMedia = func(_ context.Context, _ string) (*model.OrderMedia, error) {
			return &model.OrderMedia{OrderID: "o1", ObjectKey: key, Purpose: model.MediaPurposeBL}, nil
		}
		_, err := svc.SubmitBL(context.Background(), "o1", model.Actor{UserID: "s1", Role: "sales"}, key)
		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		assert.NotContains(t, *log, "JudgeMediaTx")
	})
	t.Run("无 shipping → 409 不推进不发事件", func(t *testing.T) {
		svc, fs, log, events := newSvc(t, blOrder())
		fs.getMedia = func(_ context.Context, _ string) (*model.OrderMedia, error) {
			return &model.OrderMedia{OrderID: "o1", ObjectKey: key, Purpose: model.MediaPurposeBL, Usable: true}, nil
		}
		_, err := svc.SubmitBL(context.Background(), "o1", model.Actor{UserID: "s1", Role: "sales"}, key)
		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		assert.NotContains(t, *log, "UpdateShippingBLTx")
		assert.NotContains(t, *log, "Advance:shipped_at")
		assert.Empty(t, *events)
	})
	t.Run("用途不符（qc_report 键提交到提单）→ 403 而非 404", func(t *testing.T) {
		svc, fs, log, events := newSvc(t, blOrder())
		fs.getMedia = func(_ context.Context, _ string) (*model.OrderMedia, error) {
			return &model.OrderMedia{OrderID: "o1", ObjectKey: key, Purpose: model.MediaPurposeQCReport, Usable: true}, nil
		}
		_, err := svc.SubmitBL(context.Background(), "o1", model.Actor{UserID: "s1", Role: "sales"}, key)
		require.ErrorIs(t, err, apperr.ErrForbidden, "§9.3：用途不符一律 403")
		assert.NotContains(t, *log, "UpdateShippingBLTx")
		assert.Empty(t, *events)
	})
	t.Run("登记行缺失 → 仍 404", func(t *testing.T) {
		svc, fs, _, _ := newSvc(t, blOrder())
		fs.getMedia = func(_ context.Context, _ string) (*model.OrderMedia, error) { return nil, nil }
		_, err := svc.SubmitBL(context.Background(), "o1", model.Actor{UserID: "s1", Role: "sales"}, key)
		require.ErrorIs(t, err, apperr.ErrNotFound)
	})
}
