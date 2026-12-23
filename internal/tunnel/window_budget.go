package tunnel

import (
	"net"
	"sync"
	"sync/atomic"

	"github.com/xtaci/kcp-go/v5"
)

// minSharedSendWindow is the floor for each active session's KCP send window
// when the configured send window is divided across concurrently active
// sessions from the same client address.
const minSharedSendWindow = 64

// serverWindowBudget shares the configured server->client KCP send window
// budget across the sessions one client address has actively transferring.
//
// Without sharing, a pool of P sessions would each keep kcp_send_window
// segments in flight, so P bulk streams put P windows worth of ordered data in
// front of a new stream's reply and can inflate RTT behind bufferbloat. With
// sharing, one active stream still gets the full configured window (no
// single-stream throughput change), while P active streams each get
// base/P (at least minSharedSendWindow), keeping aggregate in-flight bytes at
// roughly the single-session budget.
type serverWindowBudget struct {
	baseSend int
	recv     int

	mu       sync.Mutex
	sessions map[*budgetSession]string // session -> client key
}

type budgetSession struct {
	key    string
	ks     *kcp.UDPSession
	active atomic.Int32

	// cancels maps a server-side smux stream ID to a function that closes its
	// target connection and stream when the client cancels the request
	// (client sends the stream ID over the session's control stream).
	mu      sync.Mutex
	cancels map[uint32]func()
}

func (bs *budgetSession) addCancel(id uint32, fn func()) {
	if bs == nil {
		return
	}
	bs.mu.Lock()
	if bs.cancels == nil {
		bs.cancels = make(map[uint32]func())
	}
	bs.cancels[id] = fn
	bs.mu.Unlock()
}

func (bs *budgetSession) removeCancel(id uint32) {
	if bs == nil {
		return
	}
	bs.mu.Lock()
	delete(bs.cancels, id)
	bs.mu.Unlock()
}

func (bs *budgetSession) cancel(id uint32) {
	if bs == nil {
		return
	}
	bs.mu.Lock()
	fn := bs.cancels[id]
	delete(bs.cancels, id)
	bs.mu.Unlock()
	if fn != nil {
		fn()
	}
}

func newServerWindowBudget(baseSend, recv int) *serverWindowBudget {
	if baseSend <= 0 {
		baseSend = DefaultKCPWindow
	}
	if recv <= 0 {
		recv = DefaultKCPWindow
	}
	return &serverWindowBudget{
		baseSend: baseSend,
		recv:     recv,
		sessions: make(map[*budgetSession]string),
	}
}

// clientKey groups pool sessions from the same client IP. For IPv6, addresses
// in the same /64 are grouped as well (a client may use multiple addresses in
// its delegated prefix).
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

func (b *serverWindowBudget) register(ks *kcp.UDPSession) *budgetSession {
	bs := &budgetSession{key: clientKey(ks.RemoteAddr()), ks: ks}
	b.mu.Lock()
	b.sessions[bs] = bs.key
	b.mu.Unlock()
	b.rebalance(bs.key)
	return bs
}

func (b *serverWindowBudget) unregister(bs *budgetSession) {
	if bs == nil {
		return
	}
	key := bs.key
	b.mu.Lock()
	delete(b.sessions, bs)
	b.mu.Unlock()
	b.rebalance(key)
}

func (b *serverWindowBudget) addActive(bs *budgetSession, delta int32) {
	if bs == nil {
		return
	}
	bs.active.Add(delta)
	b.rebalance(bs.key)
}

func (b *serverWindowBudget) rebalance(key string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	active := 0
	for bs, k := range b.sessions {
		if k == key && bs.active.Load() > 0 {
			active++
		}
	}
	per := b.baseSend
	if active > 0 {
		per = sharedSendWindowSize(b.baseSend, active)
	}
	for bs, k := range b.sessions {
		if k != key {
			continue
		}
		target := b.baseSend
		if bs.active.Load() > 0 {
			target = per
		}
		bs.ks.SetWindowSize(target, b.recv)
	}
}

// sharedSendWindowSize returns the per-session KCP send window when active
// sessions share one configured send-window budget. One active session keeps
// the full base window (single-stream throughput unchanged). With N > 1 active
// sessions each gets base/(2*N) (at least minSharedSendWindow), leaving
// headroom so that the pool's aggregate in-flight queue stays small enough to
// keep new-connection setup well under 3s even on a lossy, buffered link.
func sharedSendWindowSize(base int, active int) int {
	if base <= 0 {
		base = DefaultKCPSendWindow
	}
	if active <= 1 {
		return base
	}
	per := base / (active * 2)
	if per < minSharedSendWindow {
		per = minSharedSendWindow
	}
	if per > base {
		per = base
	}
	return per
}
