package product

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"image"
	"image/jpeg"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/testutil"
	userv1 "github.com/cfac120/ganfanon/proto/gen/go/user/v1"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/cfac120/ganfanon/services/product-svc/internal/coupon"
	cmodel "github.com/cfac120/ganfanon/services/product-svc/internal/coupon/model"
	cstore "github.com/cfac120/ganfanon/services/product-svc/internal/coupon/store"
	"github.com/cfac120/ganfanon/services/product-svc/internal/product/model"
	"github.com/cfac120/ganfanon/services/product-svc/internal/product/store"
)

// --- 假实现 ---

type fakeProductStore struct {
	store.Store
	product     *model.Product
	products    []model.Product
	skus        []model.Sku
	categories  []model.Category
	regions     map[int8]string
	qualities   map[int8]string
	media       []model.Media
	mediaByKey  *model.Media
	stats       store.ProductStats
	insertErr   error
	updateErr   error
	updateCalls int
	deleteErr   error
	judgedOK    bool
	detailOld   *model.Media
	lockErr     error
	mediaErr    error

	// 24h 未回流清理（PR5 任务 C / §9.2 该行）。
	cleanupCandidates []model.Media
	cleanupListErr    error
	claimOK           bool
	claimErr          error
	claimCalls        []string
	clearedClaims     []string
	clearErr          error
	deletedRows       []string
}

