package tunnel

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xtaci/kcp-go/v5"
	"github.com/xtaci/smux"

	"github.com/ZhMim99/Xu-One/internal/faketcp"
)

// Client exposes a local SOCKS5 proxy and forwards every connection through a
// FakeTCP/KCP tunnel to the server.
type Client struct {
	cfg     ClientConfig
	tlsConf *tls.Config
	logger  *log.Logger
	block   kcp.BlockCrypt
	synAuth *synAuth
	verifyIn func([]byte) bool // authenticates inbound (server->client) KCP payloads

	mu   sync.RWMutex
	sess *smux.Session

	// Current tunnel layers, used by statsLoop (5s counters).
	statMu sync.Mutex
	pc     *faketcp.PacketConn
	ks     *kcp.UDPSession
}

// NewClient validates the config and builds the pinned TLS client config.
func NewClient(cfg ClientConfig, logger *log.Logger) (*Client, error) {
	if err := cfg.Normalize(); err != nil {
		return nil, err
	}
	tlsConf, err := ClientTLSConfig([]byte(cfg.ClientCert), []byte(cfg.ClientKey), cfg.CertPin)
	if err != nil {
		return nil, err
	}
	block, err := newKCPBlock(cfg.PSK, true)
	if err != nil {
		return nil, err
	}
	synAuth, err := newSynAuth(cfg.PSK)
	if err != nil {
		return nil, err
	}
	verifyIn, err := newPayloadVerifier(cfg.PSK, false)
	if err != nil {
		return nil, err
	}
	if logger == nil {
		logger = log.New(os.Stdout, "", log.LstdFlags)
	}
	return &Client{cfg: cfg, tlsConf: tlsConf, logger: logger, block: block, synAuth: synAuth, verifyIn: verifyIn}, nil
}

// Run starts the SOCKS5 listener and keeps the tunnel connected until ctx is
// cancelled.
func (c *Client) Run(ctx context.Context) error {
	ln, err := net.Listen("tcp", c.cfg.SocksListen)
	if err != nil {
		return fmt.Errorf("listen SOCKS5 on %s: %w", c.cfg.SocksListen, err)
	}
	defer ln.Close()
	c.logger.Printf("SOCKS5 proxy listening on %s -> tunnel to %s (FakeTCP+SYN-HMAC, KCP XChaCha20-Poly1305 fec=%d/%d kcp_send=%d kcp_recv=%d mtu=%d tx_rate=%dkbps)",
		ln.Addr(), c.cfg.Server, c.cfg.FECData, c.cfg.FECParity, c.cfg.KCPSendWindow, c.cfg.KCPRecvWindow, c.cfg.MTU, c.cfg.TxRateKBps)

	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	go c.statsLoop(ctx)
	go c.maintain(ctx)

	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("accept: %w", err)
		}
		go c.serveSocks(conn)
	}
}

// Check opens one tunnel session (FakeTCP handshake, KCP, TLS 1.3 mutual
// pinning) and closes it again. It is used by `xuone-client -check`.
func (c *Client) Check(ctx context.Context) error {
	start := time.Now()
	sm, cleanup, err := c.dialOnce(ctx)
	if err != nil {
		return err
	}
	cleanup()
	c.logger.Printf("tunnel check ok in %s (FakeTCP handshake + TLS 1.3 mutual pinning + smux)", time.Since(start).Round(time.Millisecond))
	_ = sm
	return nil
}

func (c *Client) setSession(s *smux.Session) {
	c.mu.Lock()
	c.sess = s
	c.mu.Unlock()
}

func (c *Client) setCurrent(pc *faketcp.PacketConn, ks *kcp.UDPSession) {
	c.statMu.Lock()
	c.pc = pc
	c.ks = ks
	c.statMu.Unlock()
}

