// Command agent runs the headless Git-Sync-Relay client agent for Linux/server
// environments managed by systemd per SPEC v1.0.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"git-sync-hub/internal/agent"
	"git-sync-hub/internal/applog"
)

var (
	version   = "dev"
	buildTime = "-"
)

func main() {
	configPath := flag.String("config", "agent.yaml", "path to agent YAML configuration file")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Printf("git-sync-agent %s (built %s)\n", version, buildTime)
		return
	}

	cfg, err := agent.LoadConfig(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "load config %s: %v\n", *configPath, err)
		os.Exit(1)
	}
	if cfg.ServerURL == "" {
		fmt.Fprintln(os.Stderr, "config error: server_url must be non-empty")
		os.Exit(1)
	}

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		Level: applog.ParseSlogLevel(cfg.LogLevel),
	}))
	logger.Info("git-sync-agent starting",
		"version", version,
		"client_id", cfg.ClientID,
		"server_url", cfg.ServerURL,
		"repos", len(cfg.Repos),
	)

	svc := agent.NewService(cfg, *configPath, logger)
	svc.Start()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	<-ctx.Done()

	logger.Info("shutting down git-sync-agent")
	svc.Stop()
	logger.Info("git-sync-agent stopped")
}
