package store

import (
	"context"
	"fmt"

	"github.com/cfac120/ganfanon/pkg/db"

	"github.com/cfac120/ganfanon/services/product-svc/internal/product/model"
)

func stringIDs(values []string) []any {
	out := make([]any, len(values))
	for i, value := range values {
		out[i] = value
	}
	return out
}

func (s *mysqlStore) GetProductsByIDs(ctx context.Context, ids []string) (map[string]model.Product, error) {
	out := make(map[string]model.Product, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	clause, args, err := db.InClause("id", stringIDs(ids))
	if err != nil {
		return nil, fmt.Errorf("product store: batch products clause: %w", err)
	}
	rows, err := s.db.QueryContext(ctx, "SELECT "+productCols+" FROM products WHERE "+clause, args...)
	if err != nil {
		return nil, fmt.Errorf("product store: batch products: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var scanned []*model.Product
	if err := db.ScanRows(rows, &scanned); err != nil {
		return nil, fmt.Errorf("product store: scan batch products: %w", err)
	}
	for _, p := range scanned {
		out[p.ID] = *p
	}
	return out, nil
}

func (s *mysqlStore) GetSkusByIDs(ctx context.Context, ids []string) (map[string]model.Sku, error) {
	out := make(map[string]model.Sku, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	clause, args, err := db.InClause("id", stringIDs(ids))
	if err != nil {
		return nil, fmt.Errorf("product store: batch skus clause: %w", err)
	}
	rows, err := s.db.QueryContext(ctx, "SELECT "+skuCols+" FROM skus WHERE "+clause, args...)
	if err != nil {
		return nil, fmt.Errorf("product store: batch skus: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var scanned []*model.Sku
	if err := db.ScanRows(rows, &scanned); err != nil {
		return nil, fmt.Errorf("product store: scan batch skus: %w", err)
	}
	for _, sku := range scanned {
		out[sku.ID] = *sku
	}
	return out, nil
}

func (s *mysqlStore) ListSkusByProducts(ctx context.Context, ids []string) (map[string][]model.Sku, error) {
	out := make(map[string][]model.Sku, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	clause, args, err := db.InClause("product_id", stringIDs(ids))
	if err != nil {
		return nil, fmt.Errorf("product store: batch sku list clause: %w", err)
	}
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+skuCols+" FROM skus WHERE "+clause+" ORDER BY product_id ASC, created_at ASC, id ASC", args...)
	if err != nil {
		return nil, fmt.Errorf("product store: batch sku list: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var scanned []*model.Sku
	if err := db.ScanRows(rows, &scanned); err != nil {
		return nil, fmt.Errorf("product store: scan batch sku list: %w", err)
	}
	for _, sku := range scanned {
		out[sku.ProductID] = append(out[sku.ProductID], *sku)
	}
	return out, nil
}

func (s *mysqlStore) ListUsableMediaByProducts(ctx context.Context, ids []string) (map[string][]model.Media, error) {
	out := make(map[string][]model.Media, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	clause, args, err := db.InClause("product_id", stringIDs(ids))
	if err != nil {
		return nil, fmt.Errorf("product store: batch media clause: %w", err)
	}
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+mediaCols+" FROM media WHERE "+clause+" AND usable = 1 ORDER BY product_id ASC, judged_at ASC, object_key ASC", args...)
	if err != nil {
		return nil, fmt.Errorf("product store: batch media: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var scanned []*model.Media
	if err := db.ScanRows(rows, &scanned); err != nil {
		return nil, fmt.Errorf("product store: scan batch media: %w", err)
	}
	for _, media := range scanned {
		if media.ProductID == nil {
			continue
		}
		out[*media.ProductID] = append(out[*media.ProductID], *media)
	}
	return out, nil
}
