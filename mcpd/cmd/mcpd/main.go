package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"pocket-runner/mcpd/internal/api"
	"pocket-runner/mcpd/internal/config"
	"pocket-runner/mcpd/internal/logbus"
	"pocket-runner/mcpd/internal/packs"
	"pocket-runner/mcpd/internal/runner"
)

func main() {
	// Worker mode: strictly contained child process invoked by supervisor
	for _, arg := range os.Args[1:] {
		if arg == "--exec" {
			os.Exit(runner.RunWorker())
		}
	}

	cfg := config.Default()

	defaultDataDir := "./data"
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		defaultDataDir = filepath.Join(home, ".pocket-runner")
	}

	flag.StringVar(&cfg.Host, "host", cfg.Host, "Host address to bind (0.0.0.0 for LAN or 127.0.0.1 for loopback)")
	flag.IntVar(&cfg.Port, "port", cfg.Port, "HTTP/MCP server port")
	flag.StringVar(&cfg.DataDir, "data-dir", defaultDataDir, "Directory for token and verified runtime packs")
	flag.StringVar(&cfg.Token, "token", "", "Bearer token (if empty, loaded or generated in data-dir/token)")
	flag.BoolVar(&cfg.AuthEnabled, "auth", cfg.AuthEnabled, "Require Bearer token on non-loopback (LAN) requests")
	flag.BoolVar(&cfg.RequireLoopAuth, "require-loopback-auth", false, "Require Bearer token even on 127.0.0.1")
	flag.IntVar(&cfg.MaxConcurrency, "max-concurrency", cfg.MaxConcurrency, "Max simultaneous sandboxed executions")
	flag.IntVar(&cfg.DefaultTimeoutMs, "default-timeout-ms", cfg.DefaultTimeoutMs, "Default execution timeout in ms")
	flag.IntVar(&cfg.MaxTimeoutMs, "max-timeout-ms", cfg.MaxTimeoutMs, "Maximum execution timeout in ms")
	flag.IntVar(&cfg.MaxMemMB, "max-mem-mb", cfg.MaxMemMB, "Maximum memory per execution in MB")
	flag.StringVar(&cfg.DNSServer, "dns", "", "Optional DNS server IP:port fallback (useful on Android)")
	flag.Parse()

	config.InitAndroidDNS(cfg.DNSServer)
	cfg.LoadSearchConfig()

	if cfg.Token == "" {
		tok, err := config.LoadOrCreateToken(cfg.DataDir)
		if err != nil {
			log.Fatalf("failed to initialize token: %v", err)
		}
		cfg.Token = tok
	}

	bus := logbus.New(200)
	packMgr, err := packs.NewManager(cfg.PacksDir(), bus, nil)
	if err != nil {
		log.Fatalf("failed to initialize pack manager: %v", err)
	}

	sup := runner.NewSupervisor(cfg, packMgr, bus)
	srvAPI := api.New(cfg, sup, packMgr, bus)

	addr := fmt.Sprintf("%s:%d", cfg.Host, cfg.Port)
	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           srvAPI.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	bus.Publish(logbus.Event{
		Kind:    "server",
		Message: fmt.Sprintf("pocket-runner mcpd listening on http://%s (languages: %v)", addr, sup.AvailableLanguages()),
	})
	log.Printf("pocket-runner mcpd listening on http://%s (data-dir=%s)", addr, cfg.DataDir)

	errCh := make(chan error, 1)
	go func() {
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	select {
	case err := <-errCh:
		log.Fatalf("server error: %v", err)
	case sig := <-sigCh:
		log.Printf("received %s, shutting down...", sig)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(ctx)
	}
}
