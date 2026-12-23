// Package faketcp carries datagrams inside TCP segments that are sent and
// received without the operating system's TCP stack (raw IP socket on Linux,
// WinDivert on Windows). It does not retransmit, reorder or acknowledge
// reliably: every WriteTo emits exactly one segment, every received segment is
// delivered once. Reliability belongs to the layer above (KCP).
//
// PacketConn implements net.PacketConn so kcp-go can use it directly
// (NewConn2 / NewConn4 on the client, ServeConn on the server).
package faketcp

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

const (
	roleClient = 1
	roleServer = 2

	handshakeRetries  = 5
	handshakeInterval = time.Second
	inboxSize         = 8192 // buffered inbound datagrams per PacketConn (was 1024)
	defaultWindow     = 65535
	// pacedOverhead is the approximate IP+TCP header size charged on top of
	// the payload when a send rate is configured (IPv4 20+20; IPv6 adds 20).
	pacedOverhead = 40
)

// MaxPeers bounds how many remote endpoints a listener tracks at once.
const MaxPeers = 1024

// PeerIdleTimeout is how long a server-side peer may stay silent before its
// state is dropped. Basic hygiene for stage 1; real keepalive is stage 4.
const PeerIdleTimeout = 60 * time.Second

var (
	// ErrNoPeer is returned by WriteTo for an address that has no handshake state.
	ErrNoPeer = errors.New("faketcp: no peer state for address")
	// ErrNotSupported is returned by operations a platform backend lacks.
	ErrNotSupported = errors.New("faketcp: not supported on this platform")
)

// transport is the OS-specific packet I/O backend.
type transport interface {
	// sendSeg transmits one TCP segment to dst. srcPort is always the local
	// fake port. Implementations add the checksum. Not called concurrently.
	sendSeg(dst netip.AddrPort, srcPort, dstPort uint16, seq, ack uint32, flags byte, payload []byte) error
	// recvSeg blocks until the next TCP segment addressed to the local port
	// arrives, copies the TCP segment (no IP header) into buf and returns its
	// length plus the sender's IP. close() must unblock it with an error.
	recvSeg(buf []byte) (n int, src netip.Addr, err error)
	// close releases OS resources and unblocks a pending recvSeg.
	close() error
}

// peer is the fake TCP state of one remote endpoint. All fields are guarded by PacketConn.mu.
type peer struct {
	raddr    netip.AddrPort
	iss      uint32 // our initial sequence number
	sndNxt   uint32 // next sequence number we will put on the wire
	rcvNxt   uint32 // next sequence number we expect from the peer (sent as ack)
	lastSeen time.Time
}

type datagram struct {
	from    netip.AddrPort
	payload []byte
}

// Stats are cumulative counters. They are read with Stats().
type Stats struct {
	rxSegments  atomic.Uint64
	rxBytes     atomic.Uint64
	txSegments  atomic.Uint64
	txBytes     atomic.Uint64
	rxDropped   atomic.Uint64 // inbox full
	rxBad       atomic.Uint64 // malformed header
	rxRST       atomic.Uint64 // RST from a real kernel or a middlebox; ignored
	txErrors    atomic.Uint64
	synOK       atomic.Uint64
	synRejected atomic.Uint64 // MaxPeers reached
}

// StatsSnapshot is a plain-value copy of the counters for logging.
type StatsSnapshot struct {
	Peers       int
	RxSegments  uint64
	RxBytes     uint64
	TxSegments  uint64
	TxBytes     uint64
	RxDropped   uint64
	RxBad       uint64
	RxRST       uint64
	TxErrors    uint64
	SynOK       uint64
	SynRejected uint64
}

// sendPacer spreads outgoing segments evenly in time (bytes per second).
// A zero rate disables pacing. It is safe for concurrent use.
type sendPacer struct {
	mu   sync.Mutex
	rate float64   // bytes per second; <= 0 means unlimited
	next time.Time // earliest time the next byte may be sent
}

