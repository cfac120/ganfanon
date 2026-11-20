package product

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cfac120/ganfanon/services/product-svc/internal/coupon"
	"github.com/cfac120/ganfanon/services/product-svc/internal/product/model"
	"github.com/cfac120/ganfanon/services/product-svc/internal/product/store"
)

type countingProductStore struct {
	store.Store
	products   []model.Product
	skus       []model.Sku
	categories []model.Category
	media      []model.Media
	calls      map[string]int
}

func (c *countingProductStore) inc(name string) { c.calls[name]++ }
func (c *countingProductStore) ListProducts(ctx context.Context, q store.ProductQuery) ([]model.Product, int64, error) {
	return c.products, int64(len(c.products)), nil
}
func (c *countingProductStore) ListSkusByProduct(ctx context.Context, productID string) ([]model.Sku, error) {
	c.inc("list_skus")
	return c.skus, nil
}
func (c *countingProductStore) ListSkusByProducts(ctx context.Context, ids []string) (map[string][]model.Sku, error) {
	c.inc("batch_skus")
	out := make(map[string][]model.Sku, len(ids))
	for _, sku := range c.skus {
		out[sku.ProductID] = append(out[sku.ProductID], sku)
	}
	return out, nil
}
func (c *countingProductStore) ListUsableMediaByProduct(ctx context.Context, productID string) ([]model.Media, error) {
	c.inc("media")
	return c.media, nil
}
func (c *countingProductStore) ListUsableMediaByProducts(ctx context.Context, ids []string) (map[string][]model.Media, error) {
	c.inc("batch_media")
	return map[string][]model.Media{}, nil
}
func (c *countingProductStore) ListCategories(ctx context.Context) ([]model.Category, error) {
	c.inc("categories")
	return c.categories, nil
}
func (c *countingProductStore) GetRegionCoefficients(ctx context.Context) (map[int8]string, error) {
	c.inc("regions")
	return map[int8]string{1: "1.00"}, nil
}
func (c *countingProductStore) GetQualityCoefficients(ctx context.Context) (map[int8]string, error) {
	c.inc("qualities")
	return map[int8]string{1: "1.00"}, nil
}
func (c *countingProductStore) GetSku(ctx context.Context, id string) (*model.Sku, error) {
	c.inc("get_sku")
	for _, sku := range c.skus {
		if sku.ID == id {
			copy := sku
			return &copy, nil
		}
	}
	return nil, store.ErrNotFound
}
func (c *countingProductStore) GetSkusByIDs(ctx context.Context, ids []string) (map[string]model.Sku, error) {
	c.inc("batch_get_sku")
	out := make(map[string]model.Sku, len(c.skus))
	for _, sku := range c.skus {
		out[sku.ID] = sku
	}
	return out, nil
}
func (c *countingProductStore) GetProduct(ctx context.Context, id string) (*model.Product, error) {
	c.inc("get_product")
	for _, p := range c.products {
		if p.ID == id {
			copy := p
			return &copy, nil
		}
	}
	return nil, store.ErrNotFound
}
func (c *countingProductStore) GetProductsByIDs(ctx context.Context, ids []string) (map[string]model.Product, error) {
	c.inc("batch_get_product")
	out := make(map[string]model.Product, len(c.products))
	for _, p := range c.products {
		out[p.ID] = p
	}
	return out, nil
}

func newCountingProductService(t *testing.T, store *countingProductStore) *Service {
	t.Helper()
	store.calls = map[string]int{}
	return NewService(Deps{Store: store, RegionDefault: 1, Loc: mustLoc(t), S3: &fakeObjects{objects: map[string][]byte{}}})
}

func countingProductFixture() *countingProductStore {
	p1 := model.Product{ID: "p-1", CategoryID: "c-1", Name: "one", Pattern: "pat", Status: model.StatusOnSale}
	p2 := model.Product{ID: "p-2", CategoryID: "c-1", Name: "two", Pattern: "pat", Status: model.StatusOnSale}
	return &countingProductStore{
		products: []model.Product{p1, p2},
		skus: []model.Sku{
			{ID: "s-1", ProductID: "p-1", ShapeCode: "plates", BasePrice: "10.00", Moq: 1},
			{ID: "s-2", ProductID: "p-1", ShapeCode: "bowls", BasePrice: "5.00", Moq: 1},
			{ID: "s-3", ProductID: "p-2", ShapeCode: "set", BasePrice: "8.00", Moq: 1},
		},
		categories: []model.Category{{ID: "c-1", Code: "bone-china", NameI18N: `{"en":"Bone China"}`}},
	}
}

func TestListProducts_BatchesDependentReads(t *testing.T) {
	fs := countingProductFixture()
	s := newCountingProductService(t, fs)
	resp, err := s.ListProducts(t.Context(), ListProductsQuery{Page: 1, PageSize: 20})
	require.NoError(t, err)
	require.Len(t, resp.Items, 2)
	require.Equal(t, 1, fs.calls["list_skus"]+fs.calls["batch_skus"], "SKU 只能批量读取一次")
	require.Equal(t, 1, fs.calls["media"]+fs.calls["batch_media"], "媒体只能批量读取一次")
	require.Equal(t, 1, fs.calls["categories"])
	require.Equal(t, 1, fs.calls["regions"])
	require.Equal(t, 1, fs.calls["qualities"])
}

func TestPriceCouponLines_BatchesDependentReads(t *testing.T) {
	fs := countingProductFixture()
	s := newCountingProductService(t, fs)
	items := []coupon.SkuQty{
		{SKUID: "s-1", Qty: 1, OriginalPrice: "10.00"},
		{SKUID: "s-2", Qty: 2, OriginalPrice: "5.00"},
		{SKUID: "s-3", Qty: 3, OriginalPrice: "8.00"},
	}
	lines, err := s.PriceCouponLines(t.Context(), items)
	require.NoError(t, err)
	require.Len(t, lines, 3)
	require.Equal(t, 1, fs.calls["get_sku"]+fs.calls["batch_get_sku"])
	require.Equal(t, 1, fs.calls["get_product"]+fs.calls["batch_get_product"])
	require.Equal(t, 1, fs.calls["categories"])
	require.Zero(t, fs.calls["regions"], "价格快照入参不再需要读取区域系数")
	require.Zero(t, fs.calls["qualities"], "价格快照入参不再需要读取质量系数")
}
