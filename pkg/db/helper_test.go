package db_test

import (
	"testing"

	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPaginate_Defaults(t *testing.T) {
	limit, offset, err := db.Paginate(0, 0)
	require.NoError(t, err)
	assert.Equal(t, 20, limit)
	assert.Equal(t, 0, offset)
}

func TestPaginate_Page2(t *testing.T) {
	limit, offset, err := db.Paginate(2, 10)
	require.NoError(t, err)
	// offset = (page-1) * pageSize = (2-1) * 10 = 10
	assert.Equal(t, 10, limit)
	assert.Equal(t, 10, offset)
}

func TestPaginate_MaxPageSize(t *testing.T) {
	limit, offset, err := db.Paginate(1, 100)
	require.NoError(t, err)
	assert.Equal(t, 100, limit)
	assert.Equal(t, 0, offset)
}

func TestPaginate_ExceedsMax(t *testing.T) {
	_, _, err := db.Paginate(1, 101)
	assert.Error(t, err)
}

func TestPaginate_NegativePage(t *testing.T) {
	_, _, err := db.Paginate(-1, 20)
	assert.Error(t, err)
}