func (f *fakeProductStore) GetProduct(ctx context.Context, id string) (*model.Product, error) {
	if f.product == nil || f.product.ID != id {
		return nil, store.ErrNotFound
	}
	return f.product, nil
}
func (f *fakeProductStore) ListProducts(ctx context.Context, q store.ProductQuery) ([]model.Product, int64, error) {
	return f.products, int64(len(f.products)), nil
}
func (f *fakeProductStore) ListAdminProducts(ctx context.Context, q store.ProductQuery) ([]model.Product, int64, error) {
	return f.products, int64(len(f.products)), nil
}
func (f *fakeProductStore) CreateProductTx(ctx context.Context, tx *sql.Tx, p model.Product, skus []model.Sku) error {
	if f.insertErr == nil {
		f.product = &p
		f.skus = skus
	}
	return f.insertErr
}
func (f *fakeProductStore) UpdateProductTx(ctx context.Context, tx *sql.Tx, p model.Product, skus []model.Sku) error {
	f.updateCalls++
	f.product = &p
	f.skus = skus
	return f.updateErr
}
func (f *fakeProductStore) DeleteProductTx(ctx context.Context, tx *sql.Tx, productID string) error {
	return f.deleteErr
}
func (f *fakeProductStore) GetSku(ctx context.Context, skuID string) (*model.Sku, error) {
	for i := range f.skus {
		if f.skus[i].ID == skuID {
			return &f.skus[i], nil
		}
	}
	return nil, store.ErrNotFound
}
func (f *fakeProductStore) ListSkusByProduct(ctx context.Context, productID string) ([]model.Sku, error) {
	return f.skus, nil
}
func (f *fakeProductStore) ListSkusByProducts(ctx context.Context, productIDs []string) (map[string][]model.Sku, error) {
	out := make(map[string][]model.Sku, len(productIDs))
	for _, id := range productIDs {
		for _, sku := range f.skus {
			if sku.ProductID == id {
				out[id] = append(out[id], sku)
			}
		}
	}
	return out, nil
}
func (f *fakeProductStore) GetSkusByIDs(ctx context.Context, ids []string) (map[string]model.Sku, error) {
	out := make(map[string]model.Sku, len(ids))
	for _, id := range ids {
		for _, sku := range f.skus {
			if sku.ID == id {
				out[id] = sku
			}
		}
	}
	return out, nil
}
func (f *fakeProductStore) GetProductsByIDs(ctx context.Context, ids []string) (map[string]model.Product, error) {
	out := make(map[string]model.Product, len(ids))
	for _, id := range ids {
		if f.product != nil && f.product.ID == id {
			out[id] = *f.product
		}
	}
	return out, nil
}
func (f *fakeProductStore) ListUsableMediaByProducts(ctx context.Context, productIDs []string) (map[string][]model.Media, error) {
	if f.mediaErr != nil {
		return nil, f.mediaErr
	}
	out := make(map[string][]model.Media, len(productIDs))
	for _, id := range productIDs {
		out[id] = append(out[id], f.media...)
	}
	return out, nil
}
func (f *fakeProductStore) ListCategories(ctx context.Context) ([]model.Category, error) {
	return f.categories, nil
}
func (f *fakeProductStore) GetCategoryByCode(ctx context.Context, code string) (*model.Category, error) {
	for i := range f.categories {
		if f.categories[i].Code == code {
			return &f.categories[i], nil
		}
	}
	return nil, store.ErrNotFound
}
func (f *fakeProductStore) GetRegionCoefficients(ctx context.Context) (map[int8]string, error) {
	return f.regions, nil
}
func (f *fakeProductStore) GetQualityCoefficients(ctx context.Context) (map[int8]string, error) {
	return f.qualities, nil
}
func (f *fakeProductStore) ListMediaByProductAll(ctx context.Context, productID string) ([]model.Media, error) {
	return f.media, nil
}
func (f *fakeProductStore) ListUsableMediaByProduct(ctx context.Context, productID string) ([]model.Media, error) {
	if f.mediaErr != nil {
		return nil, f.mediaErr
	}
	return f.media, nil
}
func (f *fakeProductStore) ListPromotionCards(ctx context.Context, limit int) ([]model.Media, error) {
	return f.media, nil
}
func (f *fakeProductStore) GetMediaByObjectKey(ctx context.Context, objectKey string) (*model.Media, error) {
	if f.mediaByKey == nil {
		return nil, store.ErrNotFound
	}
	return f.mediaByKey, nil
}
func (f *fakeProductStore) InsertMediaTx(ctx context.Context, tx *sql.Tx, m model.Media) error {
	if f.insertErr != nil {
		return f.insertErr
	}
	f.mediaByKey = &m
	return nil
}
func (f *fakeProductStore) UpdateMediaRejectedTx(ctx context.Context, tx *sql.Tx, objectKey string, now time.Time) (bool, error) {
	if f.judgedOK {
		f.mediaByKey.Usable = false
		jt := now
		f.mediaByKey.JudgedAt = &jt
	}
	return f.judgedOK, nil
}
func (f *fakeProductStore) UpdateMediaJudgedTx(ctx context.Context, tx *sql.Tx, m model.Media, now time.Time) (bool, error) {
	if f.judgedOK {
		f.mediaByKey.Usable = true
		jt := now
		f.mediaByKey.JudgedAt = &jt
		f.mediaByKey.ThumbnailObjectKey = m.ThumbnailObjectKey
		f.mediaByKey.DetailObjectKey = m.DetailObjectKey
	}
	return f.judgedOK, nil
}
func (f *fakeProductStore) GetDetailMediaForUpdateTx(ctx context.Context, tx *sql.Tx, productID, newObjectKey string) (*model.Media, error) {
	return f.detailOld, nil
}
func (f *fakeProductStore) DeleteMediaTx(ctx context.Context, tx *sql.Tx, objectKey string) error {
	if f.deleteErr != nil {
		return f.deleteErr
	}
	f.deletedRows = append(f.deletedRows, objectKey)
	if f.mediaByKey != nil && f.mediaByKey.ObjectKey == objectKey {
		f.mediaByKey = nil
	}
	return nil
}
func (f *fakeProductStore) LockProductTx(ctx context.Context, tx *sql.Tx, productID string) error {
	return f.lockErr
}
func (f *fakeProductStore) GetProductStats(ctx context.Context, start, end *time.Time, topN int) (store.ProductStats, error) {
	return f.stats, nil
}

type fakeUser struct {
	UserReader
	contacts []*userv1.UserContact
	err      error
}

func (f *fakeUser) ListUsersByIDs(ctx context.Context, ids []string) ([]*userv1.UserContact, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.contacts, nil
}

type fakeObjects struct {
	objectStore
	objects    map[string][]byte // key → data
	headErr    error
	getErr     error
	presignErr error
	ctype      string // HeadObject 返回的 Content-Type（空 = image/jpeg）
	deleted    []string
	puts       []string
	deleteErrs map[string]error // key → DeleteObject 注入错误（PR5 清理失败分支）
}

