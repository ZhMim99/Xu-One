// xuone-server runs on the Debian/Linux server: it listens for FakeTCP
// segments (raw socket, needs root or CAP_NET_RAW), terminates KCP + TLS 1.3
// (mutual certificate pinning) + smux, and proxies every stream to the TCP
// target requested by the client.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	_ "net/http/pprof"
	"os"
	"os/signal"
	"syscall"

	"github.com/ZhMim99/Xu-One/internal/tunnel"
)

var version = "dev"

func main() {
	os.Exit(run())
}

func run() int {
	configPath := flag.String("config", "/etc/xu-one/config.json", "path to server config.json")
	listen := flag.String("listen", "", "override listen IP (must be an address on this host)")
	port := flag.Int("port", 0, "override fake-TCP port")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Printf("xuone-server %s\n", version)
		return 0
	}
	logger := log.New(os.Stdout, "", log.LstdFlags)
	if addr := os.Getenv("XU_PPROF_ADDR"); addr != "" {
		go func() {
			if err := http.ListenAndServe(addr, nil); err != nil {
				logger.Printf("pprof: %v", err)
			}
		}()
	}

	raw, err := os.ReadFile(*configPath)
	if err != nil {
		logger.Printf("read config %s: %v", *configPath, err)
		return 1
	}
	var cfg tunnel.ServerConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		logger.Printf("parse config %s: %v", *configPath, err)
		return 1
	}
	if *listen != "" {
		cfg.Listen = *listen
	}
	if *port != 0 {
		cfg.Port = *port
	}
	srv, err := tunnel.NewServer(cfg, logger)
	if err != nil {
		logger.Printf("init: %v", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := srv.Run(ctx); err != nil {
		logger.Printf("server: %v", err)
		return 1
	}
	logger.Printf("stopped")
	return 0
}
