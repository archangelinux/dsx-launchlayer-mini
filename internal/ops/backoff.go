package ops

import (
	"math/rand"
	"time"
)

const (
	MaxAttempts = 3
	baseDelay   = time.Second
	maxDelay    = 30 * time.Second
	jitter      = time.Second
)

// exponential backoff with jitter: 1s, 2s, 4s ... capped at 30s, plus up to 1s of random spread
func delay(attempt int) time.Duration {
	d := baseDelay << uint(attempt-1)
	if attempt < 1 || d > maxDelay || d <= 0 {
		d = maxDelay
	}
	if attempt == 1 {
		d = baseDelay
	}
	return d + time.Duration(rand.Int63n(int64(jitter)))
}