// s3NotFoundErr 模拟真实 MediaClient 对「对象不存在」的返回（HeadObject → *types.NotFound、
// GetObject → *types.NoSuchKey）。测试统一用 NoSuchKey：其 Message 为导出字段可赋值，
// Error() 不会 nil 解引用（NotFound 的 message 未导出，零值构造后取 Error() 会 panic）。
// 二者均被 IsObjectNotFound 识别为「复核不通过」，与传输 / 5xx 瞬态故障分流（§9.2 / GC39）。
func s3NotFoundErr(op string) error {
	return fmt.Errorf("media client: %s: %w", op, &types.NoSuchKey{Message: aws.String("no such key")})
}

func (f *fakeObjects) HeadObject(ctx context.Context, bucket, key string) (int64, string, error) {
	if f.headErr != nil {
		return 0, "", f.headErr
	}
	data, ok := f.objects[key]
	if !ok {
		return 0, "", s3NotFoundErr("head")
	}
	ct := f.ctype
	if ct == "" {
		ct = "image/jpeg"
	}
	return int64(len(data)), ct, nil
}
func (f *fakeObjects) GetObject(ctx context.Context, bucket, key string) ([]byte, string, error) {
	if f.getErr != nil {
		return nil, "", f.getErr
	}
	data, ok := f.objects[key]
	if !ok {
		return nil, "", s3NotFoundErr("get")
	}
	return data, "image/jpeg", nil
}
func (f *fakeObjects) PutObject(ctx context.Context, bucket, key, contentType string, data []byte) error {
	f.objects[key] = data
	f.puts = append(f.puts, key)
	return nil
}
func (f *fakeObjects) DeleteObject(ctx context.Context, bucket, key string) error {
	f.deleted = append(f.deleted, key)
	if err, ok := f.deleteErrs[key]; ok {
		return err
	}
	return nil
}
func (f *fakeObjects) PresignPut(ctx context.Context, bucket, key, contentType string, ttl time.Duration) (string, error) {
	if f.presignErr != nil {
		return "", f.presignErr
	}
	return "https://s3.example/" + key + "?X-Amz-Signature=x", nil
}
func (f *fakeObjects) PublicURL(objectKey string) string {
	return "https://s3.example/" + objectKey
}

type fakeCounter struct {
	CouponCounter
	n   int
	err error
}

func (f *fakeCounter) CountAvailableForProduct(ctx context.Context, customerID, categoryCode, pattern string) (int, error) {
	return f.n, f.err
}

var fixedNow = time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)

func newTestService(t *testing.T, fs *fakeProductStore, opts ...func(*Deps)) *Service {
	t.Helper()
	testutil.ObserverLogger(t)
	mr := miniredis.RunT(t)
	d := Deps{
		Store: fs, RDB: redis.NewClient(&redis.Options{Addr: mr.Addr()}),
		Tx:            func(ctx context.Context, fn func(tx *sql.Tx) error) error { return fn(nil) },
		RegionDefault: 1,
		Loc:           mustLoc(t),
		Now:           func() time.Time { return fixedNow },
		S3:            &fakeObjects{objects: map[string][]byte{}},
	}
	for _, o := range opts {
		o(&d)
	}
	s := NewService(d)
	t.Cleanup(func() { _ = d.RDB.Close() })
	return s
}

func mustLoc(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Asia/Shanghai")
	require.NoError(t, err)
	return loc
}

func seedStore() *fakeProductStore {
	return &fakeProductStore{
		categories: []model.Category{{ID: "c-1", Code: "bone-china", NameI18N: `{"en":"Bone China","zh":"骨瓷"}`}},
		regions:    map[int8]string{1: "1.00", 2: "1.05"},
		qualities:  map[int8]string{0: "0.95", 1: "1.00", 2: "1.05", 3: "1.10", 4: "1.15", 5: "1.20"},
		product:    &model.Product{ID: "p-1", CategoryID: "c-1", Name: "牡丹", Pattern: "blue-peony", Status: model.StatusOnSale, CreatedAt: fixedNow, UpdatedAt: fixedNow},
		products:   []model.Product{{ID: "p-1", CategoryID: "c-1", Name: "牡丹", Pattern: "blue-peony", Status: model.StatusOnSale, CreatedAt: fixedNow, UpdatedAt: fixedNow}},
		skus: []model.Sku{
			{ID: "s-1", ProductID: "p-1", ShapeCode: "plates", SizeLabel: "10.5\"", BasePrice: "10.00", Moq: 100},
			{ID: "s-2", ProductID: "p-1", ShapeCode: "bowls", SizeLabel: "850ml", BasePrice: "5.00", Moq: 50},
		},
	}
}