// wait blocks until sending n bytes fits the configured rate. The first
// segment after idle passes immediately; following segments are spaced by
// n/rate so bursts are smoothed out (no burst allowance beyond one segment).
func (p *sendPacer) wait(n int) {
	p.mu.Lock()
	if p.rate <= 0 {
		p.mu.Unlock()
		return
	}
	now := time.Now()
	if p.next.Before(now) {
		p.next = now
	}
	d := p.next.Sub(now)
	p.next = p.next.Add(time.Duration(float64(n) / p.rate * float64(time.Second)))
	p.mu.Unlock()
	if d > 0 {
		time.Sleep(d)
	}
}

// PacketConn is a fake TCP endpoint that implements net.PacketConn.
type PacketConn struct {
	tr     transport
	role   int
	local  *net.UDPAddr
	isn    uint32 // client: our initial sequence number
	remote netip.AddrPort
	hsCh   chan uint32 // client: server ISNs from SYN|ACK, filled by readLoop

	mu     sync.Mutex // guards peers, closed; also serialises sends so seq order == wire order
	peers  map[netip.AddrPort]*peer
	closed bool
	pacer  sendPacer

	in   chan datagram
	done chan struct{}
	once sync.Once

	termMu sync.Mutex
	term   error

	dmu       sync.Mutex
	rdl       time.Time
	wdl       time.Time
	rdlNotify chan struct{}

	stats Stats
}

func newPacketConn(role int, tr transport, local *net.UDPAddr, remote netip.AddrPort, isn uint32) *PacketConn {
	c := &PacketConn{
		tr:        tr,
		role:      role,
		local:     local,
		remote:    remote,
		isn:       isn,
		peers:     make(map[netip.AddrPort]*peer),
		in:        make(chan datagram, inboxSize),
		done:      make(chan struct{}),
		rdlNotify: make(chan struct{}),
	}
	if role == roleClient {
		c.hsCh = make(chan uint32, 4)
	}
	go c.readLoop()
	return c
}

// Listen opens a listening fake TCP endpoint on ip:port. The server must pass
// the address that is actually configured on its NIC (never 0.0.0.0 / ::).
// Both IPv4 and IPv6 addresses are supported.
func listen(ip netip.Addr, port int) (*PacketConn, error) {
	if !ip.IsValid() || ip.Is4In6() {
		return nil, errors.New("faketcp: Listen requires an IPv4 or IPv6 address")
	}
	if port <= 0 || port > 65535 {
		return nil, fmt.Errorf("faketcp: invalid port %d", port)
	}
	tr, err := newListenTransport(ip, uint16(port))
	if err != nil {
		return nil, err
	}
	local := &net.UDPAddr{IP: net.IP(ip.AsSlice()), Port: port}
	c := newPacketConn(roleServer, tr, local, netip.AddrPort{}, 0)
	go c.sweepLoop()
	return c, nil
}

