package tunnel

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
)

// Address types used in the client->server request header. The numbering is
// the SOCKS5 one (RFC 1928) so the client can forward the ATYP byte unchanged.
const (
	AtypIPv4   = 1
	AtypDomain = 3
	AtypIPv6   = 4
)

// Server reply codes written on each stream after the request header.
const (
	ReplyOK      byte = 0
	ReplyFailure byte = 1
)

// WriteRequest writes the target address of a stream request:
//
//	[atyp:1][addr (4 bytes | 16 bytes | 1-byte length + domain)][port:2 big-endian]
func WriteRequest(w io.Writer, atyp byte, addr []byte, port uint16) error {
	buf := make([]byte, 0, 2+len(addr)+2)
	buf = append(buf, atyp)
	switch atyp {
	case AtypIPv4:
		if len(addr) != 4 {
			return fmt.Errorf("invalid IPv4 length %d", len(addr))
		}
	case AtypIPv6:
		if len(addr) != 16 {
			return fmt.Errorf("invalid IPv6 length %d", len(addr))
		}
	case AtypDomain:
		if len(addr) == 0 || len(addr) > 255 {
			return fmt.Errorf("invalid domain length %d", len(addr))
		}
		buf = append(buf, byte(len(addr)))
	default:
		return fmt.Errorf("unsupported address type %d", atyp)
	}
	buf = append(buf, addr...)
	buf = binary.BigEndian.AppendUint16(buf, port)
	_, err := w.Write(buf)
	return err
}

// ReadRequest reads a request header written by WriteRequest.
func ReadRequest(r io.Reader) (atyp byte, addr []byte, port uint16, err error) {
	var one [1]byte
	if _, err = io.ReadFull(r, one[:]); err != nil {
		return 0, nil, 0, err
	}
	atyp = one[0]
	switch atyp {
	case AtypIPv4:
		addr = make([]byte, 4)
		_, err = io.ReadFull(r, addr)
	case AtypIPv6:
		addr = make([]byte, 16)
		_, err = io.ReadFull(r, addr)
	case AtypDomain:
		if _, err = io.ReadFull(r, one[:]); err != nil {
			return 0, nil, 0, err
		}
		if one[0] == 0 {
			return 0, nil, 0, errors.New("empty domain name")
		}
		addr = make([]byte, int(one[0]))
		_, err = io.ReadFull(r, addr)
	default:
		return 0, nil, 0, fmt.Errorf("unsupported address type %d", atyp)
	}
	if err != nil {
		return 0, nil, 0, err
	}
	var pb [2]byte
	if _, err = io.ReadFull(r, pb[:]); err != nil {
		return 0, nil, 0, err
	}
	return atyp, addr, binary.BigEndian.Uint16(pb[:]), nil
}

// HostPort formats a request address as "host:port" for net.Dial.
func HostPort(atyp byte, addr []byte, port uint16) string {
	ps := strconv.Itoa(int(port))
	if atyp == AtypDomain {
		return net.JoinHostPort(string(addr), ps)
	}
	return net.JoinHostPort(net.IP(addr).String(), ps)
}

type closeWriter interface {
	CloseWrite() error
}

// Relay copies data in both directions between a and b until both directions
// have finished. When one direction ends, it half-closes the destination
// (CloseWrite) instead of closing it, so the other direction keeps flowing
// until it finishes too. Callers are responsible for closing a and b
// afterwards.
func Relay(a, b io.ReadWriteCloser) {
	done := make(chan struct{}, 2)
	cp := func(dst, src io.ReadWriteCloser) {
		_, _ = io.Copy(dst, src)
		if cw, ok := dst.(closeWriter); ok {
			_ = cw.CloseWrite()
		} else {
			_ = dst.Close()
		}
		done <- struct{}{}
	}
	go cp(a, b)
	go cp(b, a)
	<-done
	<-done
}