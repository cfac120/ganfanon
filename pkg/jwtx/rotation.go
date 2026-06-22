package jwtx

import (
	"errors"

	"github.com/cfac120/ganfanon/pkg/logger"
	"go.uber.org/zap"
)

type TokenStore interface {
	MarkUsed(tokenID string)
	IsTokenUsed(tokenID string) bool
	RevokeAll(tokenID string)
}

var ErrTokenReused = errors.New("token has already been used")

func RotateRefreshToken(store TokenStore, oldToken, secret string) (string, string, error) {
	oldclaims, err := ValidateRefreshToken(oldToken, secret)
	if err != nil {
		return "", "", err
	}

	oldTokenID := oldclaims.TokenID
	if store.IsTokenUsed(oldTokenID) {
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
