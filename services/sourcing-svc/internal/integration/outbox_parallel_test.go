//go:build integration

package integration

import (
	"context"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/stretchr/testify/require"
)

func TestOutboxOrdering_DifferentAggregateProgress(t *testing.T) {
	SkipIfShort(t)
	testutil.BubbleSafeLogger(t)
	database := DB(t)
	kafkaAddr := Kafka(t)
	topic := uniqueTopic("sourcing-events")

	insertOutboxRow(t, database, "evt-blocked-a1", "agg-blocked", "SourcingPublished")
	insertOutboxRow(t, database, "evt-blocked-a2", "agg-blocked", "SourcingQuoteDeadline")
	insertOutboxRow(t, database, "evt-independent-b1", "agg-independent", "SourcingReviewStarted")
	_, err := database.ExecContext(context.Background(),
		`UPDATE outbox SET next_retry_at = NOW(3) + INTERVAL 1 HOUR WHERE id IN ('evt-blocked-a1','evt-blocked-a2')`)
	require.NoError(t, err)

	w1 := newShortWorker(t, database, kafkaAddr, topic)
	w2 := newShortWorker(t, database, kafkaAddr, topic)
	ctx, cancel := context.WithCancel(context.Background())
	shutdown1, shutdown2 := w1.Start(ctx), w2.Start(ctx)
	defer func() {
		shutdown1(5 * time.Second)
		shutdown2(5 * time.Second)
		cancel()
	}()
	read, closeFn := newGroupReader(t, kafkaAddr, topic)
	defer func() { _ = closeFn() }()

	msgs := read(context.Background(), 15*time.Second)
	require.Len(t, msgs, 1, "一个聚合处于退避时，另一聚合仍须可投递")
	require.Equal(t, "evt-independent-b1", eventIDOf(t, msgs[0]))
	require.EqualValues(t, 0, countRows(t, database, `SELECT COUNT(*) FROM outbox WHERE aggregate_id = 'agg-blocked' AND published_at IS NOT NULL`))
	require.EqualValues(t, 1, countRows(t, database, `SELECT COUNT(*) FROM outbox WHERE aggregate_id = 'agg-independent' AND published_at IS NOT NULL`))
}