// Dial performs the fake TCP handshake with server and returns a ready PacketConn.
// server may be an IPv4 or an IPv6 UDP address (its port is the fake TCP port).
func Dial(server *net.UDPAddr) (*PacketConn, error) {
	if server == nil || server.IP == nil {
		return nil, errors.New("faketcp: nil server address")
	}
	if server.Port <= 0 || server.Port > 65535 {
		return nil, fmt.Errorf("faketcp: invalid server port %d", server.Port)
	}
	var remote netip.AddrPort
	if sip4 := server.IP.To4(); sip4 != nil {
		var s4 [4]byte
		copy(s4[:], sip4)
		remote = netip.AddrPortFrom(netip.AddrFrom4(s4), uint16(server.Port))
	} else if sip16 := server.IP.To16(); sip16 != nil {
		var s16 [16]byte
		copy(s16[:], sip16)
		remote = netip.AddrPortFrom(netip.AddrFrom16(s16), uint16(server.Port))
	} else {
		return nil, errors.New("faketcp: invalid server IP address")
	}

	localIP, err := localIPFor(remote)
	if err != nil {
		return nil, fmt.Errorf("faketcp: determine local IP for %s: %w", remote, err)
	}
	port, err := pickSourcePort(remote.Addr().Is6())
	if err != nil {
		return nil, fmt.Errorf("faketcp: pick local port: %w", err)
	}
	if localIP.Is6() != remote.Addr().Is6() {
		return nil, fmt.Errorf("faketcp: local address %s and server %s are different address families", localIP, remote.Addr())
	}
	local := &net.UDPAddr{IP: net.IP(localIP.AsSlice()), Port: port}

	tr, err := newDialTransport(netip.AddrPortFrom(localIP, uint16(port)), remote)
	if err != nil {
		return nil, err
	}

	isn := randomUint32()
	c := newPacketConn(roleClient, tr, local, remote, isn)

	var peerISN uint32
	ok := false
	for try := 0; try < handshakeRetries && !ok; try++ {
		if err := c.tr.sendSeg(remote, uint16(port), remote.Port(), isn, 0, flagSYN, nil); err != nil {
			c.terminate(fmt.Errorf("send SYN: %w", err))
			return nil, fmt.Errorf("faketcp: send SYN to %s: %w", remote, err)
		}
		timer := time.NewTimer(handshakeInterval)
	wait:
		for {
			select {
			case s := <-c.hsCh:
				peerISN = s
				ok = true
				timer.Stop()
				break wait
			case <-timer.C:
				break wait
			case <-c.done:
				timer.Stop()
				return nil, fmt.Errorf("faketcp: handshake with %s aborted: %w", remote, c.termination())
			}
		}
	}
	if !ok {
		c.terminate(errors.New("handshake timeout"))
		return nil, fmt.Errorf("faketcp: handshake with %s timed out (%d SYN attempts, no SYN|ACK)", remote, handshakeRetries)
	}

	p := &peer{raddr: remote, iss: peerISN, sndNxt: isn + 1, rcvNxt: peerISN + 1, lastSeen: time.Now()}
	c.mu.Lock()
	c.peers[remote] = p
	err = c.sendPeerLocked(p, flagACK, nil)
	c.mu.Unlock()
	if err != nil {
		c.terminate(err)
		return nil, fmt.Errorf("faketcp: send ACK to %s: %w", remote, err)
	}
	return c, nil
}

func (c *PacketConn) readLoop() {
	buf := make([]byte, 65535)
	for {
		n, src, err := c.tr.recvSeg(buf)
		if err != nil {
			c.terminate(err)
			return
		}
		c.handleSegment(buf[:n], src)
	}
}

func (c *PacketConn) handleSegment(b []byte, src netip.Addr) {
	h, err := parseSegment(b)
	if err != nil {
		c.stats.rxBad.Add(1)
		return
	}
	if h.dstPort != uint16(c.local.Port) {
		return // the OS filter should already drop these
	}
	from := netip.AddrPortFrom(src, h.srcPort)
	payload := b[h.off:]
	c.stats.rxSegments.Add(1)

	if h.flags&flagRST != 0 {
		// We never send RST and never expect one. A RST reaching us was made
		// by a real kernel or injected by a middlebox; the fake layer ignores
		// it so that a stray RST cannot kill the tunnel.
		c.stats.rxRST.Add(1)
		return
	}

	switch c.role {
	case roleClient:
		if from != c.remote {
			return
		}
		if h.flags&flagSYN != 0 {
			if h.flags&flagACK != 0 && h.ack == c.isn+1 {
				select {
				case c.hsCh <- h.seq:
				default:
				}
			}
			return
		}
	case roleServer:
		if h.flags&flagSYN != 0 && h.flags&flagACK == 0 {
			c.handleSyn(h, from)
			return
		}
	}

	now := time.Now()
	c.mu.Lock()
	p := c.peers[from]
	if p == nil {
		c.mu.Unlock()
		return // no handshake state for this flow
	}
	p.lastSeen = now
	if len(payload) > 0 {
		if end := h.seq + uint32(len(payload)); seqAfter(end, p.rcvNxt) {
			p.rcvNxt = end
		}
	}
	c.mu.Unlock()

	if len(payload) == 0 {
		return // pure ACK
	}
	c.stats.rxBytes.Add(uint64(len(payload)))
	cp := make([]byte, len(payload))
	copy(cp, payload)
	select {
	case c.in <- datagram{from: from, payload: cp}:
	default:
		c.stats.rxDropped.Add(1) // inbox full: drop, KCP will retransmit
	}
}