func createReq() CreateProductReq {
	return CreateProductReq{
		Name: "牡丹", Category: "bone-china", Pattern: "blue-peony",
		Skus: []SkuInput{{ShapeCode: "plates", SizeLabel: "10.5\"", BasePrice: "10.00", Moq: 100}},
	}
}

// --- 计价 ---

// TestDisplayPrice_QualityAndRegion 锁 PR23 六系数（0.95+0.05×level）× 区域基准 1.00 表驱动。
func TestDisplayPrice_QualityAndRegion(t *testing.T) {
	fs := seedStore()
	s := newTestService(t, fs)
	cases := []struct {
		quality uint32
		want    string
	}{
		{0, "9.50"}, {1, "10.00"}, {2, "10.50"}, {3, "11.00"}, {4, "11.50"}, {5, "12.00"},
	}
	for _, tc := range cases {
		got, err := s.displayPrice(t.Context(), "10.00", 1, tc.quality)
		require.NoError(t, err)
		require.Equal(t, tc.want, got, "quality=%d", tc.quality)
	}
	// 区域 2（1.05）× 质量 1 → 10.50
	got, err := s.displayPrice(t.Context(), "10.00", 2, 1)
	require.NoError(t, err)
	require.Equal(t, "10.50", got)
}

// TestDisplayPrice_RoundsHalfUp 锁 GC26 四舍五入到分（half-up）。
func TestDisplayPrice_RoundsHalfUp(t *testing.T) {
	s := newTestService(t, seedStore())
	got, err := s.displayPrice(t.Context(), "10.005", 1, 1)
	require.NoError(t, err)
	require.Equal(t, "10.01", got)
}

// --- 产品 CRUD ---

func TestCreateProduct_RejectsZeroPrice(t *testing.T) {
	s := newTestService(t, seedStore())
	req := createReq()
	req.Skus[0].BasePrice = "0"
	_, err := s.CreateProduct(t.Context(), req)
	require.ErrorIs(t, err, apperr.ErrInvalidParam)

	req.Skus[0].BasePrice = "-1.00"
	_, err = s.CreateProduct(t.Context(), req)
	require.ErrorIs(t, err, apperr.ErrInvalidParam)
}

func TestUpdateProduct_SameValueNoAudit(t *testing.T) {
	fs := seedStore()
	s := newTestService(t, fs)
	obs := testutil.ObserverLogger(t)
	// 与 seedStore 夹具同构的请求（两 SKU 同序同值）
	req := createReq()
	req.Skus = []SkuInput{
		{ShapeCode: "plates", SizeLabel: "10.5\"", BasePrice: "10.00", Moq: 100},
		{ShapeCode: "bowls", SizeLabel: "850ml", BasePrice: "5.00", Moq: 50},
	}
	_, err := s.UpdateProduct(t.Context(), "p-1", req)
	require.NoError(t, err)
	require.Equal(t, 0, obs.FilterMessageSnippet("audit").Len(), "同值编辑不写审计")
}

func TestSetProductStatus_DraftNotSettable(t *testing.T) {
	s := newTestService(t, seedStore())
	_, err := s.SetProductStatus(t.Context(), "p-1", "draft")
	require.ErrorIs(t, err, apperr.ErrInvalidParam)
}

func TestSetProductStatus_SameValueNoAudit(t *testing.T) {
	fs := seedStore()
	s := newTestService(t, fs)
	obs := testutil.ObserverLogger(t)
	_, err := s.SetProductStatus(t.Context(), "p-1", "on_sale")
	require.NoError(t, err)
	require.Equal(t, 0, obs.FilterMessageSnippet("audit").Len())
}

// --- 浏览 ---

