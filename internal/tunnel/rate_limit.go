package tunnel

import (
	"net"
	"sync"

	"github.com/ZhMim99/Xu-One/internal/faketcp"
)

// clientKey groups sessions belonging to the same client. IPv4 clients are
// grouped by address; IPv6 clients are grouped by /64, because a client may
// use multiple addresses inside its delegated prefix.
func clientKey(addr net.Addr) string {
	if addr == nil {
		return ""
	}
	host, _, err := net.SplitHostPort(addr.String())
	if err != nil {
		host = addr.String()
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return host
	}
	if v4 := ip.To4(); v4 != nil {
		return "v4:" + string(v4)
	}
	v6 := ip.To16()
	if v6 == nil {
		return host
	}
	return "v6:" + string(v6[:8])
}

type sharedLimiterEntry struct {
	limiter *faketcp.RateLimiter
	refs    int
}

// clientRateLimiters owns one token bucket per client key and shares it across
// every session of that client. All outgoing FakeTCP segments (application
// data, FEC parity and KCP retransmissions) are charged against that bucket,
// so the configured tx_rate_kbps bounds the client's aggregate wire rate
// rather than each session separately.
type clientRateLimiters struct {
	bytesPerSec int64
	mu          sync.Mutex
	entries     map[string]*sharedLimiterEntry
}

func newClientRateLimiters(bytesPerSec int64) *clientRateLimiters {
	if bytesPerSec <= 0 {
		return nil
	}
	return &clientRateLimiters{
		bytesPerSec: bytesPerSec,
		entries:     make(map[string]*sharedLimiterEntry),
	}
}

// acquire registers one session for addr's client key and returns the key to
// pass to release. It returns "" when rate limiting is disabled (nil receiver).
func (m *clientRateLimiters) acquire(addr net.Addr) string {
	if m == nil {
		return ""
	}
	key := clientKey(addr)
	m.mu.Lock()
	e := m.entries[key]
	if e == nil {
		e = &sharedLimiterEntry{limiter: faketcp.NewRateLimiter(m.bytesPerSec)}
		m.entries[key] = e
	}
	e.refs++
	m.mu.Unlock()
	return key
}

// release drops one session reference and deletes the bucket when the last
// session for that client key is gone.
func (m *clientRateLimiters) release(key string) {
	if m == nil || key == "" {
		return
	}
	m.mu.Lock()
	if e := m.entries[key]; e != nil {
		e.refs--
		if e.refs <= 0 {
			delete(m.entries, key)
		}
	}
	m.mu.Unlock()
}

// forAddr is called from the FakeTCP pacing goroutine for each outgoing
// segment; it returns the client's shared bucket (or nil if pacing is off).
func (m *clientRateLimiters) forAddr(addr net.Addr) *faketcp.RateLimiter {
	if m == nil {
		return nil
	}
	key := clientKey(addr)
	m.mu.Lock()
	e := m.entries[key]
	var lim *faketcp.RateLimiter
	if e != nil {
		lim = e.limiter
	}
	m.mu.Unlock()
	return lim
}