// handleSyn answers a client SYN with SYN|ACK and creates (or resets) the peer state.
// Called from readLoop with no locks held.
func (c *PacketConn) handleSyn(h segmentHeader, from netip.AddrPort) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	p := c.peers[from]
	switch {
	case p == nil:
		if len(c.peers) >= MaxPeers {
			c.stats.synRejected.Add(1)
			return
		}
		p = &peer{raddr: from, iss: randomUint32(), rcvNxt: h.seq + 1, lastSeen: time.Now()}
		p.sndNxt = p.iss
		c.peers[from] = p
		c.stats.synOK.Add(1)
	case p.rcvNxt == h.seq+1:
		// Retransmitted SYN for the handshake we already answered: resend SYN|ACK
		// with the same ISN (p.sndNxt is recomputed from p.iss for SYN segments).
	default:
		// Same 4-tuple, new client ISN (client restarted): reset the sequence state.
		p.iss = randomUint32()
		p.sndNxt = p.iss
		p.rcvNxt = h.seq + 1
		p.lastSeen = time.Now()
		c.stats.synOK.Add(1)
	}
	if err := c.sendPeerLocked(p, flagSYN|flagACK, nil); err != nil {
		c.stats.txErrors.Add(1)
	}
}

// sendPeerLocked builds and sends one segment for p. c.mu must be held.
func (c *PacketConn) sendPeerLocked(p *peer, flags byte, payload []byte) error {
	seq := p.sndNxt
	if flags&flagSYN != 0 {
		seq = p.iss
	}
	err := c.tr.sendSeg(p.raddr, uint16(c.local.Port), p.raddr.Port(), seq, p.rcvNxt, flags, payload)
	if err != nil {
		c.stats.txErrors.Add(1)
		return err // sequence numbers do not advance on a failed send
	}
	if flags&flagSYN != 0 {
		p.sndNxt = p.iss + 1
	} else {
		p.sndNxt += uint32(len(payload))
	}
	p.lastSeen = time.Now()
	c.stats.txSegments.Add(1)
	c.stats.txBytes.Add(uint64(len(payload)))
	return nil
}

func (c *PacketConn) sweepLoop() {
	t := time.NewTicker(PeerIdleTimeout / 4)
	defer t.Stop()
	for {
		select {
		case <-c.done:
			return
		case now := <-t.C:
			c.mu.Lock()
			for k, p := range c.peers {
				if now.Sub(p.lastSeen) > PeerIdleTimeout {
					delete(c.peers, k)
				}
			}
			c.mu.Unlock()
		}
	}
}

// SetSendRate limits outgoing FakeTCP data segments to bytesPerSec payload
// bytes per second, spread evenly over time (pacing) instead of bursts.
// Each segment is charged len(payload)+40 bytes (approximate wire size).
// 0 disables the limit. Handshake segments (SYN, SYN|ACK) are never paced.
func (c *PacketConn) SetSendRate(bytesPerSec int64) {
	c.pacer.mu.Lock()
	if bytesPerSec <= 0 {
		c.pacer.rate = 0
	} else {
		c.pacer.rate = float64(bytesPerSec)
	}
	c.pacer.next = time.Time{}
	c.pacer.mu.Unlock()
}

