package faketcp

import (
	"math"
	"sync"
	"time"
)

// rateLimiterBurstWindow is the maximum burst a shared token bucket may
// accumulate: at most 5 ms worth of wire bytes. A short idle period therefore
// cannot turn into a large burst on the wire.
const rateLimiterBurstWindow = 5 * time.Millisecond

// RateLimiter is a token bucket shared by all sessions of one client (or by
// one PacketConn when SetSendRate is used directly). Callers charge the full
// FakeTCP segment size (payload including KCP/AEAD/FEC headers plus IP/TCP
// overhead) so the limit covers application data, FEC parity and KCP
// retransmissions alike.
//
// Wait may be called concurrently. Reservations are serialized under the
// mutex: if tokens are insufficient, the caller's sleep deadline is placed
// after all previously reserved transmissions, so concurrent sessions cannot
// each wake up with the same tokens and exceed the rate.
type RateLimiter struct {
	mu     sync.Mutex
	rate   float64 // bytes per second
	burst  float64 // token bucket capacity in bytes (rate * 5ms)
	tokens float64
	last   time.Time // bucket timestamp; may be in the future while reservations are pending
}

// NewRateLimiter creates a token bucket limited to bytesPerSec bytes per
// second with a burst of at most 5 ms. A non-positive rate returns nil, which
// disables pacing.
func NewRateLimiter(bytesPerSec int64) *RateLimiter {
	if bytesPerSec <= 0 {
		return nil
	}
	rate := float64(bytesPerSec)
	return &RateLimiter{
		rate:  rate,
		burst: math.Max(1, rate*rateLimiterBurstWindow.Seconds()),
	}
}

// Wait blocks until n wire bytes fit in the bucket. A nil receiver never
// blocks. The first call starts with a full burst allowance.
//
// To avoid sleeping once per segment (Go timers add noticeable overshoot to
// sub-millisecond sleeps, which would leave high-rate links underutilised),
// an under-budget caller waits until the bucket is refilled to its 5 ms burst
// allowance and then consumes n from that batch. The average rate remains
// rate bytes/s and no burst ever exceeds the 5 ms bucket capacity.
func (l *RateLimiter) Wait(n int) {
	if l == nil || l.rate <= 0 || n <= 0 {
		return
	}
	l.mu.Lock()
	now := time.Now()
	if l.last.IsZero() {
		l.tokens = l.burst
		l.last = now
	} else if now.After(l.last) {
		elapsed := now.Sub(l.last).Seconds()
		l.tokens = math.Min(l.burst, l.tokens+elapsed*l.rate)
		l.last = now
	}
	// tokens is the bucket level at time l.last (which may be in the future
	// when earlier callers already reserved a batch wake-up). target is when
	// this caller's bytes become available.
	base := l.last
	target := base
	need := float64(n)
	switch {
	case l.tokens >= need:
		l.tokens -= need
	case need <= l.burst:
		// Wait for a full bucket refill, then take just this request; the
		// remainder becomes the burst available to following callers.
		deficit := l.burst - l.tokens
		target = base.Add(time.Duration(deficit / l.rate * float64(time.Second)))
		l.tokens = l.burst - need
		l.last = target
	default:
		// A single segment larger than the 5 ms burst capacity (only possible
		// on very low rates): wait directly for enough tokens to cover it.
		deficit := need - l.tokens
		target = base.Add(time.Duration(deficit / l.rate * float64(time.Second)))
		l.tokens = 0
		l.last = target
	}
	wait := target.Sub(now)
	l.mu.Unlock()
	if wait > 0 {
		time.Sleep(wait)
	}
}