func TestListProducts_PriceFromMinOfSkus(t *testing.T) {
	fs := seedStore()
	fs.media = []model.Media{{ObjectKey: "product-media/p-1/k1.jpg", Bucket: "product-media", Kind: model.KindGallery, Usable: true,
		ThumbnailObjectKey: strp("product-media/p-1/k1.card.webp"), JudgedAt: &fixedNow}}
	s := newTestService(t, fs)

	resp, err := s.ListProducts(t.Context(), ListProductsQuery{Page: 1, PageSize: 20})
	require.NoError(t, err)
	require.Len(t, resp.Items, 1)
	require.Equal(t, "5.00", resp.Items[0].PriceFrom, "price_from = min(SKU 展示价)")
	require.Equal(t, "https://s3.example/product-media/p-1/k1.card.webp", *resp.Items[0].ThumbnailURL)
}

func TestListCategories_UserSvcDownFallsBackEn(t *testing.T) {
	fs := seedStore()
	s := newTestService(t, fs, func(d *Deps) {
		d.UserClient = &fakeUser{err: apperr.ErrServiceUnavailable}
	})
	items, err := s.ListCategories(t.Context(), "u-1")
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Equal(t, "Bone China", items[0].Name, "Unavailable 回退 en（fail-open）")
}

func TestListCategories_LanguageFromUser(t *testing.T) {
	fs := seedStore()
	s := newTestService(t, fs, func(d *Deps) {
		d.UserClient = &fakeUser{contacts: []*userv1.UserContact{{UserId: "u-1", Language: "zh"}}}
	})
	items, err := s.ListCategories(t.Context(), "u-1")
	require.NoError(t, err)
	require.Equal(t, "骨瓷", items[0].Name)
}

// --- gRPC 承载 ---

func TestGetSkuSnapshot_NotOnSaleFailedPrecondition(t *testing.T) {
	fs := seedStore()
	fs.product.Status = model.StatusOffShelf
	s := newTestService(t, fs)
	_, err := s.GetSkuSnapshot(t.Context(), "s-1")
	require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	require.ErrorContains(t, err, "product is not on sale")
}

func TestGetSkuSnapshot_Spec(t *testing.T) {
	s := newTestService(t, seedStore())
	snap, err := s.GetSkuSnapshot(t.Context(), "s-1")
	require.NoError(t, err)
	require.Equal(t, "Plates / 10.5\"", snap.Spec)
	require.Equal(t, "bone-china", snap.Category)
}

func TestGetProductDetail_NotOnSaleNotFound(t *testing.T) {
	fs := seedStore()
	fs.product.Status = model.StatusDraft
	s := newTestService(t, fs)
	_, err := s.GetProductDetail(t.Context(), 1, 1, "p-1", "")
	require.ErrorIs(t, err, apperr.ErrNotFound, "公开浏览不暴露非在售商品")
}

func TestGetProductDetail_AvailableCouponCount(t *testing.T) {
	fs := seedStore()
	s := newTestService(t, fs, func(d *Deps) { d.CouponCounter = &fakeCounter{n: 2} })
	detail, err := s.GetProductDetail(t.Context(), 1, 1, "p-1", "c-1")
	require.NoError(t, err)
	require.NotNil(t, detail.AvailableCouponCount)
	require.Equal(t, 2, *detail.AvailableCouponCount)

	detail, err = s.GetProductDetail(t.Context(), 1, 1, "p-1", "")
	require.NoError(t, err)
	require.Nil(t, detail.AvailableCouponCount, "匿名 / 非 customer 为 null（SV102）")
}

// TestSetCouponCounter_WiresLateBoundPort 锁 main 的回填路径（§9.2 第 2 行：customer 登录态必返
// available_coupon_count）。未回填时恒 null——线上曾因 main 漏调而静默缺口。
func TestSetCouponCounter_WiresLateBoundPort(t *testing.T) {
	s := newTestService(t, seedStore())
	detail, err := s.GetProductDetail(t.Context(), 1, 1, "p-1", "c-1")
	require.NoError(t, err)
	require.Nil(t, detail.AvailableCouponCount, "未注入端口时无数据源")

	s.SetCouponCounter(&fakeCounter{n: 3})
	detail, err = s.GetProductDetail(t.Context(), 1, 1, "p-1", "c-1")
	require.NoError(t, err)
	require.NotNil(t, detail.AvailableCouponCount)
	require.Equal(t, 3, *detail.AvailableCouponCount, "回填后 customer 登录态必须回带计数")
}

func TestGetProductStats_NegativeTopN(t *testing.T) {
	s := newTestService(t, seedStore())
	_, err := s.GetProductStats(t.Context(), nil, nil, -1)
	require.ErrorIs(t, err, apperr.ErrInvalidParam)
}

