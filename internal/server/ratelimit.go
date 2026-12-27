package server

import (
	"sync"
	"time"
)

// tokenBucket is a lightweight thread-safe token bucket rate limiter for the public API.
type tokenBucket struct {
	mu       sync.Mutex
	capacity float64
	tokens   float64
	rate     float64 // tokens per second
	last     time.Time
}

func newTokenBucket(ratePerSec float64, burst int) *tokenBucket {
	capF := float64(burst)
	return &tokenBucket{
		capacity: capF,
		tokens:   capF,
		rate:     ratePerSec,
		last:     time.Now(),
	}
}

func (tb *tokenBucket) Allow() bool {
	if tb == nil || tb.rate <= 0 || tb.capacity <= 0 {
		return true
	}
	tb.mu.Lock()
	defer tb.mu.Unlock()

	now := time.Now()
	elapsed := now.Sub(tb.last).Seconds()
	if elapsed > 0 {
		tb.tokens += elapsed * tb.rate
		if tb.tokens > tb.capacity {
			tb.tokens = tb.capacity
		}
		tb.last = now
	}
	if tb.tokens < 1.0 {
		return false
	}
	tb.tokens -= 1.0
	return true
}
