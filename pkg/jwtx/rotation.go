package jwtx

import (
	"errors"
	"fmt"

	"github.com/cfac120/ganfanon/pkg/logger"
	"go.uber.org/zap"
)

// TokenStore is the interface for refresh token lifecycle management.
type TokenStore interface {
	// MarkUsed 标记 tokenID 已使用。Redis 等后端失败必须返回 error，
	// 避免调用方在 store 不可用时仍签发新 token 导致旧 token 可继续 rotation。
	MarkUsed(tokenID string) error

	// IsTokenUsed 查询 tokenID 是否已使用。Redis 故障时应返回 error，
	// 失败时调用方应 fail-closed（按已使用处理）以保证安全。
	IsTokenUsed(tokenID string) (bool, error)

	// RevokeAll 吊销用户全部 refresh token。失败必须返回 error。
	RevokeAll(userID string) error
}

var ErrTokenReused = errors.New("token has already been used")

var ErrAnomalyDetected = errors.New("anomaly detected: all refresh tokens revoked for this user")

// RotateRefreshToken validates the old refresh token, marks it as used,
// and issues a new access+refresh token pair.
//
// Store error policy: 任何 TokenStore 操作失败都终止 rotation，返回原始 error。
// 绝不在 store 不可用时签发新 token —— 这会破坏"旧 token 立即失效"的安全保证。
//
// If the old token has already been used (reuse detection):
//   - A WARN is logged and the refresh_token_reuse_total counter is incremented.
//   - If detector is non-nil, RecordExpiredAttempt is called for the user.
//     If the detector signals a threshold breach, store.RevokeAll is called
//     and ErrAnomalyDetected is returned.
//   - Otherwise ErrTokenReused is returned.
func RotateRefreshToken(store TokenStore, detector *AnomalyDetector, oldToken, secret string) (string, string, error) {
	oldclaims, err := ValidateRefreshToken(oldToken, secret)
	if err != nil {
		return "", "", err
	}

	oldTokenID := oldclaims.ID
	used, err := store.IsTokenUsed(oldTokenID)
	storeDegraded := false
	if err != nil {
		// fail-closed：store 不可用时按"已使用"处理，但不让 rotation 继续。
		// 标记 storeDegraded 以区分日志和 metrics，避免运维误判为攻击。
		logger.L().Error("token store IsTokenUsed failed",
			zap.String("user_id", oldclaims.UserID),
			zap.String("token_id", oldTokenID),
			zap.Error(err),
		)
		used = true
		storeDegraded = true
	}
	if used {
		// J10: Record the expired attempt; if threshold exceeded, revoke all.
		if detector != nil && detector.RecordExpiredAttempt(oldclaims.UserID) {
			if err := store.RevokeAll(oldclaims.UserID); err != nil {
				// RevokeAll 失败：尝试记录 + 返回 error 供上游处理
				logger.L().Error("RevokeAll failed during anomaly handling",
					zap.String("user_id", oldclaims.UserID),
					zap.Error(err),
				)
				return "", "", fmt.Errorf("revoke all failed: %w", err)
			}
			logger.L().Error("anomaly detected, all refresh tokens revoked",
				zap.String("user_id", oldclaims.UserID),
			)
			return "", "", ErrAnomalyDetected
		}

		// J9: WARN + Prometheus counter.
		// 区分确认复用与 store 降级，避免运维将 Redis 故障误判为攻击。
		if storeDegraded {
			logger.L().Warn("refresh token rotation blocked due to token store unavailability",
				zap.String("user_id", oldclaims.UserID),
				zap.String("token_id", oldTokenID),
			)
		} else {
			logger.L().Warn("refresh token reused",
				zap.String("user_id", oldclaims.UserID),
				zap.String("token_id", oldTokenID),
			)
		}
		RefreshTokenReuseTotal.Inc()
		return "", "", ErrTokenReused
	}

	if err := store.MarkUsed(oldTokenID); err != nil {
		// MarkUsed 失败：必须 abort，绝不签发新 token
		return "", "", fmt.Errorf("mark token used failed: %w", err)
	}
	userID := oldclaims.UserID
	role := oldclaims.Role
	access, err := GenerateAccessToken(userID, role, secret)
	if err != nil {
		return "", "", err
	}
	refresh, err := GenerateRefreshToken(userID, role, secret)
	if err != nil {
		return "", "", err
	}

	return access, refresh, nil
}
