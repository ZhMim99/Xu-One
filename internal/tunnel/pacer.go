package tunnel

import (
	"math"
	"net"
	"sync"
	"time"
)

// pacedConn rate-limits writes before they enter KCP.
//
// Why not pace at FakeTCP WriteTo? kcp-go's post-processing goroutine calls
// the underlying PacketConn.WriteTo from a single goroutine with a fixed-size
// output channel in front of it. If WriteTo sleeps on a rate schedule, that
// goroutine stalls, the channel fills and kcp-go's output callback silently
// drops segments, which KCP then retransmits in a storm. Pacing before
// kcp.NewConn/ServeConn instead spreads application data (TLS records from
// smux) at the configured wire rate: KCP receives small writes, flushes only
// small batches, never fills the bottleneck queue in one burst, and keeps RTT
// and retransmissions low.
type pacedConn struct {
	net.Conn
	mu     sync.Mutex
	rate   float64 // charged wire bytes per second
	factor float64 // charged wire bytes per application byte
	burst  float64 // token bucket burst in charged bytes
	tokens float64
	last   time.Time
}

// kcpWireFactor estimates how many wire bytes one application byte produces
// inside the tunnel: KCP header + AEAD nonce/tag + IP/TCP headers, inflated by
// the FEC parity ratio. tx_rate_kbps keeps its old meaning (approximate wire
// rate of the FakeTCP link), so application writes are charged with this
// factor before comparing against the configured rate.
func kcpWireFactor(mtu, fecData, fecParity int) float64 {
	if mtu <= 0 {
		mtu = DefaultMTU
	}
	mss := mtu - 24 // KCP header
	if mss <= 0 {
		mss = DefaultMTU - 24
	}
	fec := 1.0
	if fecData > 0 && fecParity > 0 {
		fec = float64(fecData+fecParity) / float64(fecData)
	}
	// KCP MTU packet + 24-byte XChaCha20 nonce + 16-byte tag + 40-byte IP/TCP.
	perSeg := float64(mtu + 24 + 16 + 40)
	return fec * perSeg / float64(mss)
}

func newPacedConn(conn net.Conn, wireBytesPerSec int64, factor float64) *pacedConn {
	if factor <= 0 {
		factor = 1
	}
	// Allow a small initial burst (enough for the TLS handshake and one smux
	// control frame) without creating a large standing queue.
	burst := 48 << 10
	return &pacedConn{
		Conn:   conn,
		rate:   float64(wireBytesPerSec),
		factor: factor,
		burst:  float64(burst),
	}
}

// Write charges len(b)*factor against the token bucket and sleeps until the
// tokens are available, then writes to the underlying KCP session. The lock is
// held across the sleep so concurrent writers (rare: smux has a single
// sendLoop) keep arrival order.
func (p *pacedConn) Write(b []byte) (int, error) {
	if len(b) == 0 || p.rate <= 0 {
		return p.Conn.Write(b)
	}
	p.mu.Lock()
	now := time.Now()
	if p.last.IsZero() {
		p.tokens = p.burst
	} else {
		elapsed := now.Sub(p.last).Seconds()
		p.tokens = math.Min(p.burst, p.tokens+elapsed*p.rate)
	}
	p.last = now
	need := float64(len(b)) * p.factor
	if p.tokens < need {
		wait := time.Duration((need - p.tokens) / p.rate * float64(time.Second))
		if wait > 0 {
			time.Sleep(wait)
		}
		p.tokens = 0
		p.last = time.Now()
	} else {
		p.tokens -= need
	}
	p.mu.Unlock()
	return p.Conn.Write(b)
}