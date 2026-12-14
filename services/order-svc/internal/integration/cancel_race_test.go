//go:build integration

package integration

import (
	"context"
	"database/sql"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/services/order-svc/internal/fulfillment"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/cfac120/ganfanon/services/order-svc/internal/order"
	"github.com/cfac120/ganfanon/services/order-svc/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type cancelDeclarationGate struct {
	store.Store
	started chan struct{}
	release chan struct{}
}

func (g *cancelDeclarationGate) DeclareCancellationTx(ctx context.Context, tx *sql.Tx, id string, version int, action model.SagaAction) (bool, error) {
	ok, err := g.Store.DeclareCancellationTx(ctx, tx, id, version, action)
	if ok {
		close(g.started)
		<-g.release
	}
	return ok, err
}

func TestCancelDeclaration_BlocksConcurrentFulfillment(t *testing.T) {
	SkipIfShort(t)
	ctx := context.Background()

	newGate := func(app *testApp) (*cancelDeclarationGate, func()) {
		g := &cancelDeclarationGate{Store: app.st, started: make(chan struct{}), release: make(chan struct{})}
		app.deps.Store = g
		app.orders = order.NewOrderService(app.deps)
		app.pay = order.NewPaymentCoordinator(app.deps)
		app.saga = order.NewSagaService(app.deps, app.orders, app.pay)
		app.media = order.NewMediaService(app.deps, app.rdb)
		app.ful = fulfillment.NewService(app.deps)
		var once sync.Once
		return g, func() { once.Do(func() { close(g.release) }) }
	}

	t.Run("QC_PASSED 取消声明阻断提单", func(t *testing.T) {
		app := newTestApp(t, DB(t), Redis(t))
		id := app.createTestOrder(t)
		_, err := app.db.ExecContext(ctx, `UPDATE orders SET status = 'QC_PASSED', inspector_id = 'i1', qc_passed_at = NOW(3) WHERE id = ?`, id)
		require.NoError(t, err)
		sales := model.Actor{UserID: "s1", Role: "sales"}
		_, err = app.ful.BookShipment(ctx, id, sales, fulfillment.ShipmentInput{
			VesselName: "EVER GIVEN", VoyageNo: "V001", ContainerNo: "CSLU1234567", Etd: time.Now().UTC().Add(24 * time.Hour),
		})
		require.NoError(t, err)
		media, err := app.media.Presign(ctx, id, sales, "bl", "application/pdf")
		require.NoError(t, err)
		s3c := newS3Client(t)
		ensureBucket(t, s3c, "itest-order-media")
		_, err = s3c.PutObject(ctx, &s3.PutObjectInput{
			Bucket: aws.String("itest-order-media"), Key: aws.String(media.ObjectKey),
			Body: strings.NewReader("%PDF-1.4 test"), ContentType: aws.String("application/pdf"),
		})
		require.NoError(t, err)

		_, release := newGate(app)
		t.Cleanup(release)
		cancelErr := make(chan error, 1)
		go func() {
			_, err := app.orders.CancelOrder(ctx, id, model.Actor{UserID: "u1", Role: "customer"})
			cancelErr <- err
		}()
		g := app.deps.Store.(*cancelDeclarationGate)
		<-g.started
		blErr := make(chan error, 1)
		go func() {
			_, err := app.ful.SubmitBL(ctx, id, sales, media.ObjectKey)
			blErr <- err
		}()
		release()
		require.NoError(t, <-cancelErr)
		require.ErrorIs(t, <-blErr, apperr.ErrFailedPrecondition)
		assert.Equal(t, "CANCELLED", orderStatus(t, app, id))
		assert.Equal(t, int64(0), countRows(t, app.db, `SELECT COUNT(*) FROM outbox WHERE aggregate_id = ? AND event_type IN ('OrderBlGenerated','OrderShipped')`, id))
	})

	t.Run("SUPPLIER_SELECTED 取消声明阻断生产开始", func(t *testing.T) {
		app := newTestApp(t, DB(t), Redis(t))
		id := app.createTestOrder(t)
		_, err := app.db.ExecContext(ctx, `UPDATE orders SET status = 'SUPPLIER_SELECTED', inspector_id = 'i1', supplier_selected_at = NOW(3) WHERE id = ?`, id)
		require.NoError(t, err)

		_, release := newGate(app)
		t.Cleanup(release)
		cancelErr := make(chan error, 1)
		go func() {
			_, err := app.orders.CancelOrder(ctx, id, model.Actor{UserID: "u1", Role: "customer"})
			cancelErr <- err
		}()
		g := app.deps.Store.(*cancelDeclarationGate)
		<-g.started
		productionErr := make(chan error, 1)
		go func() {
			_, err := app.ful.StartProduction(ctx, id, model.Actor{UserID: "i1", Role: "inspector"})
			productionErr <- err
		}()
		release()
		require.NoError(t, <-cancelErr)
		require.ErrorIs(t, <-productionErr, apperr.ErrFailedPrecondition)
		assert.Equal(t, "CANCELLED", orderStatus(t, app, id))
		assert.Equal(t, int64(0), countRows(t, app.db, `SELECT COUNT(*) FROM outbox WHERE aggregate_id = ? AND event_type = 'OrderProductionStarted'`, id))
	})
}
