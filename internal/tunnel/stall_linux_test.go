//go:build linux

package tunnel

import (
	"context"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ZhMim99/Xu-One/internal/faketcp"
)

// TestBulkDownloadSeekNewConnection covers the "video seek stalls the tunnel"
// regression: several bulk download streams saturate a lossy, rate-limited
// path, then all old streams are closed (browser seek) and a new SOCKS5
// CONNECT must complete within 3 seconds while the smux/KCP buffers stay large.
//
// Run the netem-shaped version inside an isolated netns (FakeTCP port 34131):
//
//	tc qdisc add dev lo root handle 1: prio bands 3
//	tc qdisc add dev lo parent 1:3 handle 30: netem limit 1000 delay 100ms 20ms loss 5% rate 4mbit
//	tc filter add dev lo parent 1: protocol ip prio 1 u32 match ip dport 34131 0xffff flowid 1:3
//	tc filter add dev lo parent 1: protocol ip prio 2 u32 match ip sport 34131 0xffff flowid 1:3
//	XU_STALL_SATURATE_MS=8000 XU_STALL_PAUSE_MS=4000 ./tunnel.test -test.run TestBulkDownloadSeekNewConnection -test.v
//
// Without netem it still runs as a fast loopback smoke test. Tunables via env:
// XU_STALL_STREAMS, XU_STALL_SATURATE_MS, XU_STALL_PAUSE_MS, XU_STALL_TX_RATE,
// XU_STALL_CLIENT_TX_RATE, XU_STALL_TARGET_KBPS, XU_STALL_FEC_DATA,
// XU_STALL_FEC_PARITY, XU_STALL_WINDOW.
func TestBulkDownloadSeekNewConnection(t *testing.T) {
	nStreams := envInt("XU_STALL_STREAMS", 4)
	satMs := envInt("XU_STALL_SATURATE_MS", 8000)
	pauseMs := envInt("XU_STALL_PAUSE_MS", 4000)
	serverTxRate := envInt("XU_STALL_TX_RATE", 0)
	clientTxRate := envInt("XU_STALL_CLIENT_TX_RATE", 0)
	targetRate := int64(envInt("XU_STALL_TARGET_KBPS", 0)) * 1000 / 8
	feat := envInt("XU_STALL_FEC_DATA", DefaultFECData)
	fecp := envInt("XU_STALL_FEC_PARITY", DefaultFECParity)
	window := envInt("XU_STALL_WINDOW", DefaultKCPWindow)
	sendWin := envInt("XU_STALL_SENDWIN", 0)
	recvWin := envInt("XU_STALL_RECVWIN", 0)

	logger := log.New(testLogger{t}, "", log.Lmicroseconds)
	bt := startBulkTarget(t, targetRate)

	// A zero-traffic target used only to measure new-connection setup latency
	// (like a paused video stream or an API request).
	smallLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer smallLn.Close()
	go func() {
		for {
			c, err := smallLn.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				_, _ = io.Copy(io.Discard, c)
				_ = c.Close()
			}(c)
		}
	}()
	smallAddr := smallLn.Addr().(*net.TCPAddr)

	sCert, sKey, err := GenerateCert("xu-one-server", x509.ExtKeyUsageServerAuth)
	if err != nil {
		t.Fatal(err)
	}
	cCert, cKey, err := GenerateCert("xu-one-client", x509.ExtKeyUsageClientAuth)
	if err != nil {
		t.Fatal(err)
	}
	sPin, err := CertPin(sCert)
	if err != nil {
		t.Fatal(err)
	}
	cPin, err := CertPin(cCert)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "server.crt"), sCert)
	writeTestFile(t, filepath.Join(dir, "server.key"), sKey)

	const fakePort = 34131
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv, err := NewServer(ServerConfig{
		Listen:      "127.0.0.1",
		Port:        fakePort,
		CertFile:    filepath.Join(dir, "server.crt"),
		KeyFile:     filepath.Join(dir, "server.key"),
		ClientPin:   cPin,
		MTU:         DefaultMTU,
		MaxSessions: 8,
		FECData:     feat,
		FECParity:   fecp,
		KCPWindow:     window,
		KCPSendWindow: sendWin,
		KCPRecvWindow: recvWin,
		TxRateKBps:    serverTxRate,
		PSK:         testPSK,
	}, logger)
	if err != nil {
		t.Fatal(err)
	}
	srv.AllowLocalTargets = true
	srvErr := make(chan error, 1)
	go func() { srvErr <- srv.Run(ctx) }()

	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	socksAddr := probe.Addr().String()
	_ = probe.Close()

	cli, err := NewClient(ClientConfig{
		Server:      net.JoinHostPort("127.0.0.1", strconv.Itoa(fakePort)),
		CertPin:     sPin,
		ClientCert:  string(cCert),
		ClientKey:   string(cKey),
		SocksListen: socksAddr,
		MTU:         DefaultMTU,
		FECData:     feat,
		FECParity:   fecp,
		KCPWindow:     window,
		KCPSendWindow: sendWin,
		KCPRecvWindow: recvWin,
		TxRateKBps:    clientTxRate,
		PSK:         testPSK,
	}, logger)
	if err != nil {
		t.Fatal(err)
	}
	cliErr := make(chan error, 1)
	go func() { cliErr <- cli.Run(ctx) }()

	select {
	case err := <-srvErr:
		if err != nil {
			t.Skipf("cannot open raw socket in this environment: %v", err)
		}
		t.Fatal("server stopped unexpectedly")
	case <-time.After(500 * time.Millisecond):
	}

	// Wait for the tunnel and record a baseline new-connection time.
	var baseLat time.Duration
	deadline := time.Now().Add(25 * time.Second)
	for {
		c, lat, err := socksConnectDeadline(socksAddr, smallAddr, 20*time.Second)
		if err == nil {
			baseLat = lat
			_ = c.Close()
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("tunnel did not come up: %v", err)
		}
		time.Sleep(300 * time.Millisecond)
	}
	t.Logf("tunnel up: baseline_new_conn=%s send_win=%d recv_win=%d fec=%d/%d server_tx_rate=%d client_tx_rate=%d",
		baseLat.Round(time.Millisecond), cli.cfg.KCPSendWindow, cli.cfg.KCPRecvWindow, feat, fecp, serverTxRate, clientTxRate)

	// 1s monitor of what is flowing through the tunnel.
	monStop := make(chan struct{})
	var monWG sync.WaitGroup
	var lastRx uint64
	var lastSnmp kcpSnmp
	monWG.Add(1)
	start := time.Now()
	go func() {
		defer monWG.Done()
		tk := time.NewTicker(time.Second)
		defer tk.Stop()
		for {
			select {
			case <-monStop:
				return
			case <-tk.C:
				var rx, tx, dropped uint64
				if pc := diagClientPC(cli); pc != nil {
					st := pc.Stats()
					rx, tx, dropped = st.RxBytes, st.TxBytes, st.RxDropped
				}
				sn := readKCPSnmp()
				t.Logf("t=%.1fs client_rx_total=%d rx_delta=%d client_tx_total=%d rx_dropped=%d | kcp retrans_delta=%d lost_delta=%d fec_rec_delta=%d out_delta=%d in_delta=%d",
					time.Since(start).Seconds(), rx, int64(rx-lastRx), tx, dropped,
					sn.RetransSegs-lastSnmp.RetransSegs, sn.LostSegs-lastSnmp.LostSegs,
					sn.FECRecovered-lastSnmp.FECRecovered, sn.OutSegs-lastSnmp.OutSegs, sn.InSegs-lastSnmp.InSegs)
				lastRx = rx
				lastSnmp = sn
			}
		}
	}()

	// 2) Open several bulk download streams ("video ranges") concurrently, as a
	// player does at playback start, then let them saturate the tunnel.
	var oldRead atomic.Int64
	oldConns := make([]net.Conn, nStreams)
	var oldWG sync.WaitGroup
	var connectWG sync.WaitGroup
	openStart := time.Now()
	for i := 0; i < nStreams; i++ {
		connectWG.Add(1)
		go func(i int) {
			defer connectWG.Done()
			c, lat, err := socksConnectDeadline(socksAddr, bt.addr, 20*time.Second)
			if err != nil {
				t.Errorf("old stream %d connect failed after %s: %v", i, lat.Round(time.Millisecond), err)
				return
			}
			t.Logf("old stream %d connected in %s", i, lat.Round(time.Millisecond))
			oldConns[i] = c
			oldWG.Add(1)
			go func(c net.Conn) {
				defer oldWG.Done()
				buf := make([]byte, 64<<10)
				for {
					n, err := c.Read(buf)
					if n > 0 {
						oldRead.Add(int64(n))
					}
					if err != nil {
						return
					}
				}
			}(c)
		}(i)
	}
	connectWG.Wait()
	t.Logf("old streams opened: total=%s active_bulk_conns=%d target_active_conns=%d",
		time.Since(openStart).Round(time.Millisecond), countNonNil(oldConns), bt.active.Load())
	time.Sleep(time.Duration(satMs) * time.Millisecond)
	t.Logf("saturation done: elapsed=%dms old_stream_bytes_read=%d target_active_conns=%d",
		satMs, oldRead.Load(), bt.active.Load())

	// 3) Seek: browser cancels old range requests and immediately opens a new one.
	rxBeforeClose := uint64(0)
	if pc := diagClientPC(cli); pc != nil {
		rxBeforeClose = pc.Stats().RxBytes
	}
	closeAt := time.Now()
	for _, c := range oldConns {
		if c != nil {
			_ = c.Close()
		}
	}
	newC, newLat, newErr := socksConnectDeadline(socksAddr, smallAddr, 25*time.Second)
	rxAfterAttempt := uint64(0)
	if pc := diagClientPC(cli); pc != nil {
		rxAfterAttempt = pc.Stats().RxBytes
	}
	sn := readKCPSnmp()
	t.Logf("seek new-connection: elapsed_since_close=%s latency=%s err=%v rx_bytes_arrived_after_close=%d target_active_conns=%d | cumulative kcp retrans=%d lost=%d fec_rec=%d",
		time.Since(closeAt).Round(time.Millisecond), newLat.Round(time.Millisecond), newErr,
		int64(rxAfterAttempt-rxBeforeClose), bt.active.Load(), sn.RetransSegs, sn.LostSegs, sn.FECRecovered)
	if newErr != nil {
		t.Errorf("new connection after seek failed: %v (latency %s)", newErr, newLat.Round(time.Millisecond))
	} else {
		_ = newC.Close()
	}
	if newLat > 3*time.Second {
		t.Errorf("new connection after seek took %s, want < 3s", newLat.Round(time.Millisecond))
	}

	// 4) "Stop playback for a few seconds": no active streams, then retry.
	t.Logf("pausing %dms (playback stopped)", pauseMs)
	time.Sleep(time.Duration(pauseMs) * time.Millisecond)
	rxBeforePauseRetry := uint64(0)
	if pc := diagClientPC(cli); pc != nil {
		rxBeforePauseRetry = pc.Stats().RxBytes
	}
	c3, lat3, err3 := socksConnectDeadline(socksAddr, smallAddr, 25*time.Second)
	rxAfterPauseRetry := uint64(0)
	if pc := diagClientPC(cli); pc != nil {
		rxAfterPauseRetry = pc.Stats().RxBytes
	}
	t.Logf("after pause new-connection: latency=%s err=%v rx_arrived_during_attempt=%d target_active_conns=%d",
		lat3.Round(time.Millisecond), err3, int64(rxAfterPauseRetry-rxBeforePauseRetry), bt.active.Load())
	if err3 != nil {
		t.Errorf("new connection after pause failed: %v", err3)
	} else {
		_ = c3.Close()
	}

	close(monStop)
	monWG.Wait()
	cancel()
	select {
	case <-cliErr:
	case <-time.After(10 * time.Second):
		t.Error("client did not stop")
	}
	select {
	case <-srvErr:
	case <-time.After(10 * time.Second):
		t.Error("server did not stop")
	}
}

