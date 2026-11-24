package order

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/services/order-svc/internal/client"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
)

// MediaService order-media 私有桶媒体编排（预签名双闸门 / 下载二次校验 /
// 24h 未回流清理，GC29 / GC29a / GC39 / FF4 / FF8）。
type MediaService struct {
	deps Deps
	rdb  *redis.Client
}

// NewMediaService 构造媒体服务（rdb 用于 GC29a 闸门 Lua；组件⑨注入）。
func NewMediaService(d Deps, rdb *redis.Client) *MediaService {
	return &MediaService{deps: d, rdb: rdb}
}

// PresignResult 预签名响应（§9.3）。
type PresignResult struct {
	ObjectKey string    `json:"object_key"`
	UploadURL string    `json:"upload_url"`
	ExpiresAt time.Time `json:"expires_at"`
}

// DownloadResult 下载响应（客户端一律 1h，GC29）。
type DownloadResult struct {
	DownloadURL string    `json:"download_url"`
	ExpiresAt   time.Time `json:"expires_at"`
}

const (
	presignTTL       = 5 * time.Minute
	downloadTTL      = time.Hour
	presignDayLimit  = 50
	presignPendLimit = 5
	cleanupBatch     = 100
)

// presignQuotaLua GC29a 双闸门原子脚本（与 product-svc 同款口径，两侧不得各写
// 一套）：KEYS[1]=日计数、KEYS[2]=在飞计数、ARGV[1]=次日零点 unix（Asia/Shanghai）、
// ARGV[2]=日上限、ARGV[3]=并发上限（取 Go 常量单点注入，GR104，禁 Lua 内硬编码双写）。
// 返回 [0,day,pend] 放行 / [1,day] daily_quota / [2,pend] concurrent_limit——
// 两道超限分支均在同 Lua 内回滚本次增量（日上限计已签发出数，非被拒请求数）。
const presignQuotaLua = `
local day = redis.call('INCR', KEYS[1])
if day == 1 then
  redis.call('EXPIREAT', KEYS[1], ARGV[1])
end
if day > tonumber(ARGV[2]) then
  redis.call('DECR', KEYS[1])
  return {1, day}
end
local pend = redis.call('INCR', KEYS[2])
if pend == 1 then
  redis.call('EXPIRE', KEYS[2], 1800)
end
if pend > tonumber(ARGV[3]) then
  redis.call('DECR', KEYS[1])
  redis.call('DECR', KEYS[2])
  return {2, pend}
end
return {0, day, pend}
`

// decrExistingLua GC29a 延迟回流扣减：先判 EXISTS / >0 再 DECR，键过期即跳过，
// 不得用裸 DECR 重建负值无 TTL 键（GC17）。
const decrExistingLua = `
local v = redis.call('GET', KEYS[1])
if v and tonumber(v) > 0 then
  return redis.call('DECR', KEYS[1])
end
return 0
`

// rollbackQuotaLua 签发失败补偿：两键存在且 >0 才扣减（不建负值键）。
const rollbackQuotaLua = `
for i = 1, 2 do
  local v = redis.call('GET', KEYS[i])
  if v and tonumber(v) > 0 then
    redis.call('DECR', KEYS[i])
  end
end
return 1
`

// parseQuotaResult 把 Lua 返回解析为闸门码；形态异常一律 fail-closed，
// 不得让类型断言失败得到的 code=0 被当作放行。
func parseQuotaResult(res any) (int64, error) {
	arr, ok := res.([]any)
	if !ok || len(arr) < 2 {
		return 0, apperr.ErrServiceUnavailable
	}
	code, ok := arr[0].(int64)
	if !ok {
		return 0, apperr.ErrServiceUnavailable
	}
	return code, nil
}