// --- 媒体 ---

func TestPresignMedia_QuotaExceeded429(t *testing.T) {
	fs := seedStore()
	s := newTestService(t, fs)
	// 预置日计数 51（超 50）
	userID := "admin-1"
	day := fixedNow.In(mustLoc(t)).Format("2006-01-02")
	require.NoError(t, s.rdb.Set(t.Context(), "upload:presign:"+userID+":"+day, 51, time.Hour).Err())

	_, err := s.PresignMedia(t.Context(), userID, PresignMediaReq{Bucket: "product-media", ProductID: "p-1", Kind: "gallery", ContentType: "image/jpeg"})
	require.ErrorIs(t, err, apperr.ErrRateLimitExceeded)
}

func TestPresignMedia_ConcurrentLimitRollsBackBothCounters(t *testing.T) {
	fs := seedStore()
	s := newTestService(t, fs)
	userID := "admin-1"
	require.NoError(t, s.rdb.Set(t.Context(), "upload:presign_pend:"+userID, 5, time.Hour).Err())
	day := fixedNow.In(mustLoc(t)).Format("2006-01-02")
	require.NoError(t, s.rdb.Set(t.Context(), "upload:presign:"+userID+":"+day, 10, time.Hour).Err())

	_, err := s.PresignMedia(t.Context(), userID, PresignMediaReq{Bucket: "product-media", ProductID: "p-1", Kind: "gallery", ContentType: "image/jpeg"})
	require.ErrorIs(t, err, apperr.ErrRateLimitExceeded)

	pend, _ := s.rdb.Get(t.Context(), "upload:presign_pend:"+userID).Result()
	dayCount, _ := s.rdb.Get(t.Context(), "upload:presign:"+userID+":"+day).Result()
	require.Equal(t, "5", pend, "pend 回滚")
	require.Equal(t, "10", dayCount, "day 回滚（同脚本 DECR 两计数器）")
}

func TestSubmitMedia_RejectsMismatchedMetadata(t *testing.T) {
	fs := seedStore()
	s := newTestService(t, fs)
	fs.mediaByKey = &model.Media{ObjectKey: "k-1", Bucket: "product-media", ProductID: strp("p-1"), Kind: "gallery"}

	_, err := s.SubmitMedia(t.Context(), "admin-1", SubmitMediaReq{ObjectKey: "k-1", Bucket: "product-media", ProductID: "p-OTHER", Kind: "gallery"})
	require.ErrorIs(t, err, apperr.ErrInvalidParam)
}

func TestSubmitMedia_DuplicateJudgedSuccessAndFailureNoSideEffects(t *testing.T) {
	fs := seedStore()
	s := newTestService(t, fs)
	obs := testutil.ObserverLogger(t)
	judgedAt := fixedNow
	fs.mediaByKey = &model.Media{ObjectKey: "k-1", Bucket: "product-media", ProductID: strp("p-1"), Kind: "gallery",
		Usable: true, JudgedAt: &judgedAt, ThumbnailObjectKey: strp("k-1.card.webp")}

	resp, err := s.SubmitMedia(t.Context(), "admin-1", SubmitMediaReq{ObjectKey: "k-1", Bucket: "product-media", ProductID: "p-1", Kind: "gallery"})
	require.NoError(t, err)
	require.True(t, resp.Usable)
	require.Equal(t, 0, obs.FilterMessageSnippet("audit").Len(), "重复回流不写审计")
	// 快速路径不触发 HeadObject（fakeObjects.headErr 恒 nil、无 put 记录）

	_, err = s.SubmitMedia(t.Context(), "admin-1", SubmitMediaReq{ObjectKey: "k-1", Bucket: "product-media", ProductID: "p-OTHER", Kind: "gallery"})
	require.ErrorIs(t, err, apperr.ErrInvalidParam, "已判定行仍须先校验登记元数据")

	fs.mediaByKey.Usable = false
	_, err = s.SubmitMedia(t.Context(), "admin-1", SubmitMediaReq{ObjectKey: "k-1", Bucket: "product-media", ProductID: "p-1", Kind: "gallery"})
	require.ErrorIs(t, err, apperr.ErrInvalidParam, "失败判定重放不得变成 HTTP 200")
}

