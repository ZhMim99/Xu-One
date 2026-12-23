package faketcp

import (
	"testing"
	"time"
)

// TestSendPacerSpacing checks that sendPacer spreads bytes evenly at the
// configured rate: the first segment goes out immediately, the following ones
// are delayed by size/rate.
func TestSendPacerSpacing(t *testing.T) {
	var p sendPacer
	p.rate = 10000 // 10 000 B/s: a 100 byte segment takes 10ms

	start := time.Now()
	for i := 0; i < 5; i++ {
		p.wait(100)
	}
	elapsed := time.Since(start)
	// 5 x 100 bytes at 10 000 B/s: first is immediate, the other four wait
	// ~10ms each -> expect ~40ms. Keep generous bounds for loaded CI machines.
	if elapsed < 30*time.Millisecond {
		t.Fatalf("pacer too fast: 500 bytes at 10kB/s took %v, want >= 30ms", elapsed)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("pacer too slow: took %v", elapsed)
	}
}

// TestSendPacerDisabled checks that a zero rate never blocks.
func TestSendPacerDisabled(t *testing.T) {
	var p sendPacer
	start := time.Now()
	for i := 0; i < 1000; i++ {
		p.wait(1400)
	}
	if d := time.Since(start); d > 200*time.Millisecond {
		t.Fatalf("disabled pacer blocked for %v", d)
	}
}

// TestSetSendRateOnConn checks the PacketConn-level knob (0 disables, >0 sets
// the rate) without touching the network backend.
func TestSetSendRateOnConn(t *testing.T) {
	c := &PacketConn{}
	c.SetSendRate(25000)
	c.pacer.mu.Lock()
	rate := c.pacer.rate
	c.pacer.mu.Unlock()
	if rate != 25000 {
		t.Fatalf("rate = %v, want 25000", rate)
	}
	c.SetSendRate(0)
	c.pacer.mu.Lock()
	rate = c.pacer.rate
	c.pacer.mu.Unlock()
	if rate != 0 {
		t.Fatalf("rate = %v after disable, want 0", rate)
	}
}