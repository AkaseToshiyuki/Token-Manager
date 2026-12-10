package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/version"
)

func TestRequestMiddlewareAssignsAndPreservesRequestID(t *testing.T) {
	for name, supplied := range map[string]string{
		"generated":       "",
		"preserved":       "client-request_123",
		"unsafe replaced": "line\nbreak",
	} {
		t.Run(name, func(t *testing.T) {
			var logs bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&logs, nil))
			handler := RequestMiddleware("admin", logger, http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
				if RequestID(request.Context()) == "" {
					t.Error("request ID missing from context")
				}
				response.WriteHeader(http.StatusNoContent)
			}))
			request := httptest.NewRequest(http.MethodPost, "http://tokenmanager.test/probe?secret=query", strings.NewReader("body-secret"))
			request.Header.Set("Authorization", "Bearer authorization-secret")
			if supplied != "" {
				request.Header.Set(requestIDHeader, supplied)
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)

			requestID := response.Header().Get(requestIDHeader)
			if !validRequestID(requestID) {
				t.Fatalf("response request ID %q is invalid", requestID)
			}
			if supplied == "client-request_123" && requestID != supplied {
				t.Fatalf("request ID = %q, want preserved %q", requestID, supplied)
			}
			if supplied == "line\nbreak" && requestID == supplied {
				t.Fatal("unsafe request ID was preserved")
			}
			for _, secret := range []string{"authorization-secret", "body-secret", "secret=query"} {
				if strings.Contains(logs.String(), secret) {
					t.Fatalf("access log leaked %q: %s", secret, logs.String())
				}
			}
			if !strings.Contains(logs.String(), `"status":204`) {
				t.Fatalf("access log missing status: %s", logs.String())
			}
		})
	}
}

func TestRequestMiddlewarePreservesFlush(t *testing.T) {
	handler := RequestMiddleware("openai", slog.New(slog.NewTextHandler(io.Discard, nil)), http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
		flusher, ok := response.(http.Flusher)
		if !ok {
			t.Fatal("wrapped response does not implement http.Flusher")
		}
		_, _ = response.Write([]byte("data: first\n\n"))
		flusher.Flush()
	}))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "http://tokenmanager.test/stream", nil))
	if !response.Flushed {
		t.Fatal("underlying response was not flushed")
	}
}

func TestAdminHealthAndReadiness(t *testing.T) {
	var ready atomic.Bool
	handler := NewAdminHandler(func(context.Context) error {
		if !ready.Load() {
			return errors.New("not ready")
		}
		return nil
	}, nil)

	assertStatus(t, handler, "/healthz", http.StatusOK)
	assertStatus(t, handler, "/readyz", http.StatusServiceUnavailable)
	ready.Store(true)
	assertStatus(t, handler, "/readyz", http.StatusOK)
}

func TestListenerStartsAndShutsDown(t *testing.T) {
	listener, err := New(Options{
		Name:              "admin",
		Address:           "127.0.0.1:0",
		Handler:           NewAdminHandler(func(context.Context) error { return nil }, nil),
		Logger:            slog.New(slog.NewTextHandler(io.Discard, nil)),
		ReadHeaderTimeout: time.Second,
		IdleTimeout:       time.Second,
		MaxHeaderBytes:    4096,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := listener.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}

	response, err := http.Get("http://" + listener.Address() + "/healthz")
	if err != nil {
		t.Fatalf("GET healthz: %v", err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("health status = %d, want 200", response.StatusCode)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := listener.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if err := <-listener.Done(); err != nil {
		t.Fatalf("serve result: %v", err)
	}
}

func TestListenerShutdownDrainsActiveRequest(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	listener, err := New(Options{
		Name:    "openai",
		Address: "127.0.0.1:0",
		Handler: http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
			close(entered)
			<-release
			response.WriteHeader(http.StatusNoContent)
		}),
		Logger:            slog.New(slog.NewTextHandler(io.Discard, nil)),
		ReadHeaderTimeout: time.Second,
		IdleTimeout:       time.Second,
		MaxHeaderBytes:    4096,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := listener.Start(context.Background()); err != nil {
		t.Fatal(err)
	}

	requestDone := make(chan error, 1)
	go func() {
		response, err := http.Get("http://" + listener.Address() + "/active")
		if err == nil {
			response.Body.Close()
		}
		requestDone <- err
	}()
	<-entered

	shutdownDone := make(chan error, 1)
	shutdownContext, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	go func() { shutdownDone <- listener.Shutdown(shutdownContext) }()
	select {
	case err := <-shutdownDone:
		t.Fatalf("Shutdown returned before active request completed: %v", err)
	case <-time.After(25 * time.Millisecond):
	}
	close(release)
	if err := <-requestDone; err != nil {
		t.Fatalf("active request: %v", err)
	}
	if err := <-shutdownDone; err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
}

func assertStatus(t *testing.T, handler http.Handler, path string, expected int) {
	t.Helper()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "http://tokenmanager.test"+path, nil))
	if response.Code != expected {
		t.Fatalf("GET %s status = %d, want %d", path, response.Code, expected)
	}
}

func TestForcedCloseDrainIncludesFinalizersAndRejectsNewHandlers(t *testing.T) {
	entered, release, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	listener, err := New(Options{Name: "drain", Address: "127.0.0.1:0", Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(finished)
		close(entered)
		<-r.Context().Done()
		<-release
	})})
	if err != nil {
		t.Fatal(err)
	}
	if err := listener.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	clientDone := make(chan struct{})
	go func() {
		defer close(clientDone)
		response, err := http.Get("http://" + listener.Address())
		if err == nil {
			response.Body.Close()
		}
	}()
	<-entered
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	if err := listener.WaitDrained(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("wait ignored active finalizer: %v", err)
	}
	response := httptest.NewRecorder()
	listener.server.Handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "http://local", nil))
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("admitted handler during drain: %d", response.Code)
	}
	close(release)
	ctx2, cancel2 := context.WithTimeout(context.Background(), time.Second)
	defer cancel2()
	if err := listener.WaitDrained(ctx2); err != nil {
		t.Fatal(err)
	}
	select {
	case <-finished:
	default:
		t.Fatal("drain completed before finalizer")
	}
	<-clientDone
}

func TestAdminServerInfoIsPublicSingleSourceVersion(t *testing.T) {
	// 模拟生产装配：/api/admin/v1/ 前缀交给需要鉴权的管理 API。
	managementAPI := http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
		writeJSON(response, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
	})
	handler := NewAdminHandler(func(context.Context) error { return nil }, nil, managementAPI)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "http://tokenmanager.test/api/admin/v1/server-info", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("server-info status = %d body=%s", response.Code, response.Body.String())
	}
	var body struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Version != version.Version {
		t.Fatalf("server-info version = %q, want %q", body.Version, version.Version)
	}
	// 公开探针与 healthz 同级：不需要管理会话，只暴露版本号。
	if response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("server-info cache-control = %q", response.Header().Get("Cache-Control"))
	}
	// 其他管理路径仍不因此放开。
	other := httptest.NewRecorder()
	handler.ServeHTTP(other, httptest.NewRequest(http.MethodGet, "http://tokenmanager.test/api/admin/v1/pricing-plans", nil))
	if other.Code != http.StatusUnauthorized {
		t.Fatalf("management API status = %d, want unauthorized", other.Code)
	}
}
