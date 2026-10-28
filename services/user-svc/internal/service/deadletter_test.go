package service_test

import (
	"context"
	"database/sql"
	"testing"

	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/user-svc/internal/service"
	"github.com/cfac120/ganfanon/services/user-svc/internal/store"
	"github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type deadLetterReplayStore struct {
	store.Store
	row *store.DeadLetterRow
}

func (m *deadLetterReplayStore) GetDeadLetter(context.Context, string) (*store.DeadLetterRow, error) {
	return m.row, nil
}

// TestDeadLetterReplay_DuplicateIsIdempotent 原 outbox.id 已存在（1062）时重放
// 返回成功、写 ops_replay 审计，不映射为 503（OR20 ④ 原 ID 幂等键）。
func TestDeadLetterReplay_DuplicateIsIdempotent(t *testing.T) {
	recorded := testutil.ObserverLogger(t)
	st := &deadLetterReplayStore{row: &store.DeadLetterRow{
		ID:         "DL-1",
		OriginalID: "EVENT-1",
		EventType:  "UserNameChanged",
		Payload:    []byte(`{"event_id":"EVENT-1"}`),
	}}
	svc := service.NewDeadLetterService(st, func(context.Context, func(*sql.Tx) error) error {
		return &mysql.MySQLError{Number: 1062, Message: "Duplicate entry"}
	}, "user-events")

	require.NoError(t, svc.Replay(context.Background(), "DL-1", "ROOT-1"))
	audits := recorded.FilterMessage("audit").All()
	require.Len(t, audits, 1)
	fields := audits[0].ContextMap()
	assert.Equal(t, "ops_replay", fields["action"])
	assert.Equal(t, "success", fields["result"])
	assert.Equal(t, "EVENT-1", fields["event_id"])
}