// statsLoop prints KCP retransmission / loss / FEC-recovery counters and the
// FakeTCP receive-drop counter every statsInterval (5s). KCP counters are
// process-wide (kcp-go keeps them in kcp.DefaultSnmp); rx_dropped counts
// datagrams dropped locally because the FakeTCP inbox was full.
func (c *Client) statsLoop(ctx context.Context) {
	t := time.NewTicker(statsInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c.statMu.Lock()
			pc, ks := c.pc, c.ks
			c.statMu.Unlock()
			ksn := readKCPSnmp()
			var rxDropped, rxReplay, rxBadAuth uint64
			var srtt int32
			var rto uint32
			if pc != nil {
				st := pc.Stats()
				rxDropped = st.RxDropped
				rxReplay = st.RxReplay
				rxBadAuth = st.RxBadAuth
			}
			if ks != nil {
				srtt = ks.GetSRTT()
				rto = ks.GetRTO()
			}
			goro, heap := runtimeStats()
			c.logger.Printf("kcp stats retrans=%d lost=%d fec_recovered=%d fec_errs=%d bad_crypto=%d rx_dropped=%d rx_replay=%d rx_bad_auth=%d in_seg=%d out_seg=%d srtt_ms=%d rto_ms=%d connected=%t goroutines=%d heap_mb=%.1f",
				ksn.RetransSegs, ksn.LostSegs, ksn.FECRecovered, ksn.FECErrs, ksn.BadCrypto, rxDropped, rxReplay, rxBadAuth, ksn.InSegs, ksn.OutSegs, srtt, rto, ks != nil, goro, heap)
		}
	}
}

func (c *Client) getSession() *smux.Session {
	c.mu.RLock()
	s := c.sess
	c.mu.RUnlock()
	return s
}