// Presign 预签名 PUT（purpose × 角色 × 归属 × MIME × 状态门禁 → GC29a 闸门 →
// 服务端生成 key + 登记行 → 5min 限定 Content-Type 签名）。Redis 故障 fail-closed 503。
func (s *MediaService) Presign(ctx context.Context, orderID string, actor model.Actor, purpose, contentType string) (*PresignResult, error) {
	o, err := s.deps.Store.GetOrder(ctx, orderID)
	if err != nil {
		return nil, err
	}
	if o == nil {
		return nil, apperr.ErrNotFound
	}
	if err := presignGate(o, actor, purpose, contentType); err != nil {
		return nil, err
	}
	dayKey, pendKey := s.quotaKeys(actor.UserID)
	res, err := s.rdb.Eval(ctx, presignQuotaLua, []string{dayKey, pendKey}, nextMidnightUnix(s.deps.Clock.Now()), presignDayLimit, presignPendLimit).Result()
	if err != nil {
		// fail-closed：跳过闸门即放行无限量并发 / 当日预签名（GC29a 登记）。
		logger.LFromContext(ctx).Warn("order: presign quota gate failed", zap.Error(err))
		return nil, apperr.ErrServiceUnavailable
	}
	code, err := parseQuotaResult(res)
	if err != nil {
		// 闸门返回异常形态时 Lua 已完成自增，须回滚本次增量后 fail-closed。
		s.rollbackQuota(ctx, dayKey, pendKey)
		return nil, err
	}
	switch code {
	case 1:
		s.deps.Metrics.IncUploadPresignRejected("daily_quota")
		logger.AuditFailure(logger.LFromContext(ctx), actor.UserID, ActionPresign, orderResource(o.OrderNo), ResultQuotaExceeded)
		return nil, apperr.ErrRateLimitExceeded
	case 2:
		s.deps.Metrics.IncUploadPresignRejected("concurrent_limit")
		logger.AuditFailure(logger.LFromContext(ctx), actor.UserID, ActionPresign, orderResource(o.OrderNo), ResultQuotaExceeded)
		return nil, apperr.ErrRateLimitExceeded
	}

	objectKey := fmt.Sprintf("order-media/%s/%s.%s", orderID, uuid.NewString(), mimeExt(contentType))
	regErr := s.deps.Tx(ctx, func(tx *sql.Tx) error {
		return s.deps.Store.InsertMediaTx(ctx, tx, model.OrderMedia{
			OrderID: orderID, ObjectKey: objectKey, Purpose: purpose,
			UploadedBy: actor.UserID, Usable: false, CreatedAt: s.deps.Clock.Now(),
		})
	})
	if regErr != nil {
		s.rollbackQuota(ctx, dayKey, pendKey)
		return nil, regErr
	}
	url, expiresAt, err := s.deps.Media.PresignPut(ctx, "order-media", objectKey, contentType, presignTTL)
	if err != nil {
		s.rollbackQuota(ctx, dayKey, pendKey)
		return nil, err
	}
	logger.Audit(logger.LFromContext(ctx), actor.UserID, ActionPresign, mediaResource(objectKey), ResultSuccess)
	return &PresignResult{ObjectKey: objectKey, UploadURL: url, ExpiresAt: expiresAt}, nil
}

// presignGate purpose × 角色 × 归属 × MIME × 状态（§9.3 presign 行 / FF4 / FF8）。
func presignGate(o *model.Order, actor model.Actor, purpose, contentType string) error {
	isAdmin := actor.Role == jwtx.RoleAdmin || actor.Role == jwtx.RoleSeniorAdmin
	switch purpose {
	case model.MediaPurposeQCReport:
		// §9.3 presign 行归属校验：qc_report 须为该订单 inspector_id 本人，
		// admin / senior_admin 豁免（豁免覆盖 qc_report 与 bl 两个用途，
		// 2026-11-22 裁决：交叉校验的「I 仅可 qc_report」不剥夺 A/SA 豁免）。
		if !isAdmin && (actor.Role != jwtx.RoleInspector || o.InspectorID == nil || *o.InspectorID != actor.UserID) {
			return apperr.ErrForbidden
		}
		if o.Status != model.StatusInProduction {
			return apperr.ErrFailedPrecondition
		}
		switch contentType {
		case "image/jpeg", "image/png", "image/webp", "application/pdf":
		default:
			return apperr.ErrInvalidParam
		}
	case model.MediaPurposeBL:
		if actor.Role != jwtx.RoleSales && !isAdmin {
			return apperr.ErrForbidden
		}
		if !isAdmin && (o.SalesID == nil || *o.SalesID != actor.UserID) {
			return apperr.ErrForbidden
		}
		if o.Status != model.StatusQcPassed {
			return apperr.ErrFailedPrecondition
		}
		if contentType != "application/pdf" {
			return apperr.ErrInvalidParam
		}
	default:
		return apperr.ErrInvalidParam
	}
	return nil
}

func (s *MediaService) quotaKeys(userID string) (dayKey, pendKey string) {
	day := s.deps.Clock.Now().In(shanghai).Format("20060102")
	return "upload:presign:" + userID + ":" + day, "upload:presign_pend:" + userID
}

func (s *MediaService) rollbackQuota(ctx context.Context, dayKey, pendKey string) {
	if err := s.rdb.Eval(ctx, rollbackQuotaLua, []string{dayKey, pendKey}).Err(); err != nil {
		logger.LFromContext(ctx).Warn("order: rollback presign quota failed", zap.Error(err))
	}
}

// nextMidnightUnix 次日零点（Asia/Shanghai）unix 秒（GC29a EXPIREAT 口径）。
func nextMidnightUnix(now time.Time) int64 {
	local := now.In(shanghai)
	next := local.AddDate(0, 0, 1)
	return time.Date(next.Year(), next.Month(), next.Day(), 0, 0, 0, 0, shanghai).Unix()
}

