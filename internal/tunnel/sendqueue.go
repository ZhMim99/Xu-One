package tunnel

import (
	"io"
	"net"
)

// boundedWriteConn splits writes into at most one KCP MSS-sized chunk before
// passing them to the underlying kcp.UDPSession.
//
// kcp-go v5.6.70 does not export WaitSnd or a per-session queue-limit knob on
// UDPSession. In its WriteBuffers implementation it checks WaitSnd() <
// snd_wnd only once before accepting the whole input slice. A TLS record can
// be up to 16 KiB (~14 segments at MTU 1200), so one Write could overshoot
// the configured kcp_send_window by an entire record. Splitting here makes
// each admitted write at most one segment, so the internal check blocks at
// WaitSnd == snd_wnd and each session's local pending queue
// (snd_queue + snd_buf, i.e. KCP WaitSnd) is bounded exactly by the
// configured kcp_send_window.
//
// The chunk size reserves the worst-case kcp-go v5.6.70 per-packet overhead:
// XChaCha20-Poly1305 nonce (24) + tag (16) + FEC header (6) + KCP header (24).
// It is therefore <= the session's actual MSS even when FEC is enabled, and
// remains safe (just a little smaller) when FEC is disabled.
type boundedWriteConn struct {
	net.Conn
	chunk int
}

func newBoundedWriteConn(conn net.Conn, mtu int) *boundedWriteConn {
	const kcpGoV56Overhead = 24 + 16 + 6 + 24
	chunk := mtu - kcpGoV56Overhead
	if chunk < 64 {
		chunk = 64
	}
	return &boundedWriteConn{Conn: conn, chunk: chunk}
}

func (c *boundedWriteConn) Write(b []byte) (int, error) {
	total := 0
	for len(b) > 0 {
		n := len(b)
		if n > c.chunk {
			n = c.chunk
		}
		wn, err := c.Conn.Write(b[:n])
		total += wn
		if err != nil {
			return total, err
		}
		if wn != n {
			return total, io.ErrShortWrite
		}
		b = b[n:]
	}
	return total, nil
}
