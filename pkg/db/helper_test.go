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

func TestInClause_Single(t *testing.T) {
	query, args, err := db.InClause("status", []any{"active"})
	require.NoError(t, err)
	assert.Equal(t, "status IN (?)", query)
	assert.Equal(t, []any{"active"}, args)
}

func TestInClause_Multiple(t *testing.T) {
	query, args, err := db.InClause("id", []any{1, 2, 3})
	require.NoError(t, err)
	assert.Equal(t, "id IN (?,?,?)", query)
	assert.Equal(t, []any{1, 2, 3}, args)
	assert.Len(t, args, 3)
}

func TestInClause_Empty(t *testing.T) {
	query, args, err := db.InClause("id", []any{})
	assert.Error(t, err)
	assert.Empty(t, query)
	assert.Nil(t, args)
}

func TestInClause_MixedTypes(t *testing.T) {
	query, args, err := db.InClause("x", []any{1, "two", 3.0})
	require.NoError(t, err)
	assert.Contains(t, query, "x IN (?,?,?)")
	assert.Len(t, args, 3)
}
