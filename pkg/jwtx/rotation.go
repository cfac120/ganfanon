package jwtx

import (
	"errors"

	"github.com/cfac120/ganfanon/pkg/logger"
	"go.uber.org/zap"
)

type TokenStore interface {
	MarkUsed(tokenID string)
	IsTokenUsed(tokenID string) bool
	RevokeAll(userID string)
}

var ErrTokenReused = errors.New("token has already been used")

var ErrAnomalyDetected = errors.New("anomaly detected: all refresh tokens revoked for this user")

// RotateRefreshToken validates the old refresh token, marks it as used,
// and issues a new access+refresh token pair.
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

	oldTokenID := oldclaims.TokenID
	if store.IsTokenUsed(oldTokenID) {
		// J10: Record the expired attempt; if threshold exceeded, revoke all.
		if detector != nil && detector.RecordExpiredAttempt(oldclaims.UserID) {
			store.RevokeAll(oldclaims.UserID)
			logger.L().Error("anomaly detected, all refresh tokens revoked",
				zap.String("user_id", oldclaims.UserID),
			)
			return "", "", ErrAnomalyDetected
		}

		// J9: WARN + Prometheus counter.
		logger.L().Warn("refresh token reused",
			zap.String("user_id", oldclaims.UserID),
			zap.String("token_id", oldTokenID),
		)
		refreshTokenReuseTotal.Inc()
		return "", "", ErrTokenReused
	}

	store.MarkUsed(oldTokenID)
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