// WriteTo sends p as exactly one fake TCP segment (PSH|ACK) to addr.
// It never retransmits. If a send rate is configured it blocks until the
// segment fits the pacing schedule.
func (c *PacketConn) WriteTo(p []byte, addr net.Addr) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if len(p) > MaxPayload {
		return 0, fmt.Errorf("faketcp: payload of %d bytes exceeds MaxPayload (%d)", len(p), MaxPayload)
	}
	ap, err := addrPortOf(addr)
	if err != nil {
		return 0, err
	}
	// Pace before taking c.mu so waiting does not block incoming segment
	// processing. kcp-go has one writer goroutine per session, so per-peer
	// sequence order is still the wire order.
	c.pacer.wait(len(p) + pacedOverhead)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return 0, net.ErrClosed
	}
	if err := c.writeExpired(); err != nil {
		return 0, err
	}
	p2 := c.peers[ap]
	if p2 == nil {
		return 0, ErrNoPeer
	}
	if err := c.sendPeerLocked(p2, flagPSH|flagACK, p); err != nil {
		return 0, err
	}
	return len(p), nil
}

// ReadFrom returns the payload of the next data segment, with addr set to the
// sender's *net.UDPAddr. It honours SetReadDeadline; on timeout it returns an
// error wrapping os.ErrDeadlineExceeded. After Close it returns net.ErrClosed.
func (c *PacketConn) ReadFrom(p []byte) (int, net.Addr, error) {
	for {
		c.dmu.Lock()
		dl := c.rdl
		notify := c.rdlNotify
		c.dmu.Unlock()

		var timer *time.Timer
		var timerC <-chan time.Time
		if !dl.IsZero() {
			d := time.Until(dl)
			if d <= 0 {
				return 0, nil, os.ErrDeadlineExceeded
			}
			timer = time.NewTimer(d)
			timerC = timer.C
		}
		select {
		case d := <-c.in:
			stopTimer(timer)
			n := copy(p, d.payload)
			return n, udpAddr(d.from), nil
		case <-c.done:
			stopTimer(timer)
			return 0, nil, c.termination()
		case <-notify:
			stopTimer(timer)
			continue
		case <-timerC:
			return 0, nil, os.ErrDeadlineExceeded
		}
	}
}

func stopTimer(t *time.Timer) {
	if t != nil {
		t.Stop()
	}
}

// Close closes the endpoint. Pending and future ReadFrom calls return net.ErrClosed.
func (c *PacketConn) Close() error {
	c.terminate(net.ErrClosed)
	return nil
}

func (c *PacketConn) terminate(err error) {
	c.once.Do(func() {
		c.mu.Lock()
		wasClosed := c.closed
		c.closed = true
		c.mu.Unlock()
		if wasClosed {
			err = net.ErrClosed
		}
		c.termMu.Lock()
		c.term = err
		c.termMu.Unlock()
		close(c.done)
		_ = c.tr.close()
	})
}

func (c *PacketConn) termination() error {
	c.termMu.Lock()
	err := c.term
	c.termMu.Unlock()
	if err == nil {
		return net.ErrClosed
	}
	return err
}

// LocalAddr returns the local fake endpoint as *net.UDPAddr.
func (c *PacketConn) LocalAddr() net.Addr { return c.local }

// SetDeadline sets both the read and the write deadline.
func (c *PacketConn) SetDeadline(t time.Time) error {
	_ = c.SetReadDeadline(t)
	return c.SetWriteDeadline(t)
}

// SetReadDeadline sets the deadline for ReadFrom. A zero value disables it.
// A ReadFrom already blocked is woken up and re-evaluates the new deadline.
func (c *PacketConn) SetReadDeadline(t time.Time) error {
	c.dmu.Lock()
	c.rdl = t
	close(c.rdlNotify)
	c.rdlNotify = make(chan struct{})
	c.dmu.Unlock()
	return nil
}

// SetWriteDeadline sets the deadline for WriteTo. Writes never block; a write
// started after the deadline fails immediately with os.ErrDeadlineExceeded.
func (c *PacketConn) SetWriteDeadline(t time.Time) error {
	c.dmu.Lock()
	c.wdl = t
	c.dmu.Unlock()
	return nil
}

