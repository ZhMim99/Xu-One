//go:build linux

package faketcp

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"syscall"
	"unsafe"
)

// isTransientSendError reports raw-socket send failures that represent
// temporary kernel buffer pressure and should be treated as packet loss (or
// retried briefly) rather than fatal connection errors.
func isTransientSendError(err error) bool {
	return errors.Is(err, syscall.ENOBUFS) ||
		errors.Is(err, syscall.EAGAIN) ||
		errors.Is(err, syscall.EWOULDBLOCK) ||
		errors.Is(err, syscall.ENOMEM)
}

// linuxTransport sends and receives raw TCP packets through an
// AF_INET/AF_INET6 SOCK_RAW socket with IPPROTO_TCP. The kernel strips the IP
// header on receive (verified for IPv4 with Go 1.23 on Linux 6.6; IPv6 raw
// sockets on Linux never deliver the IPv6 header) and builds it on send.
type linuxTransport struct {
	conn    *net.IPConn
	isV6    bool
	local4  [4]byte
	local16 [16]byte
	segBuf  []byte // scratch buffer for outgoing segments; only used with PacketConn.mu held
}

// Listen opens a fake TCP listener on ip:port. On Linux it is a raw
// ip4:tcp / ip6:tcp socket bound to ip and requires root or CAP_NET_RAW.
func Listen(ip net.IP, port int) (*PacketConn, error) {
	return ListenWithOptions(ip, port, Options{})
}

// ListenWithOptions is Listen with handshake hygiene / pre-auth options.
func ListenWithOptions(ip net.IP, port int, opts Options) (*PacketConn, error) {
	if ip4 := ip.To4(); ip4 != nil {
		var b [4]byte
		copy(b[:], ip4)
		return listen(netip.AddrFrom4(b), port, opts)
	}
	if len(ip) == net.IPv6len {
		if ip16 := ip.To16(); ip16 != nil {
			var b [16]byte
			copy(b[:], ip16)
			return listen(netip.AddrFrom16(b), port, opts)
		}
	}
	return nil, errors.New("faketcp: Listen requires an IPv4 or IPv6 address")
}

func newListenTransport(ip netip.Addr, port uint16) (transport, error) {
	return newLinuxTransport(ip, port)
}

func newDialTransport(local, _ netip.AddrPort) (transport, error) {
	return newLinuxTransport(local.Addr(), local.Port())
}

func newLinuxTransport(localIP netip.Addr, localPort uint16) (*linuxTransport, error) {
	network := "ip4:tcp"
	if localIP.Is6() {
		network = "ip6:tcp"
	}
	conn, err := net.ListenIP(network, &net.IPAddr{IP: net.IP(localIP.AsSlice())})
	if err != nil {
		return nil, fmt.Errorf("faketcp: open raw %s socket on %s: %w (needs root or CAP_NET_RAW)", network, localIP, err)
	}
	_ = conn.SetReadBuffer(4 << 20)
	_ = conn.SetWriteBuffer(4 << 20)
	t := &linuxTransport{conn: conn, isV6: localIP.Is6(), segBuf: make([]byte, maxSegmentSize)}
	if t.isV6 {
		copy(t.local16[:], localIP.AsSlice())
	} else {
		t.local4 = localIP.As4()
		// The classic BPF filter below is written for the IPv4 header layout
		// (verified for ip4:tcp). IPv6 segments are filtered by destination
		// port in PacketConn.handleSegment instead.
		if err := attachPortFilter(conn, localPort); err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("faketcp: attach BPF filter for tcp dst port %d: %w", localPort, err)
		}
	}
	return t, nil
}

// attachPortFilter installs a classic BPF program on the raw socket that keeps
// only IPv4 TCP segments whose destination port equals port. Without it the
// socket receives every TCP segment addressed to the host. On an
// AF_INET/SOCK_RAW socket the filter sees the packet starting at the IPv4
// header (verified on Linux 6.6).
func attachPortFilter(conn *net.IPConn, port uint16) error {
	prog := []syscall.SockFilter{
		{Code: 0x30, K: 9},                          // ldb  [9]              ; ip protocol
		{Code: 0x15, Jt: 0, Jf: 4, K: 6},            // jeq  #6               ; TCP?
		{Code: 0xb1, K: 0},                          // ldxb 4*([0]&0xf)      ; IP header length
		{Code: 0x48, K: 2},                          // ldh  [x+2]            ; TCP destination port
		{Code: 0x15, Jt: 1, Jf: 0, K: uint32(port)}, // jeq  #port
		{Code: 0x06, K: 0},                          // ret  #0               ; drop
		{Code: 0x06, K: 0x00040000},                 // ret  #262144          ; accept
	}
	fprog := struct {
		Len    uint16
		_      [6]byte
		Filter *syscall.SockFilter
	}{Len: uint16(len(prog)), Filter: &prog[0]}
	rc, err := conn.SyscallConn()
	if err != nil {
		return err
	}
	var sockErr error
	if err := rc.Control(func(fd uintptr) {
		_, _, errno := syscall.Syscall6(syscall.SYS_SETSOCKOPT, fd,
			syscall.SOL_SOCKET, syscall.SO_ATTACH_FILTER,
			uintptr(unsafe.Pointer(&fprog)), unsafe.Sizeof(fprog), 0)
		if errno != 0 {
			sockErr = errno
		}
	}); err != nil {
		return err
	}
	return sockErr
}

func (t *linuxTransport) sendSeg(dst netip.AddrPort, srcPort, dstPort uint16, seq, ack uint32, flags byte, payload []byte) error {
	seg := buildSegment(t.segBuf, srcPort, dstPort, seq, ack, flags, defaultWindow, payload)
	if t.isV6 {
		dst16 := dst.Addr().As16()
		binary.BigEndian.PutUint16(seg[16:18], tcpChecksum6(t.local16, dst16, seg))
		if _, err := t.conn.WriteToIP(seg, &net.IPAddr{IP: net.IP(dst16[:])}); err != nil {
			return fmt.Errorf("faketcp: raw send to %s: %w", dst, err)
		}
		return nil
	}
	dst4 := dst.Addr().As4()
	binary.BigEndian.PutUint16(seg[16:18], tcpChecksum(t.local4, dst4, seg))
	if _, err := t.conn.WriteToIP(seg, &net.IPAddr{IP: net.IP(dst4[:])}); err != nil {
		return fmt.Errorf("faketcp: raw send to %s: %w", dst, err)
	}
	return nil
}

func (t *linuxTransport) recvSeg(buf []byte) (int, netip.Addr, error) {
	n, addr, err := t.conn.ReadFromIP(buf)
	if err != nil {
		return 0, netip.Addr{}, err
	}
	if t.isV6 {
		ip16 := addr.IP.To16()
		if ip16 == nil || len(addr.IP) != net.IPv6len {
			return 0, netip.Addr{}, errors.New("faketcp: raw read from a non-IPv6 source")
		}
		var b [16]byte
		copy(b[:], ip16)
		return n, netip.AddrFrom16(b), nil
	}
	ip4 := addr.IP.To4()
	if ip4 == nil {
		return 0, netip.Addr{}, errors.New("faketcp: raw read from a non-IPv4 source")
	}
	var b [4]byte
	copy(b[:], ip4)
	return n, netip.AddrFrom4(b), nil
}

func (t *linuxTransport) close() error { return t.conn.Close() }