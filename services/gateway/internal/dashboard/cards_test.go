package dashboard

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCardEntries_MatchCardSetSlots 锁定登记表与 CardSet 槽位一一对应，且顺序即展示顺序。
func TestCardEntries_MatchCardSetSlots(t *testing.T) {
	cs := CardSet{
		Order: json.RawMessage(`"o"`), User: json.RawMessage(`"u"`), Product: json.RawMessage(`"p"`),
		Payment: json.RawMessage(`"m"`), Sourcing: json.RawMessage(`"s"`),
		OrderError: &CardError{Code: 1}, UserError: &CardError{Code: 2}, ProductError: &CardError{Code: 3},
		PaymentError: &CardError{Code: 4}, SourcingError: &CardError{Code: 5},
	}
	names := []string{"order", "user", "product", "payment", "sourcing"}
	raws := []json.RawMessage{cs.Order, cs.User, cs.Product, cs.Payment, cs.Sourcing}
	errs := []*CardError{cs.OrderError, cs.UserError, cs.ProductError, cs.PaymentError, cs.SourcingError}

	require.Len(t, CardEntries, len(names))
	for i, card := range CardEntries {
		assert.Equal(t, names[i], card.Name)
		assert.Equal(t, raws[i], card.Raw(cs), card.Name)
		assert.Same(t, errs[i], card.Error(cs), card.Name)
	}
}