func TestSubmitMedia_DetailAspectRejected(t *testing.T) {
	fs := seedStore()
	s := newTestService(t, fs)
	fs.mediaByKey = &model.Media{ObjectKey: "k-1", Bucket: "product-media", ProductID: strp("p-1"), Kind: "detail"}
	fs.judgedOK = true
	fs.detailOld = nil
	// 1×1 jpeg（非 2:5）
	objs := &fakeObjects{objects: map[string][]byte{"k-1": onePixelJPEG()}}
	objs.objectStore = s.s3
	s.s3 = objs

	_, err := s.SubmitMedia(t.Context(), "admin-1", SubmitMediaReq{ObjectKey: "k-1", Bucket: "product-media", ProductID: "p-1", Kind: "detail"})
	require.ErrorIs(t, err, apperr.ErrInvalidParam, "2:5 不符 → 拒绝")
	require.Contains(t, objs.deleted, "k-1", "不合规 DeleteObject")
}

func TestSubmitMedia_DetailReplacesOldRow(t *testing.T) {
	fs := seedStore()
	s := newTestService(t, fs)
	fs.mediaByKey = &model.Media{ObjectKey: "k-new", Bucket: "product-media", ProductID: strp("p-1"), Kind: "detail"}
	fs.judgedOK = true
	fs.detailOld = &model.Media{ObjectKey: "k-old", Bucket: "product-media", ProductID: strp("p-1"), Kind: "detail",
		DetailObjectKey: strp("k-old.detail.webp")}
	// 400×1000 = 2:5 且宽 400 < 1200 → 拒绝。改用 1200×3000：
	objs := &fakeObjects{objects: map[string][]byte{"k-new": detailJPEG(1200, 3000)}}
	s.s3 = objs

	resp, err := s.SubmitMedia(t.Context(), "admin-1", SubmitMediaReq{ObjectKey: "k-new", Bucket: "product-media", ProductID: "p-1", Kind: "detail"})
	require.NoError(t, err)
	require.True(t, resp.Usable)
	require.Equal(t, "k-new.detail.webp", *resp.DetailObjectKey)
}

func TestSubmitMedia_CASLossReturnsExistingJudgement(t *testing.T) {
	fs := seedStore()
	s := newTestService(t, fs)
	fs.mediaByKey = &model.Media{ObjectKey: "k-1", Bucket: "product-media", ProductID: strp("p-1"), Kind: "gallery"}
	fs.judgedOK = false // CAS affected=0 → 并发败者
	objs := &fakeObjects{objects: map[string][]byte{"k-1": onePixelJPEG()}}
	s.s3 = objs
	obs := testutil.ObserverLogger(t)
	// 败者路径：重读登记行返回既有判定（这里重读返回未判定行——模拟既有判定需 judged 非空）
	judgedAt := fixedNow.Add(-time.Minute)
	fs.mediaByKey.JudgedAt = &judgedAt
	fs.mediaByKey.Usable = true
	fs.mediaByKey.ThumbnailObjectKey = strp("k-1.card.webp")

	resp, err := s.SubmitMedia(t.Context(), "admin-1", SubmitMediaReq{ObjectKey: "k-1", Bucket: "product-media", ProductID: "p-1", Kind: "gallery"})
	require.NoError(t, err)
	require.True(t, resp.Usable)
	require.Equal(t, "k-1.card.webp", *resp.ThumbnailObjectKey, "返回既有判定")
	require.Equal(t, 0, obs.FilterMessageSnippet("audit").Len(), "败者不写审计")
}

func TestSubmitMedia_CASWinOnFailurePathAlsoJudgesOnce(t *testing.T) {
	fs := seedStore()
	s := newTestService(t, fs)
	fs.mediaByKey = &model.Media{ObjectKey: "k-1", Bucket: "product-media", ProductID: strp("p-1"), Kind: "gallery"}
	fs.judgedOK = true
	objs := &fakeObjects{objects: map[string][]byte{}} // 对象不存在 → head 失败路径
	s.s3 = objs

	_, err := s.SubmitMedia(t.Context(), "admin-1", SubmitMediaReq{ObjectKey: "k-1", Bucket: "product-media", ProductID: "p-1", Kind: "gallery"})
	require.ErrorIs(t, err, apperr.ErrInvalidParam, "失败判定行写入后返回 400")
	require.NotNil(t, fs.mediaByKey.JudgedAt, "失败分支同款 CAS 写 judged_at（仅一次）")
}

