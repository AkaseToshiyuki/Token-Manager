package server

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"
)

// writeDeadlineHandler bounds each downstream write without imposing a fixed
// total lifetime on an active SSE stream. Only the handler goroutine writes
// response data; cancellation callbacks manipulate the socket deadline only.
func writeDeadlineHandler(next http.Handler, idle time.Duration) http.Handler {
	return http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		writer := &deadlineWriter{
			ResponseWriter: response, controller: http.NewResponseController(response), idle: idle,
		}
		// A preceding keep-alive request may have left a write deadline behind.
		_ = writer.SetWriteDeadline(time.Time{})
		stop := InterruptResponseOnCancel(writer, request.Context())
		defer stop()
		defer func() {
			// net/http flushes small buffered responses and the final chunk
			// after ServeHTTP returns, potentially after metering has drained.
			if !writer.failed {
				_ = writer.refresh()
			}
		}()
		next.ServeHTTP(writer, request)
	})
}

type deadlineWriter struct {
	http.ResponseWriter
	controller *http.ResponseController
	idle       time.Duration
	mu         sync.Mutex
	limit      time.Time
	failed     bool // Handler-owned; cancellation callbacks only change limit.
}

func (writer *deadlineWriter) Unwrap() http.ResponseWriter { return writer.ResponseWriter }

// SetWriteDeadline is also the upper bound for later idle-deadline refreshes.
func (writer *deadlineWriter) SetWriteDeadline(deadline time.Time) error {
	writer.mu.Lock()
	defer writer.mu.Unlock()
	writer.limit = deadline
	return writer.controller.SetWriteDeadline(deadline)
}

func (writer *deadlineWriter) refresh() error {
	writer.mu.Lock()
	defer writer.mu.Unlock()
	deadline := time.Now().Add(writer.idle)
	if !writer.limit.IsZero() && writer.limit.Before(deadline) {
		deadline = writer.limit
	}
	err := writer.controller.SetWriteDeadline(deadline)
	if errors.Is(err, http.ErrNotSupported) {
		return nil // In-memory test writers have no socket to time out.
	}
	return err
}

func (writer *deadlineWriter) WriteHeader(status int) {
	if err := writer.refresh(); err != nil {
		writer.failed = true
		return
	}
	writer.ResponseWriter.WriteHeader(status)
}

func (writer *deadlineWriter) Write(data []byte) (int, error) {
	if err := writer.refresh(); err != nil {
		writer.failed = true
		return 0, err
	}
	n, err := writer.ResponseWriter.Write(data)
	writer.failed = writer.failed || err != nil
	return n, err
}

func (writer *deadlineWriter) Flush() { _ = writer.FlushError() }

func (writer *deadlineWriter) FlushError() error {
	if err := writer.refresh(); err != nil {
		writer.failed = true
		return err
	}
	err := writer.controller.Flush()
	writer.failed = writer.failed || err != nil
	return err
}

// InterruptResponseOnCancel binds writes to a narrower operation context. The
// returned cleanup waits for a running callback so it cannot affect the next
// request on a reused connection. It does not start a response-writing worker.
func InterruptResponseOnCancel(response http.ResponseWriter, ctx context.Context) func() {
	controller := http.NewResponseController(response)
	if deadline, ok := ctx.Deadline(); ok {
		_ = controller.SetWriteDeadline(deadline)
	}
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		_ = controller.SetWriteDeadline(time.Now())
		close(done)
	})
	var cleanup sync.Once
	return func() {
		cleanup.Do(func() {
			if !stop() {
				<-done
			}
		})
	}
}
