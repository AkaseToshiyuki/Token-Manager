package main

import (
	"bufio"
	"bytes"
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
	"golang.org/x/term"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(runWithInput(ctx, os.Args[1:], os.Getenv, os.Stdin, os.Stderr))
}

func run(ctx context.Context, arguments []string, getenv func(string) string, stderr io.Writer) int {
	return runWithInput(ctx, arguments, getenv, bytes.NewReader(nil), stderr)
}

func runWithInput(ctx context.Context, arguments []string, getenv func(string) string, stdin io.Reader, stderr io.Writer) int {
	if len(arguments) >= 2 && arguments[0] == "admin" && arguments[1] == "reset-owner-password" {
		return runOwnerRecovery(ctx, arguments[2:], getenv, stdin, stderr)
	}
	return runServer(ctx, arguments, getenv, stderr)
}

func runServer(ctx context.Context, arguments []string, getenv func(string) string, stderr io.Writer) int {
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

func runOwnerRecovery(ctx context.Context, arguments []string, getenv func(string) string, stdin io.Reader, stderr io.Writer) int {
	flags := flag.NewFlagSet("tokenmanager admin reset-owner-password", flag.ContinueOnError)
	flags.SetOutput(stderr)
	configPath := flags.String("config", getenv("TOKENMANAGER_CONFIG"), "path to YAML configuration (defaults are used when empty)")
	username := flags.String("username", "", "existing active Owner username")
	if err := flags.Parse(arguments); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 || *username == "" {
		fmt.Fprintln(stderr, "tokenmanager: reset-owner-password requires --username and no positional arguments")
		return 2
	}
	cfg, err := config.Load(*configPath)
	if err != nil {
		bootstrapLogger(stderr).Error("configuration failed", "error", err)
		return 1
	}
	password, err := readConfirmedPassword(stdin, stderr)
	if err != nil {
		bootstrapLogger(stderr).Error("password input failed", "error", err)
		return 1
	}
	defer zeroBytes(password)
	if err := app.ResetOwnerPassword(ctx, cfg, *username, string(password)); err != nil {
		bootstrapLogger(stderr).Error("Owner password recovery failed", "error", err)
		return 1
	}
	fmt.Fprintln(stderr, "Owner password reset; all existing sessions for this Owner were revoked.")
	return 0
}

func readConfirmedPassword(input io.Reader, output io.Writer) ([]byte, error) {
	var first, second []byte
	if file, ok := input.(*os.File); ok && term.IsTerminal(int(file.Fd())) {
		fmt.Fprint(output, "New Owner password: ")
		value, err := term.ReadPassword(int(file.Fd()))
		fmt.Fprintln(output)
		if err != nil {
			return nil, err
		}
		first = value
		fmt.Fprint(output, "Confirm new Owner password: ")
		value, err = term.ReadPassword(int(file.Fd()))
		fmt.Fprintln(output)
		if err != nil {
			zeroBytes(first)
			return nil, err
		}
		second = value
	} else {
		reader := bufio.NewReader(io.LimitReader(input, 2*1024+2))
		var err error
		first, err = reader.ReadBytes('\n')
		if err != nil {
			return nil, errors.New("read first password line from stdin")
		}
		second, err = reader.ReadBytes('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			zeroBytes(first)
			return nil, errors.New("read confirmation password line from stdin")
		}
		first = trimLineEnding(first)
		second = trimLineEnding(second)
	}
	defer zeroBytes(second)
	if len(first) == 0 || !bytes.Equal(first, second) {
		zeroBytes(first)
		return nil, errors.New("password confirmation does not match")
	}
	return first, nil
}

func trimLineEnding(value []byte) []byte {
	value = bytes.TrimSuffix(value, []byte{'\n'})
	value = bytes.TrimSuffix(value, []byte{'\r'})
	return value
}

func zeroBytes(value []byte) {
	for index := range value {
		value[index] = 0
	}
}

func bootstrapLogger(output io.Writer) *slog.Logger {
	return slog.New(slog.NewJSONHandler(output, nil))
}
