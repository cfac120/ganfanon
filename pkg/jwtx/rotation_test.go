package jwtx_test

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type TestTokenStore struct {
	markedIDs []string
	usedIDs   map[string]bool
}

func (t *TestTokenStore) MarkUsed(tokenID string) {
	t.markedIDs = append(t.markedIDs, tokenID)
	if t.usedIDs == nil {
		t.usedIDs = map[string]bool{}
	}
	t.usedIDs[tokenID] = true
}
func (t *TestTokenStore) IsTokenUsed(tokenID string) bool {
	return t.usedIDs[tokenID]

}
func (t *TestTokenStore) RevokeAll(tokenID string) {
}

func TestRotateRefreshToken_HappyPath(t *testing.T) {
	old, err := jwtx.GenerateRefreshToken("test_user", "customer", "test_secret")
	require.NoError(t, err)

	oldClaims, err := jwtx.ValidateRefreshToken(old, "test_secret")
	require.NoError(t, err)
	mockStore := &TestTokenStore{markedIDs: []string{}}

	newAccess, newRefresh, err := jwtx.RotateRefreshToken(mockStore, old, "test_secret")
	require.NoError(t, err)
	assert.Contains(t, mockStore.markedIDs, oldClaims.TokenID)
	assert.True(t, mockStore.IsTokenUsed(oldClaims.TokenID))

	_, err = jwtx.ValidateRefreshToken(newRefresh, "test_secret")
	require.NoError(t, err)

	newClaims, err := jwtx.ValidateAccessToken(newAccess, "test_secret")
	require.NoError(t, err)
	assert.Equal(t, oldClaims.UserID, newClaims.UserID)
	assert.Equal(t, oldClaims.Role, newClaims.Role)
	assert.NotEqual(t, oldClaims.TokenID, newClaims.TokenID)

}

func TestRotateRefreshToken_TokenAlreadyUsed(t *testing.T) {
	logger.Reset()
	cleanup := logger.MustNew(logger.WithLogDir(t.TempDir()))
	defer cleanup()

	old, err := jwtx.GenerateRefreshToken("test_user", "customer", "test_secret")
	require.NoError(t, err)

	oldClaims, err := jwtx.ValidateRefreshToken(old, "test_secret")
	require.NoError(t, err)
	usedID := make(map[string]bool)
	usedID[oldClaims.TokenID] = true
	mockStore := &TestTokenStore{markedIDs: []string{}, usedIDs: usedID}

	newAccess, newRefresh, err := jwtx.RotateRefreshToken(mockStore, old, "test_secret")
	assert.ErrorIs(t, err, jwtx.ErrTokenReused)
	assert.Empty(t, mockStore.markedIDs)
	assert.Equal(t, 0, len(newAccess))
	assert.Equal(t, 0, len(newRefresh))
}

func TestRotateRefreshToken_ReuseIncrementsCounter(t *testing.T) {
	logger.Reset()
	cleanup := logger.MustNew(logger.WithLogDir(t.TempDir()))
	defer cleanup()

	old, err := jwtx.GenerateRefreshToken("test_user", "customer", "test_secret")
	require.NoError(t, err)

	oldClaims, err := jwtx.ValidateRefreshToken(old, "test_secret")
	require.NoError(t, err)
	usedID := make(map[string]bool)
	usedID[oldClaims.TokenID] = true
	mockStore := &TestTokenStore{markedIDs: []string{}, usedIDs: usedID}

	initial := jwtx.RefreshTokenReuseTotal()

	_, _, err = jwtx.RotateRefreshToken(mockStore, old, "test_secret")
	assert.ErrorIs(t, err, jwtx.ErrTokenReused)
	assert.Equal(t, initial+1, jwtx.RefreshTokenReuseTotal())
}

func TestRotateRefreshToken_ReuseLogsWarn(t *testing.T) {
	logger.Reset()
	dir := t.TempDir()
	cleanup := logger.MustNew(logger.WithLogDir(dir))
	defer cleanup()

	old, err := jwtx.GenerateRefreshToken("test_user", "customer", "test_secret")
	require.NoError(t, err)

	oldClaims, err := jwtx.ValidateRefreshToken(old, "test_secret")
	require.NoError(t, err)
	usedID := make(map[string]bool)
	usedID[oldClaims.TokenID] = true
	mockStore := &TestTokenStore{markedIDs: []string{}, usedIDs: usedID}

	_, _, err = jwtx.RotateRefreshToken(mockStore, old, "test_secret")
	assert.ErrorIs(t, err, jwtx.ErrTokenReused, "reuse must return ErrTokenReused")

	// Scan log files for the WARN entry emitted before the error return.
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.NotEmpty(t, entries, "log directory must contain at least one log file")

	var found bool
	for _, entry := range entries {
		f, err := os.Open(filepath.Join(dir, entry.Name()))
		require.NoError(t, err)
		scanner := bufio.NewScanner(f)
		for scanner.Scan() {
			m := make(map[string]any)
			if err := json.Unmarshal(scanner.Bytes(), &m); err != nil {
				continue // skip non-JSON lines (e.g. console format)
			}
			if m["level"] == "warn" &&
				m["user_id"] == "test_user" &&
				m["token_id"] == oldClaims.TokenID {
				found = true
			}
		}
		f.Close()
		assert.NoError(t, scanner.Err())
	}
	assert.True(t, found, "WARN log entry must be present with correct user_id and token_id")
}
