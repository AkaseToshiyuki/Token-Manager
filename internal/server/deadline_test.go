package server

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func deadlineTestListener(t *testing.T, handler http.Handler, read, write time.Duration) *Listener {
	t.Helper()
	listener, err := New(Options{
		Name: "deadline-test", Address: "127.0.0.1:0", Handler: handler,
		Logger:            slog.New(slog.NewTextHandler(io.Discard, nil)),
		ReadHeaderTimeout: time.Second, ReadTimeout: read, WriteIdleTimeout: write,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := listener.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	return listener
}

func TestListenerBoundsIncompleteRequestBodies(t *testing.T) {
	for _, body := range []string{
		"Content-Length: 20\r\n\r\n{",
		"Transfer-Encoding: chunked\r\n\r\n2\r\n{}\r\n", // Complete JSON, but missing body EOF.
	} {
		t.Run(strings.Split(body, ":")[0], func(t *testing.T) {
			finished := make(chan error, 1)
			listener := deadlineTestListener(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, err := io.ReadAll(r.Body)
				finished <- err
				w.WriteHeader(http.StatusBadRequest)
			}), 80*time.Millisecond, time.Second)
			connection, err := net.Dial("tcp", listener.Address())
			if err != nil {
				t.Fatal(err)
			}
			defer connection.Close()
			_, err = io.WriteString(connection, "POST / HTTP/1.1\r\nHost: localhost\r\n"+body)
			if err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-finished:
				var timeout net.Error
				if !errors.As(err, &timeout) || !timeout.Timeout() {
					t.Fatalf("body read = %v, want network timeout", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("incomplete body outlived its read deadline")
			}
		})
	}
}

func TestWriteIdleDeadlinePreservesActiveAndQuietSSE(t *testing.T) {
	listener := deadlineTestListener(t, RequestMiddleware("stream", slog.New(slog.NewTextHandler(io.Discard, nil)), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for index := range 4 {
			if index > 0 {
				time.Sleep(80 * time.Millisecond) // More than the idle-write budget; no write is blocked.
			}
			if _, err := fmt.Fprintf(w, "data: %d\n\n", index); err != nil {
				return
			}
			if err := http.NewResponseController(w).Flush(); err != nil {
				return
			}
		}
	})), time.Second, 40*time.Millisecond)
	client := &http.Client{Timeout: 2 * time.Second}
	response, err := client.Get("http://" + listener.Address())
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || strings.Count(string(body), "data:") != 4 {
		t.Fatalf("legitimate long stream: %q, %v", body, err)
	}
}

func TestBodyDeadlineDoesNotRefreshWithDrippedBytes(t *testing.T) {
	finished := make(chan error, 1)
	listener := deadlineTestListener(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, err := io.ReadAll(r.Body)
		finished <- err
		w.WriteHeader(http.StatusBadRequest)
	}), 80*time.Millisecond, time.Second)
	connection, err := net.Dial("tcp", listener.Address())
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	_, _ = io.WriteString(connection, "POST / HTTP/1.1\r\nHost: localhost\r\nContent-Length: 1000\r\n\r\n")
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.NewTimer(time.Second)
	defer deadline.Stop()
	for {
		select {
		case <-ticker.C:
			_, _ = io.WriteString(connection, "x")
		case err := <-finished:
			var timeout net.Error
			if !errors.As(err, &timeout) || !timeout.Timeout() {
				t.Fatalf("dripped body error = %v", err)
			}
			return
		case <-deadline.C:
			t.Fatal("body deadline was extended by progress")
		}
	}
}

func TestCanceledWriteDeadlineCannotBeExtendedByFlush(t *testing.T) {
	finished := make(chan error, 1)
	listener := deadlineTestListener(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 50*time.Millisecond)
		defer cancel()
		stop := InterruptResponseOnCancel(w, ctx)
		defer stop()
		<-ctx.Done()
		_, err := w.Write([]byte("synthetic"))
		if err == nil {
			err = http.NewResponseController(w).Flush()
		}
		finished <- err
	}), time.Second, time.Second)
	connection, err := net.Dial("tcp", listener.Address())
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	_, _ = io.WriteString(connection, "GET / HTTP/1.1\r\nHost: localhost\r\n\r\n")
	select {
	case err := <-finished:
		if err == nil {
			t.Fatal("canceled response flush extended the absolute deadline")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("canceled writer did not exit")
	}
}

type failingFlushWriter struct{ *httptest.ResponseRecorder }

func (writer failingFlushWriter) FlushError() error { return io.ErrClosedPipe }

func TestRequestMiddlewarePropagatesFlushError(t *testing.T) {
	var observed error
	handler := RequestMiddleware("test", slog.New(slog.NewTextHandler(io.Discard, nil)), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		observed = http.NewResponseController(w).Flush()
	}))
	handler.ServeHTTP(failingFlushWriter{httptest.NewRecorder()}, httptest.NewRequest(http.MethodGet, "/", nil))
	if !errors.Is(observed, io.ErrClosedPipe) {
		t.Fatalf("flush error = %v", observed)
	}
}

func TestWriteDeadlineResetsForKeepAliveRequest(t *testing.T) {
	listener := deadlineTestListener(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}), time.Second, 30*time.Millisecond)
	connection, err := net.Dial("tcp", listener.Address())
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	reader := bufio.NewReader(connection)
	for index := range 2 {
		if index > 0 {
			time.Sleep(70 * time.Millisecond)
		}
		_, _ = io.WriteString(connection, "GET / HTTP/1.1\r\nHost: localhost\r\n\r\n")
		_ = connection.SetReadDeadline(time.Now().Add(time.Second))
		response, err := http.ReadResponse(reader, nil)
		if err != nil {
			t.Fatalf("keep-alive request %d: %v", index, err)
		}
		body, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil || string(body) != "ok" {
			t.Fatalf("keep-alive response %d: %q %v", index, body, err)
		}
	}
}
