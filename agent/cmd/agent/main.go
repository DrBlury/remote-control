package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/drblury/remote-controller/agent/internal/config"
	"github.com/drblury/remote-controller/agent/internal/service"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))

	cfg, err := config.Load()
	if err != nil {
		logger.Error("failed to load config", "error", err)
		os.Exit(1)
	}

	agentService, err := service.New(cfg, logger)
	if err != nil {
		logger.Error("failed to initialize agent service", "error", err)
		os.Exit(1)
	}

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	if err := agentService.Run(ctx); err != nil && err != context.Canceled {
		logger.Error("agent service terminated with error", "error", err)
		os.Exit(1)
	}
}
