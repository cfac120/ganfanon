package store

import (
	"errors"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
)

func TestBatchProductAndSkuReads(t *testing.T) {
	s, _, mock := newTestStore(t)
	now := time.Now()
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, category_id, name, description, pattern, status, featured, created_at, updated_at FROM products WHERE id IN (?,?)")).
		WithArgs("p-1", "p-2").
		WillReturnRows(sqlmock.NewRows(productTestCols).AddRow("p-1", "c-1", "n", nil, "pat", "on_sale", false, now, now))
	products, err := s.GetProductsByIDs(t.Context(), []string{"p-1", "p-2"})
	require.NoError(t, err)
	require.Equal(t, "pat", products["p-1"].Pattern)

	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, product_id, shape_code, size_label, specs, base_price, moq, created_at, updated_at FROM skus WHERE id IN (?,?)")).
		WithArgs("s-1", "s-2").
		WillReturnRows(sqlmock.NewRows(skuTestCols).AddRow("s-1", "p-1", "plates", "10in", nil, "5.00", 1, now, now))
	skus, err := s.GetSkusByIDs(t.Context(), []string{"s-1", "s-2"})
	require.NoError(t, err)
	require.Equal(t, "p-1", skus["s-1"].ProductID)
}

func TestBatchProductAndMediaLists(t *testing.T) {
	s, _, mock := newTestStore(t)
	now := time.Now()
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, product_id, shape_code, size_label, specs, base_price, moq, created_at, updated_at FROM skus WHERE product_id IN (?,?) ORDER BY product_id ASC, created_at ASC, id ASC")).
		WithArgs("p-1", "p-2").
		WillReturnRows(sqlmock.NewRows(skuTestCols).AddRow("s-1", "p-1", "plates", "10in", nil, "5.00", 1, now, now))
	skus, err := s.ListSkusByProducts(t.Context(), []string{"p-1", "p-2"})
	require.NoError(t, err)
	require.Len(t, skus["p-1"], 1)

	mock.ExpectQuery(regexp.QuoteMeta("SELECT object_key, bucket, product_id, kind, presigned_by, thumbnail_object_key, detail_object_key, usable, judged_at, cleanup_claimed_at, created_at FROM media WHERE product_id IN (?,?) AND usable = 1 ORDER BY product_id ASC, judged_at ASC, object_key ASC")).
		WithArgs("p-1", "p-2").
		WillReturnRows(sqlmock.NewRows(mediaTestCols).AddRow("k-1", "product-media", "p-1", "gallery", nil, "card.webp", nil, true, now, nil, now))
	media, err := s.ListUsableMediaByProducts(t.Context(), []string{"p-1", "p-2"})
	require.NoError(t, err)
	require.Equal(t, "k-1", media["p-1"][0].ObjectKey)
}

func TestBatchReads_EmptyInputDoesNotQuery(t *testing.T) {
	s, _, _ := newTestStore(t)
	products, err := s.GetProductsByIDs(t.Context(), nil)
	require.NoError(t, err)
	require.Empty(t, products)
	skus, err := s.GetSkusByIDs(t.Context(), nil)
	require.NoError(t, err)
	require.Empty(t, skus)
	skuLists, err := s.ListSkusByProducts(t.Context(), nil)
	require.NoError(t, err)
	require.Empty(t, skuLists)
	media, err := s.ListUsableMediaByProducts(t.Context(), nil)
	require.NoError(t, err)
	require.Empty(t, media)
}

func TestBatchReads_QueryErrors(t *testing.T) {
	tests := []struct {
		name, query, arg string
		call             func(Store) error
	}{
		{name: "products", arg: "p-1", query: "SELECT id, category_id, name, description, pattern, status, featured, created_at, updated_at FROM products WHERE id IN (?)", call: func(s Store) error {
			_, err := s.GetProductsByIDs(t.Context(), []string{"p-1"})
			return err
		}},
		{name: "skus", arg: "s-1", query: "SELECT id, product_id, shape_code, size_label, specs, base_price, moq, created_at, updated_at FROM skus WHERE id IN (?)", call: func(s Store) error {
			_, err := s.GetSkusByIDs(t.Context(), []string{"s-1"})
			return err
		}},
		{name: "sku lists", arg: "p-1", query: "SELECT id, product_id, shape_code, size_label, specs, base_price, moq, created_at, updated_at FROM skus WHERE product_id IN (?) ORDER BY product_id ASC, created_at ASC, id ASC", call: func(s Store) error {
			_, err := s.ListSkusByProducts(t.Context(), []string{"p-1"})
			return err
		}},
		{name: "media", arg: "p-1", query: "SELECT object_key, bucket, product_id, kind, presigned_by, thumbnail_object_key, detail_object_key, usable, judged_at, cleanup_claimed_at, created_at FROM media WHERE product_id IN (?) AND usable = 1 ORDER BY product_id ASC, judged_at ASC, object_key ASC", call: func(s Store) error {
			_, err := s.ListUsableMediaByProducts(t.Context(), []string{"p-1"})
			return err
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s, _, mock := newTestStore(t)
			mock.ExpectQuery(regexp.QuoteMeta(tc.query)).WithArgs(tc.arg).WillReturnError(errors.New("db down"))
			require.ErrorContains(t, tc.call(s), "db down")
		})
	}
}
