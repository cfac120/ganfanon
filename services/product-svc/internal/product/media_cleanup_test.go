package product

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/stretchr/testify/require"

	"github.com/cfac120/ganfanon/services/product-svc/internal/product/model"
)

// --- fake store 的清理端口实现（PR5 任务 C / §9.2 该行） ---

func (f *fakeProductStore) ListMediaCleanupCandidates(ctx context.Context, limit int) ([]model.Media, error) {
	if f.cleanupListErr != nil {
		return nil, f.cleanupListErr
	}
	return f.cleanupCandidates, nil
}

func (f *fakeProductStore) ClaimMediaCleanupTx(ctx context.Context, tx *sql.Tx, objectKey string) (bool, error) {
	if f.claimErr != nil {
		return false, f.claimErr
	}
	f.claimCalls = append(f.claimCalls, objectKey)
	return f.claimOK, nil
}

func (f *fakeProductStore) ClearMediaCleanupClaimTx(ctx context.Context, tx *sql.Tx, objectKey string) error {
	f.clearedClaims = append(f.clearedClaims, objectKey)
	return f.clearErr
}

// --- 清理编排 ---

// TestCleanupExpiredMedia_DeletesSourceAndDerived 锁清理范围：源对象 + thumbnail/detail 派生对象
// 全部 DeleteObject（未回流时派生键通常为 NULL，防御性处理），成功后删登记行。
func TestCleanupExpiredMedia_DeletesSourceAndDerived(t *testing.T) {
	thumb := "product-media/p-1/k.card.webp"
	detail := "product-media/p-1/k.detail.webp"
	fs := &fakeProductStore{
		claimOK: true,
		cleanupCandidates: []model.Media{{
			ObjectKey: "product-media/p-1/k.jpg", Bucket: model.BucketProductMedia,
			Kind: model.KindDetail, ThumbnailObjectKey: &thumb, DetailObjectKey: &detail,
		}},
	}
	objs := &fakeObjects{objects: map[string][]byte{}}
	s := newTestService(t, fs, func(d *Deps) { d.S3 = objs })

	cleaned, err := s.CleanupExpiredMedia(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, cleaned)
	require.Equal(t, []string{"product-media/p-1/k.jpg", thumb, detail}, objs.deleted,
		"源对象与派生对象都要删（PR7 / §9.2）")
	require.Equal(t, []string{"product-media/p-1/k.jpg"}, fs.deletedRows, "对象删除成功后才删登记行")
	require.Empty(t, fs.clearedClaims, "成功路径不清空认领")
}

// TestCleanupExpiredMedia_ObjectNotFound_TreatedAsSuccess 锁幂等：对象不存在按成功（不阻断删行）。
func TestCleanupExpiredMedia_ObjectNotFound_TreatedAsSuccess(t *testing.T) {
	fs := &fakeProductStore{
		claimOK: true,
		cleanupCandidates: []model.Media{{
			ObjectKey: "product-media/p-1/k.jpg", Bucket: model.BucketProductMedia, Kind: model.KindGallery,
		}},
	}
	objs := &fakeObjects{
		objects:    map[string][]byte{},
		deleteErrs: map[string]error{"product-media/p-1/k.jpg": s3NotFoundErr("delete")},
	}
	s := newTestService(t, fs, func(d *Deps) { d.S3 = objs })

	cleaned, err := s.CleanupExpiredMedia(t.Context())
	require.NoError(t, err, "对象不存在按成功（幂等），不产生错误")
	require.Equal(t, 1, cleaned)
	require.Equal(t, []string{"product-media/p-1/k.jpg"}, fs.deletedRows)
}

// TestCleanupExpiredMedia_DeleteFailure_KeepsRowAndClearsClaim 锁公开桶失败口径：
// DeleteObject 失败 → 保留登记行 + 清空本次认领待下轮重试，并返回聚合错误供 cron 记 WARN。
func TestCleanupExpiredMedia_DeleteFailure_KeepsRowAndClearsClaim(t *testing.T) {
	fs := &fakeProductStore{
		claimOK: true,
		cleanupCandidates: []model.Media{{
			ObjectKey: "product-media/p-1/k.jpg", Bucket: model.BucketProductMedia, Kind: model.KindGallery,
		}},
	}
	objs := &fakeObjects{
		objects:    map[string][]byte{},
		deleteErrs: map[string]error{"product-media/p-1/k.jpg": errors.New("s3: connection refused")},
	}
	s := newTestService(t, fs, func(d *Deps) { d.S3 = objs })

	cleaned, err := s.CleanupExpiredMedia(t.Context())
	require.Error(t, err, "失败必须返回聚合错误，不得静默伪装成功")
	require.Zero(t, cleaned)
	require.Empty(t, fs.deletedRows, "对象删除失败不得删登记行")
	require.Equal(t, []string{"product-media/p-1/k.jpg"}, fs.clearedClaims, "清空本次认领待下轮重试")
}

