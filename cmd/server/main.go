// Command server runs the stateless Git-Sync-Relay server per SPEC v1.0.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"git-sync-hub/internal/applog"
	"git-sync-hub/internal/server"
)

var (
	version   = "dev"
	buildTime = "-"
)

func main() {
	configPath := flag.String("config", "server.yaml", "path to server YAML configuration file")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Printf("git-relay-server %s (built %s)\n", version, buildTime)
		return
	}

	cfg, err := server.LoadConfig(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "load config %s: %v\n", *configPath, err)
		os.Exit(1)
	}
	if cfg.Auth.WSToken == "" {
		fmt.Fprintln(os.Stderr, "config error: auth.ws_token must be non-empty")
		os.Exit(1)
	}

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		Level: applog.ParseSlogLevel(cfg.LogLevel),
	}))

	relay := server.New(cfg, logger)
	httpSrv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           relay,
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		logger.Info("git-relay-server starting",
			"addr", cfg.ListenAddr,
			"version", version,
			"ping_sec", cfg.Heartbeat.PingIntervalSec,
			"pong_sec", cfg.Heartbeat.PongTimeoutSec,
		)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		if err != nil {
			logger.Error("server failed", "err", err)
			os.Exit(1)
		}
	case <-ctx.Done():
		logger.Info("shutting down git-relay-server")
		relay.Hub().CloseAll()
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := httpSrv.Shutdown(shutCtx); err != nil {
			logger.Error("graceful shutdown failed", "err", err)
			os.Exit(1)
		}
		logger.Info("git-relay-server stopped")
	}
}
