package jwtx

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/cfac120/ganfanon/pkg/logger"
	"go.uber.org/zap"
)

// TokenStore is the interface for refresh token lifecycle management.
// 方法首个参数为 context.Context（Go 惯例：阻塞 I/O 必须可取消、deadline 可传播、
// trace 可衔接）；实现方应将其透传至底层存储调用，不得替换为 context.Background()。
type TokenStore interface {
	// MarkUsedIfAbsent 原子地标记 tokenID 已使用（如 Redis SET token:{id} NX EX 7d）。
	//
	// 必须是原子 check-and-set：先查后写两次调用存在 TOCTOU 竞态，并发持有同一
	// token 的两个请求可能双双通过检查，使"旧 token 立即失效"（J8）失效。
	//
	// newlyMarked=true：本次调用首次设置成功，rotation 可继续签发新 token；
	// newlyMarked=false：token 已被使用（复用），调用方按 reuse 处理；
	// err != nil：store 不可用，调用方必须 fail-closed 终止 rotation。
	MarkUsedIfAbsent(ctx context.Context, tokenID string) (newlyMarked bool, err error)

	// RevokedAt 返回该用户最近一次"吊销全部"时刻；从未吊销返回零值。
	//
	// RevokeAll 仅记录吊销时间戳（生产实现如 Redis SET user:revoked_at:{userID}
	// now EX 7d），rotation 据此比对 token 的 IssuedAt：凡签发于该时刻之前
	// （含同一秒，fail-closed 从严）的 refresh token 一律拒绝。这保证 J10
	// "吊销全部 refresh token"对用户当前持有的活 token 同样生效——活 token
	// 在 Redis 中没有任何 key，删除已用标记的方案无法触达它们。
	//
	// err != nil：store 不可用，调用方必须 fail-closed 终止 rotation。
	RevokedAt(ctx context.Context, userID string) (revokedAt time.Time, err error)

	// RevokeAll 吊销用户全部 refresh token（实现为记录吊销时间戳，见 RevokedAt）。
	// 失败必须返回 error。
	RevokeAll(ctx context.Context, userID string) error
}

var ErrTokenReused = errors.New("token has already been used")

// ErrTokenRevoked 表示 token 签发于用户最近一次"吊销全部"时刻之前，已被 J10
// 异常吊销（或改密吊销）作废。
var ErrTokenRevoked = errors.New("refresh token has been revoked")

var ErrAnomalyDetected = errors.New("anomaly detected: all refresh tokens revoked for this user")

// RotateRefreshToken validates the old refresh token, atomically marks it as used,
// and issues a new access+refresh token pair.
//
// Store error policy: TokenStore 不可用（error）时 fail-closed 终止 rotation，
// 返回原始 error——绝不在 store 不可用时签发新 token。降级路径不调用异常检测器、
// 不递增 refresh_token_reuse_total，避免 Redis 故障期间误伤正常用户、
// 避免运维将基础设施故障误判为攻击。
//
// Revocation check (J10): 验证通过后先查询 store.RevokedAt——token 的 IssuedAt
// 不晚于该用户最近一次吊销时刻即返回 ErrTokenRevoked。这保证被吊销用户当前
// 持有的活 token（Redis 中无 key）同样失效，且异常处置不会因删除已用标记
// 而意外"解封"被盗 token。
//
// If the old token has already been used (reuse detection):
//   - A WARN is logged and the refresh_token_reuse_total counter is incremented.
//   - If detector is non-nil, RecordExpiredAttempt is called for the user.
//     If the detector signals a threshold breach, store.RevokeAll is called
//     and ErrAnomalyDetected is returned.
//   - Otherwise ErrTokenReused is returned.
//
// 成功时返回解析后的旧 token claims（即新 token 的 userID/role 来源），
// 供调用方直接审计，避免成功路径二次验签。
func RotateRefreshToken(ctx context.Context, store TokenStore, detector *AnomalyDetector, oldToken, secret string) (accessToken, refreshToken string, claims *CustomClaims, err error) {
	oldclaims, err := ValidateRefreshToken(oldToken, secret)
	if err != nil {
		return "", "", nil, err
	}

	revokedAt, err := store.RevokedAt(ctx, oldclaims.UserID)
	if err != nil {
		// store 降级：fail-closed 终止，不签发新 token（与 MarkUsedIfAbsent 失败同策略）
		logger.L().Error("token store RevokedAt failed",
			zap.String("user_id", oldclaims.UserID),
			zap.Error(err),
		)
		return "", "", nil, fmt.Errorf("check token revocation failed: %w", err)
	}
	if !revokedAt.IsZero() && oldclaims.IssuedAt != nil && !oldclaims.IssuedAt.After(revokedAt) {
		// J10：签发于吊销时刻之前（含同一秒）→ 已作废
		logger.L().Warn("revoked refresh token presented",
			zap.String("user_id", oldclaims.UserID),
			zap.String("token_id", oldclaims.ID),
		)
		return "", "", nil, ErrTokenRevoked
	}

	oldTokenID := oldclaims.ID
	newlyMarked, err := store.MarkUsedIfAbsent(ctx, oldTokenID)
	if err != nil {
		// store 降级：fail-closed 终止，不签发新 token；
		// 不喂异常检测器、不计复用指标（与确认攻击区分）
		logger.L().Error("token store MarkUsedIfAbsent failed",
			zap.String("user_id", oldclaims.UserID),
			zap.String("token_id", oldTokenID),
			zap.Error(err),
		)
		return "", "", nil, fmt.Errorf("mark token used failed: %w", err)
	}
	if !newlyMarked {
		// J10: Record the expired attempt; if threshold exceeded, revoke all.
		if detector != nil && detector.RecordExpiredAttempt(oldclaims.UserID) {
			if err := store.RevokeAll(ctx, oldclaims.UserID); err != nil {
				// RevokeAll 失败：尝试记录 + 返回 error 供上游处理
				logger.L().Error("RevokeAll failed during anomaly handling",
					zap.String("user_id", oldclaims.UserID),
					zap.Error(err),
				)
				return "", "", nil, fmt.Errorf("revoke all failed: %w", err)
			}
			logger.L().Error("anomaly detected, all refresh tokens revoked",
				zap.String("user_id", oldclaims.UserID),
			)
			return "", "", nil, ErrAnomalyDetected
		}

		// J9: WARN + Prometheus counter（确认复用才计入）
		logger.L().Warn("refresh token reused",
			zap.String("user_id", oldclaims.UserID),
			zap.String("token_id", oldTokenID),
		)
		RefreshTokenReuseTotal.Inc()
		return "", "", nil, ErrTokenReused
	}

	userID := oldclaims.UserID
	role := oldclaims.Role
	access, err := GenerateAccessToken(userID, role, secret)
	if err != nil {
		return "", "", nil, err
	}
	refresh, err := GenerateRefreshToken(userID, role, secret)
	if err != nil {
		return "", "", nil, err
	}

	return access, refresh, oldclaims, nil
}
