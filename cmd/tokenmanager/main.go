package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/AkaseToshiyuki/TokenManager/internal/app"
	"github.com/AkaseToshiyuki/TokenManager/internal/config"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Getenv, os.Stderr))
}

func run(ctx context.Context, arguments []string, getenv func(string) string, stderr io.Writer) int {
	flags := flag.NewFlagSet("tokenmanager", flag.ContinueOnError)
	flags.SetOutput(stderr)
	configPath := flags.String("config", getenv("TOKENMANAGER_CONFIG"), "path to YAML configuration (defaults are used when empty)")
	if err := flags.Parse(arguments); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintln(stderr, "tokenmanager: unexpected positional arguments")
		return 2
	}

	cfg, err := config.Load(*configPath)
	if err != nil {
		bootstrapLogger(stderr).Error("configuration failed", "error", err)
		return 1
	}
	logger, err := app.NewLogger(stderr, cfg.Logging.Level)
	if err != nil {
		bootstrapLogger(stderr).Error("logger configuration failed", "error", err)
		return 1
	}

	application, err := app.New(ctx, cfg, logger)
	if err != nil {
		logger.Error("application initialization failed", "error", err)
		return 1
	}
	defer func() {
		if err := application.Close(); err != nil {
			logger.Error("application close failed", "error", err)
		}
	}()
	if err := application.Run(ctx); err != nil {
		logger.Error("application stopped with error", "error", err)
		return 1
	}
	return 0
}

func bootstrapLogger(output io.Writer) *slog.Logger {
	return slog.New(slog.NewJSONHandler(output, nil))
}