// maintain dials the tunnel and re-dials whenever the session dies.
func (c *Client) maintain(ctx context.Context) {
	for {
		if ctx.Err() != nil {
			return
		}
		sm, cleanup, err := c.dialOnce(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			c.logger.Printf("tunnel connect failed: %v (retrying in 2s)", err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
			continue
		}
		c.setSession(sm)
		c.logger.Printf("tunnel up")
		select {
		case <-sm.CloseChan():
			c.logger.Printf("tunnel closed by peer or keepalive timeout: reconnecting")
		case <-ctx.Done():
		}
		c.setSession(nil)
		cleanup()
		if ctx.Err() != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

// clientIdleTimeout is how long the client tolerates receiving no bytes at all
// from the server before treating the tunnel as dead and reconnecting. smux on
// both ends sends a keepalive NOP every 10s, so a healthy link (even idle or
// lossy) always delivers inbound bytes well within this window. Without this
// watchdog smux only notices a dead peer after two 30s keepalive intervals
// (~60s), which made recovery after a server restart take about a minute.
const clientIdleTimeout = 35 * time.Second

// livenessConn refreshes a read deadline before every Read once active is set
// (i.e. after the TLS handshake, where the fixed handshake deadline applies).
// If a Read hits that deadline, smux v1.5.63 only stops its recvLoop without
// closing the Session, so onDead is invoked to close the session explicitly
// and let maintain() reconnect.
type livenessConn struct {
	net.Conn
	timeout time.Duration
	active  atomic.Bool
	onDead  atomic.Pointer[func()]

	fired atomic.Bool
}

func (c *livenessConn) Read(p []byte) (int, error) {
	if c.active.Load() {
		_ = c.Conn.SetReadDeadline(time.Now().Add(c.timeout))
	}
	n, err := c.Conn.Read(p)
	if err != nil && c.active.Load() {
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() && c.fired.CompareAndSwap(false, true) {
			if f := c.onDead.Load(); f != nil {
				(*f)()
			}
		}
	}
	return n, err
}

// dialOnce performs FakeTCP handshake -> KCP session -> TLS 1.3 handshake ->
// smux client session. The returned cleanup closes all layers.
func (c *Client) dialOnce(ctx context.Context) (*smux.Session, func(), error) {
	raddr, err := net.ResolveUDPAddr("udp", c.cfg.Server)
	if err != nil {
		return nil, nil, fmt.Errorf("resolve %s: %w", c.cfg.Server, err)
	}
	pc, err := faketcp.DialWithOptions(raddr, faketcp.Options{
		SynAuth:       c.synAuth,
		VerifyPayload: c.verifyIn,
	})
	if err != nil {
		return nil, nil, err
	}
	ks, err := kcp.NewConn2(raddr, c.block, c.cfg.FECData, c.cfg.FECParity, pc)
	if err != nil {
		_ = pc.Close()
		return nil, nil, fmt.Errorf("kcp session: %w", err)
	}
	configureKCP(ks, c.cfg.MTU, c.cfg.KCPSendWindow, c.cfg.KCPRecvWindow)

	// Pace before KCP (not in FakeTCP WriteTo) so kcp-go's post-processing
	// goroutine never blocks on the rate schedule; see pacedConn.
	var transport net.Conn = ks
	if rate := txBytesPerSec(c.cfg.TxRateKBps); rate > 0 {
		transport = newPacedConn(ks, rate, kcpWireFactor(c.cfg.MTU, c.cfg.FECData, c.cfg.FECParity))
	}
	lc := &livenessConn{Conn: transport, timeout: clientIdleTimeout}
	tlsConn := tls.Client(lc, c.tlsConf)
	_ = tlsConn.SetDeadline(time.Now().Add(authTimeout))
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		_ = ks.Close()
		_ = pc.Close()
		return nil, nil, fmt.Errorf("TLS handshake: %w", err)
	}
	_ = tlsConn.SetDeadline(time.Time{})
	lc.active.Store(true)

	sm, err := smux.Client(tlsConn, newSmuxConfig())
	if err != nil {
		_ = tlsConn.Close()
		_ = ks.Close()
		_ = pc.Close()
		return nil, nil, fmt.Errorf("smux client: %w", err)
	}
	closeSm := func() { _ = sm.Close() }
	lc.onDead.Store(&closeSm)
	c.setCurrent(pc, ks)
	cleanup := func() {
		c.setCurrent(nil, nil)
		_ = sm.Close()
		_ = tlsConn.Close()
		_ = ks.Close()
		_ = pc.Close()
	}
	return sm, cleanup, nil
}

// bufferedConn lets Relay read bytes that were already buffered by bufio.
type bufferedConn struct {
	net.Conn
	r io.Reader
}

func (b *bufferedConn) Read(p []byte) (int, error) { return b.r.Read(p) }

func (b *bufferedConn) CloseWrite() error {
	if cw, ok := b.Conn.(closeWriter); ok {
		return cw.CloseWrite()
	}
	return b.Conn.Close()
}

// serveSocks handles one local SOCKS5 connection (RFC 1928, CONNECT only).
func (c *Client) serveSocks(local net.Conn) {
	defer local.Close()
	_ = local.SetDeadline(time.Now().Add(20 * time.Second))

	br := bufio.NewReader(local)
	var greeting [2]byte
	if _, err := io.ReadFull(br, greeting[:]); err != nil || greeting[0] != 5 {
		return
	}
	methods := make([]byte, int(greeting[1]))
	if _, err := io.ReadFull(br, methods); err != nil {
		return
	}
	// No authentication on the loopback listener: accept any method and pick
	// "no authentication required".
	if _, err := local.Write([]byte{5, 0}); err != nil {
		return
	}

	var head [4]byte
	if _, err := io.ReadFull(br, head[:]); err != nil || head[0] != 5 {
		return
	}
	cmd, atyp := head[1], head[3]
	var addr []byte
	switch atyp {
	case AtypIPv4:
		addr = make([]byte, 4)
		if _, err := io.ReadFull(br, addr); err != nil {
			return
		}
	case AtypIPv6:
		addr = make([]byte, 16)
		if _, err := io.ReadFull(br, addr); err != nil {
			return
		}
	case AtypDomain:
		lb, err := br.ReadByte()
		if err != nil || lb == 0 {
			return
		}
		addr = make([]byte, int(lb))
		if _, err := io.ReadFull(br, addr); err != nil {
			return
		}
	default:
		writeSocksReply(local, 0x08) // address type not supported
		return
	}
	var pb [2]byte
	if _, err := io.ReadFull(br, pb[:]); err != nil {
		return
	}
	port := uint16(pb[0])<<8 | uint16(pb[1])

	if cmd != 0x01 { // only CONNECT is supported
		writeSocksReply(local, 0x07)
		return
	}

	sm := c.getSession()
	if sm == nil || sm.IsClosed() {
		writeSocksReply(local, 0x01) // general failure: tunnel not connected yet
		return
	}
	stream, err := sm.OpenStream()
	if err != nil {
		writeSocksReply(local, 0x01)
		return
	}
	defer stream.Close()

	_ = stream.SetDeadline(time.Now().Add(15 * time.Second))
	if err := WriteRequest(stream, atyp, addr, port); err != nil {
		writeSocksReply(local, 0x01)
		return
	}
	var rep [1]byte
	if _, err := io.ReadFull(stream, rep[:]); err != nil || rep[0] != ReplyOK {
		writeSocksReply(local, 0x05) // connection refused by the far end
		return
	}
	_ = stream.SetDeadline(time.Time{})
	if err := writeSocksReply(local, 0x00); err != nil {
		return
	}

	_ = local.SetDeadline(time.Time{})
	Relay(&bufferedConn{Conn: local, r: br}, stream)
}

func writeSocksReply(w io.Writer, code byte) error {
	_, err := w.Write([]byte{5, code, 0, 1, 0, 0, 0, 0, 0, 0})
	return err
}