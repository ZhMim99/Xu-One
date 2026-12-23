// xuone-client runs on the Windows PC (also works on Linux): it exposes a
// local SOCKS5 proxy (default 127.0.0.1:1080) and forwards every connection
// through the FakeTCP + KCP + TLS 1.3 + smux tunnel to xuone-server.
// On Windows it needs Administrator rights and WinDivert 2.2 (WinDivert.dll +
// WinDivert64.sys next to the exe).
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/ZhMim99/Xu-One/internal/tunnel"
)

var version = "dev"

func main() {
	os.Exit(run())
}

func defaultConfigPath() string {
	if exe, err := os.Executable(); err == nil {
		return filepath.Join(filepath.Dir(exe), "config.json")
	}
	return "config.json"
}

func run() int {
	configPath := flag.String("config", "", "path to config.json (default: config.json next to the exe)")
	socks := flag.String("socks", "", "override SOCKS5 listen address, e.g. 127.0.0.1:1080")
	check := flag.Bool("check", false, "connect once (FakeTCP handshake + TLS + smux), print the result and exit")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Printf("xuone-client %s\n", version)
		return 0
	}
	logger := log.New(os.Stdout, "", log.LstdFlags)

	path := *configPath
	if path == "" {
		path = defaultConfigPath()
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		logger.Printf("read config %s: %v", path, err)
		return 1
	}
	var cfg tunnel.ClientConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		logger.Printf("parse config %s: %v", path, err)
		return 1
	}
	if *socks != "" {
		cfg.SocksListen = *socks
	}
	client, err := tunnel.NewClient(cfg, logger)
	if err != nil {
		logger.Printf("init: %v", err)
		return 1
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if *check {
		cctx, cancel := context.WithTimeout(ctx, 40*time.Second)
		defer cancel()
		if err := client.Check(cctx); err != nil {
			logger.Printf("check failed: %v", err)
			return 1
		}
		return 0
	}

	if err := client.Run(ctx); err != nil {
		logger.Printf("client: %v", err)
		return 1
	}
	logger.Printf("stopped")
	return 0
}