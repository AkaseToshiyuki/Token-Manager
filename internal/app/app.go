// Package app wires TokenManager's process-level dependencies and lifecycle.
package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/config"
	"github.com/AkaseToshiyuki/TokenManager/internal/server"
	"github.com/AkaseToshiyuki/TokenManager/internal/store"
	"github.com/AkaseToshiyuki/TokenManager/internal/webui"
)

const readinessTimeout = time.Second

// App owns the database and all enabled HTTP listeners.
type App struct {
	config config.Config
	logger *slog.Logger
	store  *store.Store

	listeners []*server.Listener
	serveErr  chan error
	ready     atomic.Bool

	lifecycleMu sync.Mutex
	started     bool
	stopped     bool
	closeOnce   sync.Once
	closeErr    error
}

// New opens storage, applies migrations, and constructs all enabled listener
// trees. Network addresses are bound by Start.
func New(ctx context.Context, cfg config.Config, logger *slog.Logger) (*App, error) {
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("validate config: %w", err)
	}
	if logger == nil {
		logger = slog.Default()
	}
	database, err := store.Open(ctx, cfg.Database.Path)
	if err != nil {
		return nil, err
	}

	application := &App{
		config:   cfg,
		logger:   logger,
		store:    database,
		serveErr: make(chan error, 1),
	}
	if err := application.buildListeners(); err != nil {
		return nil, errors.Join(err, database.Close())
	}
	return application, nil
}

func (a *App) buildListeners() error {
	readiness := func(ctx context.Context) error {
		if !a.ready.Load() {
			return errors.New("application startup is incomplete")
		}
		probeContext, cancel := context.WithTimeout(ctx, readinessTimeout)
		defer cancel()
		return a.store.Ping(probeContext)
	}

	definitions := []struct {
		name    string
		config  config.ListenerConfig
		handler http.Handler
	}{
		{"admin", a.config.Listeners.Admin, server.NewAdminHandler(readiness, webui.Handler())},
		{"openai", a.config.Listeners.OpenAI, server.NewOpenAIHandler()},
		{"anthropic", a.config.Listeners.Anthropic, server.NewAnthropicHandler()},
	}
	for _, definition := range definitions {
		if !definition.config.Enabled {
			continue
		}
		handler := server.RequestMiddleware(definition.name, a.logger, definition.handler)
		listener, err := server.New(server.Options{
			Name:              definition.name,
			Address:           definition.config.Address,
			Handler:           handler,
			Logger:            a.logger.With("component", "http_server", "listener", definition.name),
			ReadHeaderTimeout: a.config.Server.ReadHeaderTimeout,
			IdleTimeout:       a.config.Server.IdleTimeout,
			MaxHeaderBytes:    a.config.Server.MaxHeaderBytes,
		})
		if err != nil {
			return err
		}
		a.listeners = append(a.listeners, listener)
	}
	return nil
}

// Start synchronously binds every enabled listener. If any bind fails, all
// listeners already started during this call are closed before returning.
func (a *App) Start(ctx context.Context) error {
	a.lifecycleMu.Lock()
	defer a.lifecycleMu.Unlock()
	if a.started {
		return errors.New("application already started")
	}
	if a.stopped {
		return errors.New("application already stopped")
	}

	started := make([]*server.Listener, 0, len(a.listeners))
	for _, listener := range a.listeners {
		if err := listener.Start(ctx); err != nil {
			a.stopped = true
			var rollbackErrors []error
			for _, active := range started {
				rollbackErrors = append(rollbackErrors, active.Close())
			}
			return errors.Join(append([]error{err}, rollbackErrors...)...)
		}
		started = append(started, listener)
	}
	a.started = true
	a.ready.Store(true)

	for _, listener := range a.listeners {
		go a.watch(listener)
		a.logger.Info("listener started", "component", "lifecycle", "listener", listener.Name(), "address", listener.Address())
	}
	return nil
}

func (a *App) watch(listener *server.Listener) {
	if err := <-listener.Done(); err != nil {
		wrapped := fmt.Errorf("listener %s failed: %w", listener.Name(), err)
		select {
		case a.serveErr <- wrapped:
		default:
		}
	}
}

// Run starts the application, waits for cancellation or a listener failure,
// and then drains requests using the configured shutdown deadline.
func (a *App) Run(ctx context.Context) error {
	if err := a.Start(ctx); err != nil {
		return err
	}

	var runErr error
	select {
	case <-ctx.Done():
		a.logger.Info("shutdown requested", "component", "lifecycle")
	case runErr = <-a.serveErr:
	}

	shutdownContext, cancel := context.WithTimeout(context.Background(), a.config.Server.ShutdownTimeout)
	defer cancel()
	return errors.Join(runErr, a.Shutdown(shutdownContext))
}

// Shutdown stops readiness first, drains every listener in parallel, forcibly
// closes listeners that exceed the deadline, then closes SQLite.
func (a *App) Shutdown(ctx context.Context) error {
	a.lifecycleMu.Lock()
	if a.stopped {
		a.lifecycleMu.Unlock()
		return nil
	}
	a.stopped = true
	a.ready.Store(false)
	started := a.started
	a.lifecycleMu.Unlock()

	var shutdownErrors []error
	if started {
		results := make(chan error, len(a.listeners))
		for _, listener := range a.listeners {
			go func(active *server.Listener) {
				err := active.Shutdown(ctx)
				if err != nil {
					err = errors.Join(err, active.Close())
				}
				results <- err
			}(listener)
		}
		for range a.listeners {
			shutdownErrors = append(shutdownErrors, <-results)
		}
	}
	shutdownErrors = append(shutdownErrors, a.closeStore())
	err := errors.Join(shutdownErrors...)
	if err != nil {
		a.logger.Error("shutdown completed with errors", "component", "lifecycle", "error", err)
	} else {
		a.logger.Info("shutdown complete", "component", "lifecycle")
	}
	return err
}

// Close releases resources immediately. It is safe to defer after Run.
func (a *App) Close() error {
	a.ready.Store(false)
	a.lifecycleMu.Lock()
	a.stopped = true
	a.lifecycleMu.Unlock()
	var closeErrors []error
	for _, listener := range a.listeners {
		closeErrors = append(closeErrors, listener.Close())
	}
	closeErrors = append(closeErrors, a.closeStore())
	return errors.Join(closeErrors...)
}

// Ready reports whether startup completed and shutdown has not begun.
func (a *App) Ready() bool { return a.ready.Load() }

func (a *App) closeStore() error {
	a.closeOnce.Do(func() { a.closeErr = a.store.Close() })
	return a.closeErr
}

// Addresses returns the currently configured or bound listener addresses.
func (a *App) Addresses() map[string]string {
	addresses := make(map[string]string, len(a.listeners))
	for _, listener := range a.listeners {
		addresses[listener.Name()] = listener.Address()
	}
	return addresses
}

// NewLogger constructs the process JSON logger at a validated level.
func NewLogger(output io.Writer, configuredLevel string) (*slog.Logger, error) {
	var level slog.Level
	switch strings.ToLower(configuredLevel) {
	case "debug":
		level = slog.LevelDebug
	case "info":
		level = slog.LevelInfo
	case "warn":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	default:
		return nil, fmt.Errorf("unsupported log level %q", configuredLevel)
	}
	return slog.New(slog.NewJSONHandler(output, &slog.HandlerOptions{Level: level})), nil
}
