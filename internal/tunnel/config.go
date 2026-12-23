// Package tunnel implements the Xu-One proxy: a SOCKS5 listener on the client,
// tunnelled through KCP (stream mode) over FakeTCP, wrapped in TLS 1.3 with
// pinned mutual certificates and multiplexed with smux.
package tunnel

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

const (
	// DefaultMTU is the KCP MTU. The FakeTCP transport carries up to
	// faketcp.MaxPayload (1440) bytes per segment, so 1200 leaves room for
	// KCP/FEC headers and stays below the IPv6 minimum-link MTU (1280).
	DefaultMTU = 1200
	// DefaultSocksListen is where the client exposes a local SOCKS5 proxy.
	DefaultSocksListen = "127.0.0.1:1080"
	// DefaultServerPort is the default fake-TCP port the server listens on.
	DefaultServerPort = 4000
	// DefaultMaxSessions bounds concurrent KCP sessions on the server.
	DefaultMaxSessions = 64
)

// ClientConfig is the client's config.json and the payload of the install
// bundle printed by the server installer.
type ClientConfig struct {
	Server      string `json:"server"`       // host:port of the fake-TCP server, e.g. "[2407:d840:21:114:514::60]:4000"
	CertPin     string `json:"cert_pin"`     // base64(SHA-256(DER(server certificate)))
	ClientCert  string `json:"client_cert"`  // PEM
	ClientKey   string `json:"client_key"`   // PEM (PKCS#8 private key)
	SocksListen string `json:"socks_listen"` // default 127.0.0.1:1080
	MTU         int    `json:"mtu"`          // KCP MTU, default 1200
}

// Normalize validates the config and fills defaults.
func (c *ClientConfig) Normalize() error {
	c.Server = strings.TrimSpace(c.Server)
	switch {
	case c.Server == "":
		return errors.New("config: server is empty")
	case c.CertPin == "":
		return errors.New("config: cert_pin is empty")
	case c.ClientCert == "" || c.ClientKey == "":
		return errors.New("config: client_cert / client_key is empty")
	}
	if c.SocksListen == "" {
		c.SocksListen = DefaultSocksListen
	}
	if c.MTU == 0 {
		c.MTU = DefaultMTU
	}
	if c.MTU < 576 || c.MTU > faketcpMaxPayloadLimit {
		return fmt.Errorf("config: mtu %d out of range 576..%d", c.MTU, faketcpMaxPayloadLimit)
	}
	return nil
}

// faketcpMaxPayloadLimit mirrors faketcp.MaxPayload so config does not need to
// import the faketcp package.
const faketcpMaxPayloadLimit = 1440

// EncodeBundle packs the config into a URL-safe base64 string that can be
// pasted into the Windows installer (-Bundle).
func (c ClientConfig) EncodeBundle() (string, error) {
	raw, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// DecodeBundle unpacks a string produced by EncodeBundle.
func DecodeBundle(s string) (ClientConfig, error) {
	var c ClientConfig
	s = strings.TrimSpace(s)
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		if raw2, err2 := base64.StdEncoding.DecodeString(s); err2 == nil {
			raw = raw2
		} else {
			return c, fmt.Errorf("config: bundle is not valid base64: %w", err)
		}
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return c, fmt.Errorf("config: bundle is not valid JSON: %w", err)
	}
	return c, c.Normalize()
}

// ServerConfig is the server's /etc/xu-one/config.json.
type ServerConfig struct {
	Listen      string `json:"listen"`       // local IP to bind the raw socket to; empty = auto-detect a global unicast address
	Port        int    `json:"port"`         // fake-TCP port, default 4000
	CertFile    string `json:"cert_file"`    // PEM server certificate
	KeyFile     string `json:"key_file"`     // PEM PKCS#8 server private key
	ClientPin   string `json:"client_pin"`   // base64(SHA-256(DER(client certificate)))
	MTU         int    `json:"mtu"`          // KCP MTU, default 1200
	MaxSessions int    `json:"max_sessions"` // concurrent KCP sessions, default 64
}

// Normalize validates the config and fills defaults.
func (c *ServerConfig) Normalize() error {
	c.Listen = strings.TrimSpace(c.Listen)
	if c.Port == 0 {
		c.Port = DefaultServerPort
	}
	if c.Port < 1 || c.Port > 65535 {
		return fmt.Errorf("config: port %d out of range", c.Port)
	}
	if c.CertFile == "" || c.KeyFile == "" {
		return errors.New("config: cert_file / key_file is empty")
	}
	if c.ClientPin == "" {
		return errors.New("config: client_pin is empty")
	}
	if c.MTU == 0 {
		c.MTU = DefaultMTU
	}
	if c.MTU < 576 || c.MTU > faketcpMaxPayloadLimit {
		return fmt.Errorf("config: mtu %d out of range 576..%d", c.MTU, faketcpMaxPayloadLimit)
	}
	if c.MaxSessions == 0 {
		c.MaxSessions = DefaultMaxSessions
	}
	if c.MaxSessions < 0 {
		return errors.New("config: max_sessions must be positive")
	}
	return nil
}