// --- 行为发券判定 ---

func TestProcessOrderCompleted_MatrixAndMissingFields(t *testing.T) {
	now := fixedNow
	catScope := `["bone-china"]`
	tpl := cmodel.CouponTemplate{
		ID: "t-1", Name: "VIP", DiscountRate: "0.05",
		ValidFrom: now.Add(-time.Hour), ValidTo: now.Add(24 * time.Hour),
		ScheduleType: cmodel.ScheduleTypeNone, TriggerType: cmodel.TriggerTypeOrderCompleted,
		TargetScope: cmodel.TargetScopeAllCustomer, Enabled: true,
		CategoryScope: &catScope,
	}
	fs := &fakeCouponStoreTpl{templates: []cmodel.CouponTemplate{tpl}}
	s := newTestSvc(t, fs, &fakeClaimer{first: true})

	// 命中：品类 ∩ 花色 且 qty 合计 ≥ min_order_qty
	ev := coupon.OrderCompletedEvent{OrderID: "o-1", CustomerID: "c-1", RegionID: 1,
		Items: []coupon.OrderCompletedItem{{SkuID: "s-1", ProductID: "p-1", Category: "bone-china", Pattern: "pat", Qty: 20}}}
	ns, err := s.ProcessOrderCompleted(t.Context(), ev, "evt-1", "order.completed")
	require.NoError(t, err)
	require.Len(t, ns, 1)

	// 品类不命中 → 不发
	ev2 := ev
	ev2.Items = []coupon.OrderCompletedItem{{SkuID: "s-1", ProductID: "p-1", Category: "glass", Pattern: "pat", Qty: 20}}
	fs2 := &fakeCouponStoreTpl{templates: []cmodel.CouponTemplate{tpl}}
	s2 := newTestSvc(t, fs2, &fakeClaimer{first: true})
	ns, err = s2.ProcessOrderCompleted(t.Context(), ev2, "evt-2", "order.completed")
	require.NoError(t, err)
	require.Empty(t, ns)

	// 缺 items → error（GC16 重试入死信，不得降级全量发券）
	_, err = s2.ProcessOrderCompleted(t.Context(), coupon.OrderCompletedEvent{OrderID: "o-1", CustomerID: "c-1"}, "evt-3", "order.completed")
	require.Error(t, err)
}

type fakeCouponStoreTpl struct {
	cstore.Store
	templates []cmodel.CouponTemplate
}

func (f *fakeCouponStoreTpl) ListOrderTriggeredTemplates(ctx context.Context) ([]cmodel.CouponTemplate, error) {
	return f.templates, nil
}
func (f *fakeCouponStoreTpl) CountInstancesForUpdateTx(ctx context.Context, tx *sql.Tx, templateID string) (int64, error) {
	return 0, nil
}
func (f *fakeCouponStoreTpl) InsertInstanceTx(ctx context.Context, tx *sql.Tx, i cmodel.CouponInstance) error {
	return nil
}

func newTestSvc(t *testing.T, fs cstore.Store, claim coupon.EventClaimer) *coupon.Service {
	t.Helper()
	testutil.ObserverLogger(t)
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	return coupon.NewService(coupon.Deps{
		Store: fs, RDB: rdb, Claim: claim,
		Tx:  func(ctx context.Context, fn func(tx *sql.Tx) error) error { return fn(nil) },
		Now: func() time.Time { return fixedNow },
		Loc: mustLoc(t),
	})
}

type fakeClaimer struct {
	coupon.EventClaimer
	first bool
}

func (f *fakeClaimer) ClaimProcessed(ctx context.Context, tx *sql.Tx, eventID, eventType string) (bool, error) {
	return f.first, nil
}

func strp(s string) *string { return &s }

// onePixelJPEG 1×1 最小 JPEG（非 2:5，用于拒绝路径）。
func onePixelJPEG() []byte { return detailJPEG(1, 1) }

// detailJPEG 生成 w×h 纯色 JPEG（detail 2:5 校验用）。
func detailJPEG(w, h int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		panic(err)
	}
	return buf.Bytes()
}