func mimeExt(mime string) string {
	switch mime {
	case "image/jpeg":
		return "jpg"
	case "image/png":
		return "png"
	case "image/webp":
		return "webp"
	default:
		return "pdf"
	}
}

// DecrPending GC29a 首次判定后扣减在飞计数（UploadCounter 实现；键归属 =
// 预签发行人 uploaded_by，由调用方传入；键过期跳过不建负值键）。
func (s *MediaService) DecrPending(ctx context.Context, userID string) {
	if err := s.rdb.Eval(ctx, decrExistingLua, []string{"upload:presign_pend:" + userID}).Err(); err != nil {
		logger.LFromContext(ctx).Warn("order: decr presign pend failed", zap.Error(err))
	}
}

// Download 下载二次校验（§9.3：登记行是 purpose 与归属唯一依据，禁路径猜测；
// 用途 / 角色不符 403；缺失 / 非本单 / 未复核 404；已认领 409；客户端一律 1h）。
func (s *MediaService) Download(ctx context.Context, orderID, objectKey string, actor model.Actor) (*DownloadResult, error) {
	o, err := s.deps.Store.GetOrder(ctx, orderID)
	if err != nil {
		return nil, err
	}
	if o == nil {
		return nil, apperr.ErrNotFound
	}
	m, err := s.deps.Store.GetMedia(ctx, objectKey)
	if err != nil {
		return nil, err
	}
	if m == nil || m.OrderID != orderID {
		return nil, apperr.ErrNotFound
	}
	if !m.Usable {
		return nil, apperr.ErrNotFound
	}
	if m.CleanupClaimedAt != nil {
		return nil, apperr.ErrFailedPrecondition.WithMessage("media upload expired")
	}
	if !downloadAllowed(o, actor, m.Purpose) {
		return nil, apperr.ErrForbidden
	}
	url, expiresAt, err := s.deps.Media.PresignGet(ctx, "order-media", objectKey, downloadTTL)
	if err != nil {
		return nil, err
	}
	return &DownloadResult{DownloadURL: url, ExpiresAt: expiresAt}, nil
}

// downloadAllowed purpose × 角色 × 归属（供应商仅 bl；质检报告键仅 purpose 授权角色）。
func downloadAllowed(o *model.Order, actor model.Actor, purpose string) bool {
	if !orderParticipant(o, actor) {
		return false
	}
	if purpose == model.MediaPurposeQCReport && actor.Role == jwtx.RoleSupplier {
		return false
	}
	return true
}

// CleanupExpired 24h 未回流清理（FF8，leader 60s）：逐行认领与删除，单行失败保留
// 重试状态并继续其余行；本轮所有失败经 errors.Join 返回，不得静默伪装成功。
func (s *MediaService) CleanupExpired(ctx context.Context) error {
	candidates, err := s.deps.Store.ListMediaCleanupCandidates(ctx, cleanupBatch)
	if err != nil {
		return err
	}
	var errs []error
	for _, m := range candidates {
		var claimed bool
		if err := s.deps.Tx(ctx, func(tx *sql.Tx) error {
			var err error
			claimed, err = s.deps.Store.ClaimMediaCleanupTx(ctx, tx, m.ObjectKey)
			return err
		}); err != nil {
			errs = append(errs, fmt.Errorf("order: claim media cleanup %s: %w", m.ObjectKey, err))
			logger.LFromContext(ctx).Warn("order: claim media cleanup failed", zap.String("object_key", m.ObjectKey), zap.Error(err))
			continue
		}
		if !claimed {
			continue
		}
		delErr := s.deps.Media.DeleteObject(ctx, "order-media", m.ObjectKey)
		if delErr != nil && !client.IsObjectNotFound(delErr) {
			errs = append(errs, fmt.Errorf("order: delete expired media object %s: %w", m.ObjectKey, delErr))
			logger.LFromContext(ctx).Warn("order: delete expired media object failed", zap.String("object_key", m.ObjectKey), zap.Error(delErr))
			// 对象删除失败：保留登记行、清空本次认领待下轮重试。
			if err := s.deps.Tx(ctx, func(tx *sql.Tx) error {
				return s.deps.Store.ClearMediaCleanupClaimTx(ctx, tx, m.ObjectKey)
			}); err != nil {
				errs = append(errs, fmt.Errorf("order: clear media cleanup claim %s: %w", m.ObjectKey, err))
				logger.LFromContext(ctx).Warn("order: clear cleanup claim failed", zap.Error(err))
			}
			continue
		}
		if err := s.deps.Tx(ctx, func(tx *sql.Tx) error {
			return s.deps.Store.DeleteMediaTx(ctx, tx, m.ObjectKey)
		}); err != nil {
			errs = append(errs, fmt.Errorf("order: delete media row %s: %w", m.ObjectKey, err))
			logger.LFromContext(ctx).Warn("order: delete media row failed", zap.Error(err))
		}
	}
	return errors.Join(errs...)
}
