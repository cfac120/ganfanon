package jwtx_test

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestTokenStore implements jwtx.TokenStore for testing.
type TestTokenStore struct {
	markedIDs      []string
	usedIDs        map[string]bool
	revokedUserIDs []string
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

func (t *TestTokenStore) RevokeAll(userID string) {
	t.revokedUserIDs = append(t.revokedUserIDs, userID)
}

// --- J8: Happy path & basic reuse tests ---

func TestRotateRefreshToken_HappyPath(t *testing.T) {
	old, err := jwtx.GenerateRefreshToken("test_user", "customer", "test_secret")
	require.NoError(t, err)

	oldClaims, err := jwtx.ValidateRefreshToken(old, "test_secret")
	require.NoError(t, err)
	mockStore := &TestTokenStore{markedIDs: []string{}}

	newAccess, newRefresh, err := jwtx.RotateRefreshToken(mockStore, nil, old, "test_secret")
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

	// Without detector → ErrTokenReused.
	newAccess, newRefresh, err := jwtx.RotateRefreshToken(mockStore, nil, old, "test_secret")
	assert.ErrorIs(t, err, jwtx.ErrTokenReused)
	assert.Empty(t, mockStore.markedIDs)
	assert.Equal(t, 0, len(newAccess))
	assert.Equal(t, 0, len(newRefresh))
}

// --- J9: Reuse detection side effects (WARN log + Prometheus counter) ---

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

	_, _, err = jwtx.RotateRefreshToken(mockStore, nil, old, "test_secret")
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

	_, _, err = jwtx.RotateRefreshToken(mockStore, nil, old, "test_secret")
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

// --- J10: Anomaly detection integrated into RotateRefreshToken ---

func TestDetectAnomaly_BelowThreshold(t *testing.T) {
	logger.Reset()
	cleanup := logger.MustNew(logger.WithLogDir(t.TempDir()))
	defer cleanup()

	detector := jwtx.NewAnomalyDetector(5*time.Minute, 3)
	store, token, _, err := generateUsedToken(t)
	require.NoError(t, err)

	// 3 reuses with detector → each returns ErrTokenReused, none revokes.
	for range 3 {
		_, _, err = jwtx.RotateRefreshToken(store, detector, token, "test_secret")
		assert.ErrorIs(t, err, jwtx.ErrTokenReused)
	}
	assert.Empty(t, store.revokedUserIDs, "RevokeAll must not be called below threshold")
}

func TestDetectAnomaly_ThresholdExceeded(t *testing.T) {
	logger.Reset()
	dir := t.TempDir()
	cleanup := logger.MustNew(logger.WithLogDir(dir))
	defer cleanup()

	detector := jwtx.NewAnomalyDetector(5*time.Minute, 3)
	store, token, claims, err := generateUsedToken(t)
	require.NoError(t, err)

	// First 3 reuses: ErrTokenReused.
	for range 3 {
		_, _, err = jwtx.RotateRefreshToken(store, detector, token, "test_secret")
		assert.ErrorIs(t, err, jwtx.ErrTokenReused)
	}
	assert.Empty(t, store.revokedUserIDs, "RevokeAll must not be called before threshold")

	// 4th reuse: threshold exceeded → ErrAnomalyDetected + RevokeAll.
	_, _, err = jwtx.RotateRefreshToken(store, detector, token, "test_secret")
	assert.ErrorIs(t, err, jwtx.ErrAnomalyDetected)
	assert.Equal(t, []string{claims.UserID}, store.revokedUserIDs, "RevokeAll must be called with the user ID")

	// Verify ERROR log was emitted.
	entries, ee := os.ReadDir(dir)
	require.NoError(t, ee)
	var found bool
	for _, entry := range entries {
		f, ferr := os.Open(filepath.Join(dir, entry.Name()))
		require.NoError(t, ferr)
		scanner := bufio.NewScanner(f)
		for scanner.Scan() {
			m := make(map[string]any)
			if err := json.Unmarshal(scanner.Bytes(), &m); err != nil {
				continue
			}
			if m["level"] == "error" &&
				m["user_id"] == claims.UserID &&
				m["msg"] == "anomaly detected, all refresh tokens revoked" {
				found = true
			}
		}
		f.Close()
	}
	assert.True(t, found, "ERROR log entry must be present when anomaly detected")
}

func TestDetectAnomaly_WindowSlides(t *testing.T) {
	logger.Reset()
	cleanup := logger.MustNew(logger.WithLogDir(t.TempDir()))
	defer cleanup()

	fakeNow := time.Now()
	detector := jwtx.NewAnomalyDetector(5*time.Minute, 3,
		jwtx.WithClock(func() time.Time { return fakeNow }),
	)
	store, token, _, err := generateUsedToken(t)
	require.NoError(t, err)

	// 1st reuse.
	_, _, err = jwtx.RotateRefreshToken(store, detector, token, "test_secret")
	assert.ErrorIs(t, err, jwtx.ErrTokenReused)

	// Advance clock beyond window → old attempt expires.
	fakeNow = fakeNow.Add(6 * time.Minute)

	// 2nd reuse: window slid, should count as 1st again (not 2nd).
	_, _, err = jwtx.RotateRefreshToken(store, detector, token, "test_secret")
	assert.ErrorIs(t, err, jwtx.ErrTokenReused)

	// 3 more reuses within new window → 4 total in window → triggers.
	for range 2 {
		_, _, err = jwtx.RotateRefreshToken(store, detector, token, "test_secret")
		assert.ErrorIs(t, err, jwtx.ErrTokenReused)
	}
	// 4th in this window → anomaly.
	_, _, err = jwtx.RotateRefreshToken(store, detector, token, "test_secret")
	assert.ErrorIs(t, err, jwtx.ErrAnomalyDetected)
}

func TestDetectAnomaly_PerUser(t *testing.T) {
	logger.Reset()
	cleanup := logger.MustNew(logger.WithLogDir(t.TempDir()))
	defer cleanup()

	detector := jwtx.NewAnomalyDetector(5*time.Minute, 3)

	// User 1: create used token.
	store1, token1, claims1, err := generateUsedTokenWithUser(t, "user_one")
	require.NoError(t, err)

	// User 2: create used token.
	store2, token2, claims2, err := generateUsedTokenWithUser(t, "user_two")
	require.NoError(t, err)

	// Push user_one to threshold.
	for range 3 {
		_, _, err = jwtx.RotateRefreshToken(store1, detector, token1, "test_secret")
		assert.ErrorIs(t, err, jwtx.ErrTokenReused)
	}
	// 4th: user_one triggers anomaly.
	_, _, err = jwtx.RotateRefreshToken(store1, detector, token1, "test_secret")
	assert.ErrorIs(t, err, jwtx.ErrAnomalyDetected)
	assert.Equal(t, []string{claims1.UserID}, store1.revokedUserIDs)

	// User 2: only 2 attempts, still below threshold.
	for range 2 {
		_, _, err = jwtx.RotateRefreshToken(store2, detector, token2, "test_secret")
		assert.ErrorIs(t, err, jwtx.ErrTokenReused)
	}
	assert.Empty(t, store2.revokedUserIDs, "user_two should not be affected by user_one's anomaly")
	_ = claims2 // silence unused warning
}

// --- Helpers ---

// generateUsedToken creates a refresh token, marks it as used in a TestTokenStore,
// and returns the store, token string, and parsed claims.
func generateUsedToken(t *testing.T) (*TestTokenStore, string, *jwtx.CustomClaims, error) {
	return generateUsedTokenWithUser(t, "test_user")
}

func generateUsedTokenWithUser(t *testing.T, userID string) (*TestTokenStore, string, *jwtx.CustomClaims, error) {
	t.Helper()

	old, err := jwtx.GenerateRefreshToken(userID, "customer", "test_secret")
	if err != nil {
		return nil, "", nil, err
	}

	oldClaims, err := jwtx.ValidateRefreshToken(old, "test_secret")
	if err != nil {
		return nil, "", nil, err
	}
	usedID := make(map[string]bool)
	usedID[oldClaims.TokenID] = true
	mockStore := &TestTokenStore{markedIDs: []string{}, usedIDs: usedID}
	return mockStore, old, oldClaims, nil
}