func (c *PacketConn) writeExpired() error {
	c.dmu.Lock()
	dl := c.wdl
	c.dmu.Unlock()
	if !dl.IsZero() && !time.Now().Before(dl) {
		return os.ErrDeadlineExceeded
	}
	return nil
}

// Stats returns a snapshot of the counters.
func (c *PacketConn) Stats() StatsSnapshot {
	c.mu.Lock()
	peers := len(c.peers)
	c.mu.Unlock()
	return StatsSnapshot{
		Peers:       peers,
		RxSegments:  c.stats.rxSegments.Load(),
		RxBytes:     c.stats.rxBytes.Load(),
		TxSegments:  c.stats.txSegments.Load(),
		TxBytes:     c.stats.txBytes.Load(),
		RxDropped:   c.stats.rxDropped.Load(),
		RxBad:       c.stats.rxBad.Load(),
		RxRST:       c.stats.rxRST.Load(),
		TxErrors:    c.stats.txErrors.Load(),
		SynOK:       c.stats.synOK.Load(),
		SynRejected: c.stats.synRejected.Load(),
	}
}

// seqAfter reports whether a is after b in 32-bit sequence space.
func seqAfter(a, b uint32) bool { return int32(a-b) > 0 }

func randomUint32() uint32 {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("faketcp: crypto/rand failed: " + err.Error())
	}
	return binary.BigEndian.Uint32(b[:])
}

// localIPFor returns the local address the routing table would use to reach
// remote. No packet is sent (connect on UDP only does a route lookup).
func localIPFor(remote netip.AddrPort) (netip.Addr, error) {
	network := "udp4"
	if remote.Addr().Is6() {
		network = "udp6"
	}
	conn, err := net.DialUDP(network, nil, udpAddr(remote))
	if err != nil {
		return netip.Addr{}, err
	}
	defer conn.Close()
	la, ok := conn.LocalAddr().(*net.UDPAddr)
	if !ok {
		return netip.Addr{}, errors.New("unexpected local address type")
	}
	ip, ok := netip.AddrFromSlice(la.IP)
	if !ok {
		return netip.Addr{}, errors.New("no local IP address")
	}
	return ip.Unmap(), nil
}

// pickSourcePort returns a free TCP port in 20000-29999. That range is below
// the default ephemeral ranges of both Linux (32768-60999) and Windows
// (49152-65535), so the OS will not hand the same port to a real socket while
// we use it as a fake TCP source port.
func pickSourcePort(v6 bool) (int, error) {
	network := "tcp4"
	var bindIP net.IP = net.IPv4zero
	if v6 {
		network = "tcp6"
		bindIP = net.IPv6zero
	}
	for i := 0; i < 32; i++ {
		port := 20000 + int(randomUint32()%10000)
		ln, err := net.ListenTCP(network, &net.TCPAddr{IP: bindIP, Port: port})
		if err != nil {
			continue // in use or excluded: try another
		}
		_ = ln.Close()
		return port, nil
	}
	return 0, errors.New("no free port in 20000-29999")
}

func addrPortOf(addr net.Addr) (netip.AddrPort, error) {
	ua, ok := addr.(*net.UDPAddr)
	if !ok || ua == nil {
		return netip.AddrPort{}, fmt.Errorf("faketcp: unsupported address type %T (want *net.UDPAddr)", addr)
	}
	a, ok := netip.AddrFromSlice(ua.IP)
	if !ok || ua.Port <= 0 || ua.Port > 65535 {
		return netip.AddrPort{}, fmt.Errorf("faketcp: invalid IP address %v", addr)
	}
	return netip.AddrPortFrom(a.Unmap(), uint16(ua.Port)), nil
}

func udpAddr(ap netip.AddrPort) *net.UDPAddr {
	return &net.UDPAddr{IP: net.IP(ap.Addr().AsSlice()), Port: int(ap.Port())}
}
