package jwtx

import (
	"sync"
	"time"
)

// DetectorOption is a functional option for AnomalyDetector.
type DetectorOption func(*AnomalyDetector)

// WithClock injects a custom time function (for testing).
func WithClock(fn func() time.Time) DetectorOption {
	return func(d *AnomalyDetector) {
		d.nowFn = fn
	}
}

// AnomalyDetector tracks per-user expired-token attempts within a sliding window
// and signals when a user exceeds the configured threshold.
//
// Known limitation: counts are process-local. Under K8s multi-replica deployments,
// a user's attempts may be spread across pods, making per-pod counts underestimate
// the true total. MVP accepts this; a future Redis-backed shared counter is planned.
type AnomalyDetector struct {
	mu        sync.Mutex
	window    time.Duration
	threshold int
	nowFn     func() time.Time
	attempts  map[string][]time.Time
}

// NewAnomalyDetector creates a detector with the given sliding window and threshold.
// threshold=3 means the 4th attempt within the window triggers the alert (len > 3).
func NewAnomalyDetector(window time.Duration, threshold int, opts ...DetectorOption) *AnomalyDetector {
	d := &AnomalyDetector{
		window:    window,
		threshold: threshold,
		nowFn:     time.Now,
		attempts:  make(map[string][]time.Time),
	}
	for _, opt := range opts {
		opt(d)
	}
	return d
}

// RecordExpiredAttempt records a new expired-token attempt for the given user.
// It returns true when the user has exceeded the threshold within the window,
// indicating an anomaly that warrants revoking all refresh tokens.
//
// When the threshold is exceeded, the user's timestamp list is cleared to avoid
// repeated alerts for the same burst.
func (d *AnomalyDetector) RecordExpiredAttempt(userID string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()

	now := d.nowFn()
	cutoff := now.Add(-d.window)

	timestamps := d.attempts[userID]

	// Prune expired entries (sliding window).
	kept := timestamps[:0]
	for _, ts := range timestamps {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}

	// Append the new attempt.
	kept = append(kept, now)

	if len(kept) > d.threshold {
		// Threshold exceeded — clear to avoid repeat alerts.
		delete(d.attempts, userID)
		return true
	}

	d.attempts[userID] = kept
	return false
}
