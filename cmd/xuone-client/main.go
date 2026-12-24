// xuone-client runs the transplanted kcp-over-tcp client engine (FakeTCP +
// KCP brutal + smux) and exposes a local SOCKS5 proxy.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/ZhMim99/Xu-One/internal/kcoapp"
)

var version = "dev"

func defaultConfigPath() string {
	if exe, err := os.Executable(); err == nil {
		return filepath.Join(filepath.Dir(exe), "kcp.yaml")
	}
	return "kcp.yaml"
}

func main() {
	args := os.Args[1:]
	if len(args) == 1 && (args[0] == "--version" || args[0] == "-version" || args[0] == "version") {
		fmt.Printf("xuone-client %s (core kcp-over-tcp v1.6.1)\n", version)
		return
	}
	if len(args) > 0 && isTopLevel(args[0]) {
		os.Exit(kcoapp.Run(args, os.Stdout, os.Stderr))
	}
	cfgPath := ""
	rest := make([]string, 0, len(args)+2)
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-c" || a == "--c" {
			if i+1 < len(args) {
				cfgPath = args[i+1]
				i++
			}
			continue
		}
		if a == "-config" || a == "--config" {
			if i+1 < len(args) {
				cfgPath = args[i+1]
				i++
			}
			continue
		}
		if strings.HasPrefix(a, "-config=") {
			cfgPath = strings.TrimPrefix(a, "-config=")
			continue
		}
		rest = append(rest, a)
	}
	if cfgPath == "" {
		cfgPath = defaultConfigPath()
	}
	clientArgs := append([]string{"client", "-c", cfgPath}, rest...)
	os.Exit(kcoapp.Run(clientArgs, os.Stdout, os.Stderr))
}

func isTopLevel(a string) bool {
	switch a {
	case "client", "server", "firewall-rules", "clash-provider", "help", "-h", "--help":
		return true
	}
	return false
}