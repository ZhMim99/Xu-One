package tunnel

import (
	"sync/atomic"
	"time"

	"github.com/xtaci/kcp-go/v5"
)

// statsInterval is how often both ends print KCP / FakeTCP counters.
const statsInterval = 5 * time.Second

// kcpSnmp is a point-in-time copy of kcp-go counters. kcp.DefaultSnmp is a
// process-wide struct (shared by every KCP session), updated with atomics.
type kcpSnmp struct {
	RetransSegs  uint64 // retransmitted KCP segments (all causes)
	LostSegs     uint64 // segments inferred as lost
	FECRecovered uint64 // segments recovered by FEC without retransmission
	FECErrs      uint64 // FEC blocks that could not be recovered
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
		InSegs:       atomic.LoadUint64(&s.InSegs),
		OutSegs:      atomic.LoadUint64(&s.OutSegs),
	}
}