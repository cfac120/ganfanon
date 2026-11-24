package fulfillment

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest/observer"
)

func auditsOf(obs *observer.ObservedLogs, action string) []observer.LoggedEntry {
	var out []observer.LoggedEntry
	for _, e := range obs.All() {
		if e.ContextMap()["action"] == action {
			out = append(out, e)
		}
	}
	return out
}

// TestAudit_Fulfillment — L18：start_production / record_qc / record_shipping /
// media_upload / order_staff_assigned；同值指派幂等不写审计。
func TestAudit_Fulfillment(t *testing.T) {
	t.Run("start_production", func(t *testing.T) {
		svc, _, _, _, obs := newSvcObs(t, productionOrder())
		_, err := svc.StartProduction(context.Background(), "o1", model.Actor{UserID: "i1", Role: "inspector"})
		require.NoError(t, err)
		a := auditsOf(obs, "start_production")
		require.Len(t, a, 1)
		assert.Equal(t, "i1", a[0].ContextMap()["user_id"])
		assert.Equal(t, "order:ORD-20261121-1", a[0].ContextMap()["resource"])
	})
	t.Run("record_qc result=passed", func(t *testing.T) {
		o := productionOrder()
		o.Status = model.StatusInProduction
		svc, fs, _, _, obs := newSvcObs(t, o)
		fs.getMedia = func(_ context.Context, _ string) (*model.OrderMedia, error) {
			return &model.OrderMedia{OrderID: "o1", ObjectKey: "order-media/o1/r.pdf", Purpose: "qc_report", UploadedBy: "i1"}, nil
		}
		_, err := svc.RecordQC(context.Background(), "o1", model.Actor{UserID: "i1", Role: "inspector"},
			QCInput{Result: "passed", ReportObjectKeys: []string{"order-media/o1/r.pdf"}})
		require.NoError(t, err)
		a := auditsOf(obs, "record_qc")
		require.Len(t, a, 1)
		assert.Equal(t, "passed", a[0].ContextMap()["result"])
		assert.Len(t, auditsOf(obs, "media_upload"), 1)
	})
	t.Run("record_shipping 订舱 + 提单", func(t *testing.T) {
		o := productionOrder()
		o.Status = model.StatusQcPassed
		svc, fs, _, _, obs := newSvcObs(t, o)
		fs.getShipping = func(_ context.Context, _ *sql.Tx, _ string) (*model.Shipping, error) {
			return &model.Shipping{OrderID: "o1", VesselName: "v", VoyageNo: "voy", ContainerNo: "c", Etd: time.Now()}, nil
		}
		fs.getMedia = func(_ context.Context, _ string) (*model.OrderMedia, error) {
			return &model.OrderMedia{OrderID: "o1", ObjectKey: "order-media/o1/bl.pdf", Purpose: "bl", Usable: true, UploadedBy: "s1"}, nil
		}
		_, err := svc.SubmitBL(context.Background(), "o1", model.Actor{UserID: "s1", Role: "sales"}, "order-media/o1/bl.pdf")
		require.NoError(t, err)
		assert.Len(t, auditsOf(obs, "record_shipping"), 1)
	})
	t.Run("同值指派无审计 / 改派含新旧值", func(t *testing.T) {
		o := productionOrder()
		svc, _, _, _, obs := newSvcObs(t, o)
		_, err := svc.AssignInspector(context.Background(), "o1", model.Actor{UserID: "a1", Role: "admin"}, "i1")
		require.NoError(t, err)
		assert.Empty(t, auditsOf(obs, "order_staff_assigned"), "同值幂等不写审计")
		_, err = svc.AssignInspector(context.Background(), "o1", model.Actor{UserID: "a1", Role: "admin"}, "i2")
		require.NoError(t, err)
		a := auditsOf(obs, "order_staff_assigned")
		require.Len(t, a, 1)
		assert.Equal(t, "i1", a[0].ContextMap()["old_inspector_id"])
		assert.Equal(t, "i2", a[0].ContextMap()["new_inspector_id"])
	})
}