type bulkTarget struct {
	addr   *net.TCPAddr
	ln     net.Listener
	active atomic.Int64
}

func startBulkTarget(t *testing.T, maxRateBytes int64) *bulkTarget {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	bt := &bulkTarget{addr: ln.Addr().(*net.TCPAddr), ln: ln}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			bt.active.Add(1)
			go func(c net.Conn) {
				defer bt.active.Add(-1)
				defer c.Close()
				buf := make([]byte, 32<<10)
				for i := range buf {
					buf[i] = byte(i * 17)
				}
				start := time.Now()
				var sent int64
				for {
					if maxRateBytes > 0 {
						want := time.Duration(float64(sent) / float64(maxRateBytes) * float64(time.Second))
						if d := want - time.Since(start); d > 0 {
							time.Sleep(d)
						}
					}
					n, err := c.Write(buf)
					sent += int64(n)
					if err != nil {
						return
					}
				}
			}(c)
		}
	}()
	t.Cleanup(func() { _ = ln.Close() })
	return bt
}

// socksConnectDeadline is like socksConnect but with a caller-chosen deadline
// and returns the measured time until the SOCKS5 reply arrives.
func socksConnectDeadline(socksAddr string, target *net.TCPAddr, timeout time.Duration) (net.Conn, time.Duration, error) {
	start := time.Now()
	c, err := net.DialTimeout("tcp", socksAddr, 2*time.Second)
	if err != nil {
		return nil, time.Since(start), err
	}
	_ = c.SetDeadline(time.Now().Add(timeout))
	if _, err := c.Write([]byte{5, 1, 0}); err != nil {
		_ = c.Close()
		return nil, time.Since(start), err
	}
	var greeting [2]byte
	if _, err := io.ReadFull(c, greeting[:]); err != nil {
		_ = c.Close()
		return nil, time.Since(start), err
	}
	req := []byte{5, 1, 0}
	if ip4 := target.IP.To4(); ip4 != nil {
		req = append(req, AtypIPv4)
		req = append(req, ip4...)
	} else {
		req = append(req, AtypIPv6)
		req = append(req, target.IP.To16()...)
	}
	req = binary.BigEndian.AppendUint16(req, uint16(target.Port))
	if _, err := c.Write(req); err != nil {
		_ = c.Close()
		return nil, time.Since(start), err
	}
	var rep [10]byte
	if _, err := io.ReadFull(c, rep[:]); err != nil {
		_ = c.Close()
		return nil, time.Since(start), err
	}
	if rep[1] != 0 {
		_ = c.Close()
		return nil, time.Since(start), errors.New("socks5 reply code " + strconv.Itoa(int(rep[1])))
	}
	_ = c.SetDeadline(time.Time{})
	return c, time.Since(start), nil
}

func envInt(name string, def int) int {
	if s := os.Getenv(name); s != "" {
		if n, err := strconv.Atoi(s); err == nil {
			return n
		}
	}
	return def
}

func diagClientPC(cli *Client) *faketcp.PacketConn {
	cli.statMu.Lock()
	defer cli.statMu.Unlock()
	return cli.pc
}

func countNonNil(cs []net.Conn) int {
	n := 0
	for _, c := range cs {
		if c != nil {
			n++
		}
	}
	return n
}