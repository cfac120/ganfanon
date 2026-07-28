package jwtx

import (
	"errors"
	"fmt"

	"github.com/cfac120/ganfanon/pkg/logger"
	"go.uber.org/zap"
)

// TokenStore is the interface for refresh token lifecycle management.
type TokenStore interface {
	// MarkUsedIfAbsent 原子地标记 tokenID 已使用（如 Redis SET token:{id} NX EX 7d）。
	//
	// 必须是原子 check-and-set：先查后写两次调用存在 TOCTOU 竞态，并发持有同一
	// token 的两个请求可能双双通过检查，使"旧 token 立即失效"（J8）失效。
	//
	// newlyMarked=true：本次调用首次设置成功，rotation 可继续签发新 token；
	// newlyMarked=false：token 已被使用（复用），调用方按 reuse 处理；
	// err != nil：store 不可用，调用方必须 fail-closed 终止 rotation。
	MarkUsedIfAbsent(tokenID string) (newlyMarked bool, err error)

	// RevokeAll 吊销用户全部 refresh token。失败必须返回 error。
	RevokeAll(userID string) error
}

var ErrTokenReused = errors.New("token has already been used")

var ErrAnomalyDetected = errors.New("anomaly detected: all refresh tokens revoked for this user")

// RotateRefreshToken validates the old refresh token, atomically marks it as used,
// and issues a new access+refresh token pair.
//
// Store error policy: TokenStore 不可用（error）时 fail-closed 终止 rotation，
// 返回原始 error——绝不在 store 不可用时签发新 token。降级路径不调用异常检测器、
// 不递增 refresh_token_reuse_total，避免 Redis 故障期间误伤正常用户、
// 避免运维将基础设施故障误判为攻击。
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
	newlyMarked, err := store.MarkUsedIfAbsent(oldTokenID)
	if err != nil {
		// store 降级：fail-closed 终止，不签发新 token；
		// 不喂异常检测器、不计复用指标（与确认攻击区分）
		logger.L().Error("token store MarkUsedIfAbsent failed",
			zap.String("user_id", oldclaims.UserID),
			zap.String("token_id", oldTokenID),
			zap.Error(err),
		)
		return "", "", fmt.Errorf("mark token used failed: %w", err)
	}
	if !newlyMarked {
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

		// J9: WARN + Prometheus counter（确认复用才计入）
		logger.L().Warn("refresh token reused",
			zap.String("user_id", oldclaims.UserID),
			zap.String("token_id", oldTokenID),
		)
		RefreshTokenReuseTotal.Inc()
		return "", "", ErrTokenReused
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
