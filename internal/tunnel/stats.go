package tunnel

import (
	"runtime"
	"sync/atomic"
	"time"

	"github.com/xtaci/kcp-go/v5"
)

// statsInterval is how often both ends print KCP / FakeTCP / runtime counters.
const statsInterval = 5 * time.Second

// authTimeout bounds how long a freshly accepted KCP session may stay
// unauthenticated (TLS 1.3 handshake not finished) before it is closed and its
// slot is freed. Such sessions are also the first to be evicted when all
// session slots are in use.
const authTimeout = 10 * time.Second

// kcpSnmp is a point-in-time copy of kcp-go counters. kcp.DefaultSnmp is a
// process-wide struct (shared by every KCP session), updated with atomics.
type kcpSnmp struct {
	RetransSegs  uint64 // retransmitted KCP segments (all causes)
	LostSegs     uint64 // segments inferred as lost
	FECRecovered uint64 // segments recovered by FEC without retransmission
	FECErrs      uint64 // FEC blocks that could not be recovered
	BadCrypto    uint64 // AEAD open failures (kcp.DefaultSnmp.InCsumErrors): wrong key, tampered or foreign packets
	InSegs       uint64 // incoming KCP segments
	OutSegs      uint64 // outgoing KCP segments
}

func readKCPSnmp() kcpSnmp {
	s := kcp.DefaultSnmp
	return kcpSnmp{
		RetransSegs:  atomic.LoadUint64(&s.RetransSegs),
		LostSegs:     atomic.LoadUint64(&s.LostSegs),
		FECRecovered: atomic.LoadUint64(&s.FECRecovered),
		FECErrs:      atomic.LoadUint64(&s.FECErrs),
		BadCrypto:    atomic.LoadUint64(&s.InCsumErrors),
		InSegs:       atomic.LoadUint64(&s.InSegs),
		OutSegs:      atomic.LoadUint64(&s.OutSegs),
	}
}

// runtimeStats returns the number of goroutines and the live heap size in MiB
// for the 5-second log line (long-run leak observation).
func runtimeStats() (goroutines int, heapMiB float64) {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return runtime.NumGoroutine(), float64(ms.HeapAlloc) / (1 << 20)
}