// Package server provides the independently bound HTTP listeners and common
// request middleware used by TokenManager's management and inference planes.
package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"
)

// Options configures one HTTP listener.
type Options struct {
	Name              string
	Address           string
	Handler           http.Handler
	Logger            *slog.Logger
	ReadHeaderTimeout time.Duration
	ReadTimeout       time.Duration
	WriteIdleTimeout  time.Duration
	IdleTimeout       time.Duration
	MaxHeaderBytes    int
}

// Listener owns one bound socket and HTTP server.
type Listener struct {
	name    string
	address string
	server  *http.Server

	mu       sync.RWMutex
	listener net.Listener
	started  bool
	done     chan error

	requestMu sync.Mutex
	draining  bool
	active    int
	drained   chan struct{}

	// newConns 记录已接入但尚未读完首个请求头的连接（ConnState 仍为
	// StateNew）。它们不承载任何已准入请求，优雅关闭时直接关闭，避免
	// net/http 的 5 秒 StateNew 宽限期把关闭拖过 ctx 期限。
	connMu   sync.Mutex
	newConns map[net.Conn]struct{}
}

// New constructs an unbound listener. Start performs the synchronous bind so
// callers receive address conflicts before reporting readiness.
func New(options Options) (*Listener, error) {
	if options.Name == "" {
		return nil, errors.New("listener name must not be empty")
	}
	if options.Address == "" {
		return nil, fmt.Errorf("listener %s address must not be empty", options.Name)
	}
	if options.Handler == nil {
		return nil, fmt.Errorf("listener %s handler must not be nil", options.Name)
	}
	if options.Logger == nil {
		options.Logger = slog.Default()
	}
	if options.ReadTimeout == 0 {
		options.ReadTimeout = 30 * time.Second
	}
	if options.WriteIdleTimeout == 0 {
		options.WriteIdleTimeout = 30 * time.Second
	}
	if options.ReadTimeout < 0 || options.WriteIdleTimeout < 0 {
		return nil, errors.New("HTTP read and write idle timeouts must be positive")
	}
	if options.ReadHeaderTimeout > options.ReadTimeout {
		options.ReadHeaderTimeout = options.ReadTimeout
	}

	l := &Listener{
		name:     options.Name,
		address:  options.Address,
		done:     make(chan error, 1),
		newConns: make(map[net.Conn]struct{}),
		server: &http.Server{
			Addr:              options.Address,
			ReadHeaderTimeout: options.ReadHeaderTimeout,
			ReadTimeout:       options.ReadTimeout,
			IdleTimeout:       options.IdleTimeout,
			MaxHeaderBytes:    options.MaxHeaderBytes,
			ErrorLog:          slog.NewLogLogger(options.Logger.Handler(), slog.LevelError),
		},
	}
	l.drained = make(chan struct{})
	close(l.drained)
	l.server.ConnState = l.trackConnState
	l.server.Handler = l.trackRequests(writeDeadlineHandler(options.Handler, options.WriteIdleTimeout))
	return l, nil
}

// trackConnState 维护尚未读完首个请求头的连接集合。请求头读取中的连接在
// net/http 里仍记为 StateNew（StateActive 在 readRequest 返回后才设置），
// 这正是 Shutdown 等待超时的来源。
func (l *Listener) trackConnState(conn net.Conn, state http.ConnState) {
	l.connMu.Lock()
	defer l.connMu.Unlock()
	if state == http.StateNew {
		l.newConns[conn] = struct{}{}
		return
	}
	delete(l.newConns, conn)
}

// closeNewConns 关闭所有未承载已准入请求的接入中连接。调用方处于 drain
// 状态：此后到达的请求会被准入门槛拒绝，因此关闭它们不丢已受理工作。
func (l *Listener) closeNewConns() {
	l.connMu.Lock()
	conns := l.newConns
	l.newConns = make(map[net.Conn]struct{})
	l.connMu.Unlock()
	for conn := range conns {
		_ = conn.Close()
	}
}

func (l *Listener) trackRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		l.requestMu.Lock()
		if l.draining {
			l.requestMu.Unlock()
			http.Error(w, "server shutting down", http.StatusServiceUnavailable)
			return
		}
		if l.active == 0 {
			l.drained = make(chan struct{})
		}
		l.active++
		l.requestMu.Unlock()
		defer func() {
			l.requestMu.Lock()
			l.active--
			if l.active == 0 {
				close(l.drained)
			}
			l.requestMu.Unlock()
		}()
		next.ServeHTTP(w, r)
	})
}

func (l *Listener) beginDrain() {
	l.requestMu.Lock()
	l.draining = true
	l.requestMu.Unlock()
}

// WaitDrained includes handler defers, which net/http.Close does not await.
// The admission gate prevents adding work after a drain wait observes zero.
func (l *Listener) WaitDrained(ctx context.Context) error {
	l.requestMu.Lock()
	l.draining = true
	done := l.drained
	l.requestMu.Unlock()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("drain handlers %s: %w", l.name, ctx.Err())
	}
}

// Name returns the stable listener name.
func (l *Listener) Name() string { return l.name }

// Address returns the configured address before startup and the actual bound
// address afterward. This is useful when port zero is selected in tests.
func (l *Listener) Address() string {
	l.mu.RLock()
	defer l.mu.RUnlock()
	if l.listener != nil {
		return l.listener.Addr().String()
	}
	return l.address
}

// Start binds the configured address and begins serving in the background.
func (l *Listener) Start(ctx context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.started {
		return fmt.Errorf("listener %s already started", l.name)
	}

	bound, err := (&net.ListenConfig{}).Listen(ctx, "tcp", l.address)
	if err != nil {
		return fmt.Errorf("bind listener %s on %s: %w", l.name, l.address, err)
	}
	l.listener = bound
	l.started = true
	baseContext := context.WithoutCancel(ctx)
	l.server.BaseContext = func(net.Listener) context.Context { return baseContext }

	go func() {
		err := l.server.Serve(bound)
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		l.done <- err
		close(l.done)
	}()
	return nil
}

// Done reports an unexpected serve failure, or nil after a normal shutdown.
func (l *Listener) Done() <-chan error { return l.done }

// Shutdown gracefully drains active requests until ctx expires.
func (l *Listener) Shutdown(ctx context.Context) error {
	l.beginDrain()
	l.closeNewConns()
	l.mu.RLock()
	bound := l.listener
	l.mu.RUnlock()
	if bound == nil {
		return nil
	}
	if err := closeBoundSocket(bound, l.server.Shutdown(ctx)); err != nil {
		return fmt.Errorf("shutdown listener %s: %w", l.name, err)
	}
	return nil
}

// Close immediately closes the listener. It is intended for startup rollback
// after another listener fails to bind.
func (l *Listener) Close() error {
	l.beginDrain()
	l.mu.RLock()
	bound := l.listener
	l.mu.RUnlock()
	if bound == nil {
		return nil
	}
	if err := closeBoundSocket(bound, l.server.Close()); err != nil {
		return fmt.Errorf("close listener %s: %w", l.name, err)
	}
	return nil
}

// net/http closes registered listeners. Start may have bound this one before
// Serve registered it, so also release the socket we own before returning.
func closeBoundSocket(bound net.Listener, serverErr error) error {
	err := bound.Close()
	if errors.Is(err, net.ErrClosed) {
		err = nil
	}
	if errors.Is(serverErr, http.ErrServerClosed) {
		serverErr = nil
	}
	return errors.Join(serverErr, err)
}