// TestCleanupExpiredMedia_NotClaimed_Skipped 锁多副本安全：CAS 认领失败（已被他副本认领）
// → 本轮跳过，不删对象、不删行。
func TestCleanupExpiredMedia_NotClaimed_Skipped(t *testing.T) {
	fs := &fakeProductStore{
		claimOK: false,
		cleanupCandidates: []model.Media{{
			ObjectKey: "product-media/p-1/k.jpg", Bucket: model.BucketProductMedia, Kind: model.KindGallery,
		}},
	}
	objs := &fakeObjects{objects: map[string][]byte{}}
	s := newTestService(t, fs, func(d *Deps) { d.S3 = objs })

	cleaned, err := s.CleanupExpiredMedia(t.Context())
	require.NoError(t, err)
	require.Zero(t, cleaned)
	require.Empty(t, objs.deleted, "未认领不得删对象")
	require.Empty(t, fs.deletedRows, "未认领不得删登记行")
}

// TestCleanupExpiredMedia_ContinuesAfterRowError 锁单行失败不阻断其余行（清理失败仅 WARN 的前提）。
func TestCleanupExpiredMedia_ContinuesAfterRowError(t *testing.T) {
	fs := &fakeProductStore{
		claimOK: true,
		cleanupCandidates: []model.Media{
			{ObjectKey: "product-media/p-1/a.jpg", Bucket: model.BucketProductMedia, Kind: model.KindGallery},
			{ObjectKey: "product-media/p-1/b.jpg", Bucket: model.BucketProductMedia, Kind: model.KindGallery},
		},
	}
	objs := &fakeObjects{
		objects:    map[string][]byte{},
		deleteErrs: map[string]error{"product-media/p-1/a.jpg": errors.New("s3: timeout")},
	}
	s := newTestService(t, fs, func(d *Deps) { d.S3 = objs })

	cleaned, err := s.CleanupExpiredMedia(t.Context())
	require.Error(t, err)
	require.Equal(t, 1, cleaned, "首行失败不影响第二行")
	require.Equal(t, []string{"product-media/p-1/b.jpg"}, fs.deletedRows)
}

// --- 回流守卫 ---

// TestSubmitMedia_ClaimedRowRejected 锁认领后禁止回流（§9.2 该行）：409 + 固定文案
// `media upload expired`，且不得写 judged_at、不得触发首次判定 DECR（不触碰对象存储）。
func TestSubmitMedia_ClaimedRowRejected(t *testing.T) {
	claimedAt := time.Now()
	fs := &fakeProductStore{mediaByKey: &model.Media{
		ObjectKey: "product-media/p-1/k.jpg", Bucket: model.BucketProductMedia,
		ProductID: ptrStr("p-1"), Kind: model.KindGallery, CleanupClaimedAt: &claimedAt,
	}}
	objs := &fakeObjects{objects: map[string][]byte{}}
	s := newTestService(t, fs, func(d *Deps) { d.S3 = objs })

	_, err := s.SubmitMedia(t.Context(), "admin-1", SubmitMediaReq{
		ObjectKey: "product-media/p-1/k.jpg", Bucket: model.BucketProductMedia,
		ProductID: "p-1", Kind: model.KindGallery,
	})
	require.Error(t, err)
	var appErr *apperr.AppError
	require.ErrorAs(t, err, &appErr)
	require.Equal(t, apperr.ErrFailedPrecondition.Code, appErr.Code, "已认领 → 409")
	require.Equal(t, "media upload expired", appErr.Message, "固定契约文案（E10 登记处）")
	require.Nil(t, fs.mediaByKey.JudgedAt, "不得写 judged_at")
	require.Empty(t, objs.deleted, "认领后回流不得触碰对象存储")
}

func ptrStr(s string) *string { return &s }
