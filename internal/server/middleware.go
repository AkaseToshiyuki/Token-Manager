package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"
)

const requestIDHeader = "X-Request-ID"

type requestIDKey struct{}

var fallbackRequestID atomic.Uint64

// RequestID returns the request correlation identifier installed by
// RequestMiddleware.
func RequestID(ctx context.Context) string {
	requestID, _ := ctx.Value(requestIDKey{}).(string)
	return requestID
}

// RequestMiddleware assigns a safe request ID and emits one structured access
// log event. It deliberately does not inspect headers, query strings, or bodies.
func RequestMiddleware(listenerName string, logger *slog.Logger, next http.Handler) http.Handler {
	if logger == nil {
		logger = slog.Default()
	}
	logger = logger.With("component", "http", "listener", listenerName)

	return http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		started := time.Now()
		requestID := request.Header.Get(requestIDHeader)
		if !validRequestID(requestID) {
			requestID = newRequestID()
		}
		request = request.WithContext(context.WithValue(request.Context(), requestIDKey{}, requestID))
		response.Header().Set(requestIDHeader, requestID)

		capture := &responseCapture{ResponseWriter: response}
		next.ServeHTTP(capture, request)
		if capture.status == 0 {
			capture.status = http.StatusOK
		}
		logger.InfoContext(request.Context(), "http request completed",
			"request_id", requestID,
			"method", request.Method,
			"path", request.URL.Path,
			"status", capture.status,
			"response_bytes", capture.bytes,
			"duration", time.Since(started),
		)
	})
}

func validRequestID(value string) bool {
	if len(value) == 0 || len(value) > 128 {
		return false
	}
	for i := range len(value) {
		character := value[i]
		if (character >= 'a' && character <= 'z') ||
			(character >= 'A' && character <= 'Z') ||
			(character >= '0' && character <= '9') ||
			character == '-' || character == '_' || character == '.' {
			continue
		}
		return false
	}
	return true
}

func newRequestID() string {
	random := make([]byte, 16)
	if _, err := rand.Read(random); err == nil {
		return hex.EncodeToString(random)
	}
	return fmt.Sprintf("fallback-%x-%x", time.Now().UnixNano(), fallbackRequestID.Add(1))
}

type responseCapture struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (response *responseCapture) WriteHeader(status int) {
	if response.status != 0 {
		return
	}
	response.status = status
	response.ResponseWriter.WriteHeader(status)
}

func (response *responseCapture) Write(contents []byte) (int, error) {
	if response.status == 0 {
		response.WriteHeader(http.StatusOK)
	}
	written, err := response.ResponseWriter.Write(contents)
	response.bytes += int64(written)
	return written, err
}

// Unwrap lets http.ResponseController discover optional interfaces implemented
// by the underlying writer.
func (response *responseCapture) Unwrap() http.ResponseWriter {
	return response.ResponseWriter
}

// Flush preserves streaming behavior for SSE handlers wrapped by access logs.
func (response *responseCapture) Flush() {
	_ = response.FlushError()
}

// FlushError preserves network errors for http.ResponseController callers.
func (response *responseCapture) FlushError() error {
	if response.status == 0 {
		response.WriteHeader(http.StatusOK)
	}
	return http.NewResponseController(response.ResponseWriter).Flush()
}

// ReadFrom preserves the io.Copy fast path while accounting response bytes.
func (response *responseCapture) ReadFrom(source io.Reader) (int64, error) {
	if response.status == 0 {
		response.WriteHeader(http.StatusOK)
	}
	if readerFrom, ok := response.ResponseWriter.(io.ReaderFrom); ok {
		written, err := readerFrom.ReadFrom(source)
		response.bytes += written
		return written, err
	}
	written, err := io.Copy(struct{ io.Writer }{response}, source)
	return written, err
}
