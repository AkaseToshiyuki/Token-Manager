package upstreamhttp

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestPostStreamSendsOnlyFixedInferenceRequestAndBorrowsResponse(t *testing.T) {
	var requests atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		requests.Add(1)
		if request.Method != http.MethodPost || request.URL.RequestURI() != "/v1/chat/completions" {
			t.Errorf("request = %s %s", request.Method, request.URL.RequestURI())
		}
		if request.Header.Get("Authorization") != "Bearer upstream-secret" ||
			request.Header.Get("Content-Type") != "application/json" ||
			request.Header.Get("User-Agent") != probeUserAgent {
			t.Errorf("request headers = %v", request.Header)
		}
		body, err := io.ReadAll(request.Body)
		if err != nil || string(body) != `{"model":"physical-model"}` {
			t.Errorf("request body = %q, %v", body, err)
		}
		response.Header().Set("Content-Type", "text/event-stream")
		response.WriteHeader(http.StatusOK)
		_, _ = response.Write([]byte("data: first\n\ndata: [DONE]\n\n"))
	}))
	defer upstream.Close()
	client, err := New(context.Background(), upstream.URL, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	var received string
	err = client.PostStream(ctx, StreamingRequest{
		Path: "/v1/chat/completions", BearerToken: []byte("upstream-secret"),
		JSONBody: []byte(`{"model":"physical-model"}`),
	}, func(response StreamingResponse) error {
		if response.StatusCode != http.StatusOK || response.Header.Get("Content-Type") != "text/event-stream" {
			t.Fatalf("stream response = %d %v", response.StatusCode, response.Header)
		}
		body, err := io.ReadAll(response.Body)
		received = string(body)
		return err
	})
	if err != nil || received != "data: first\n\ndata: [DONE]\n\n" || requests.Load() != 1 {
		t.Fatalf("PostStream = %q requests=%d error=%v", received, requests.Load(), err)
	}
}

// 流式推理使用构造期建好的共享 transport：keep-alive/TLS 连接须跨请求复用。
func TestPostStreamReusesConnectionsAcrossRequests(t *testing.T) {
	var conns atomic.Int64
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		response.Header().Set("Content-Type", "text/event-stream")
		_, _ = response.Write([]byte("data: [DONE]\n\n"))
	}))
	// ConnState 必须在 Start 前赋值：NewServer 立即开始服务，后设字段与
	// 服务 goroutine 构成数据竞争（CI -race 实测）。
	upstream.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			conns.Add(1)
		}
	}
	upstream.Start()
	defer upstream.Close()
	client, err := New(context.Background(), upstream.URL, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	for range 2 {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		err := client.PostStream(ctx, StreamingRequest{
			Path: "/v1/chat/completions", BearerToken: []byte("upstream-secret"),
			JSONBody: []byte(`{"model":"physical-model"}`),
		}, func(response StreamingResponse) error {
			_, err := io.Copy(io.Discard, response.Body)
			return err
		})
		cancel()
		if err != nil {
			t.Fatalf("PostStream error = %v", err)
		}
	}
	if got := conns.Load(); got != 1 {
		t.Fatalf("tcp connections = %d, want 1 (keep-alive reuse)", got)
	}
}

func TestPostStreamRejectsUnboundedOrMutableRequestShapesBeforeNetwork(t *testing.T) {
	var requests atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		requests.Add(1)
	}))
	defer upstream.Close()
	client, err := New(context.Background(), upstream.URL, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	valid := StreamingRequest{Path: "/v1/chat/completions", JSONBody: []byte(`{}`)}
	tests := []struct {
		name    string
		ctx     context.Context
		request StreamingRequest
	}{
		{name: "no deadline", ctx: context.Background(), request: valid},
		{name: "deadline too long", ctx: deadlineContext(t, maximumInferenceDuration+time.Minute), request: valid},
		{name: "query", ctx: deadlineContext(t, time.Second), request: StreamingRequest{Path: "/v1/chat/completions?secret=x", JSONBody: []byte(`{}`)}},
		{name: "wrong path", ctx: deadlineContext(t, time.Second), request: StreamingRequest{Path: "/v1/models", JSONBody: []byte(`{}`)}},
		{name: "empty body", ctx: deadlineContext(t, time.Second), request: StreamingRequest{Path: "/v1/chat/completions"}},
		{name: "large body", ctx: deadlineContext(t, time.Second), request: StreamingRequest{Path: "/v1/chat/completions", JSONBody: make([]byte, maximumInferenceBodyBytes+1)}},
		{name: "unsafe bearer", ctx: deadlineContext(t, time.Second), request: StreamingRequest{Path: "/v1/chat/completions", JSONBody: []byte(`{}`), BearerToken: []byte("line\nbreak")}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := client.PostStream(test.ctx, test.request, func(StreamingResponse) error { return nil })
			requireErrorCode(t, err, CodeInvalidRequest)
		})
	}
	if requests.Load() != 0 {
		t.Fatalf("invalid requests reached upstream %d times", requests.Load())
	}
}

func TestPostStreamRejectsRedirectAndSanitizesCallbackFailure(t *testing.T) {
	for name, test := range map[string]struct {
		handler  http.HandlerFunc
		callback func(StreamingResponse) error
		want     ErrorCode
	}{
		"redirect": {
			handler: func(response http.ResponseWriter, _ *http.Request) {
				response.Header().Set("Location", "http://169.254.169.254/latest")
				response.WriteHeader(http.StatusTemporaryRedirect)
			},
			callback: func(StreamingResponse) error { return nil },
			want:     CodeRedirectForbidden,
		},
		"callback": {
			handler: func(response http.ResponseWriter, _ *http.Request) {
				_, _ = response.Write([]byte("private upstream body"))
			},
			callback: func(StreamingResponse) error { return errors.New("private callback detail") },
			want:     CodeRequestFailed,
		},
	} {
		t.Run(name, func(t *testing.T) {
			upstream := httptest.NewServer(test.handler)
			defer upstream.Close()
			client, err := New(context.Background(), upstream.URL, Options{})
			if err != nil {
				t.Fatal(err)
			}
			defer client.CloseIdleConnections()
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			err = client.PostStream(ctx, StreamingRequest{Path: "/v1/chat/completions", JSONBody: []byte(`{}`)}, test.callback)
			requireErrorCode(t, err, test.want)
			if strings.Contains(err.Error(), "private") || strings.Contains(err.Error(), "169.254") {
				t.Fatalf("error leaked upstream detail: %v", err)
			}
		})
	}
}

func TestPostStreamPropagatesCancellationWhileReadingResponse(t *testing.T) {
	started := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		response.Header().Set("Content-Type", "text/event-stream")
		response.WriteHeader(http.StatusOK)
		if flusher, ok := response.(http.Flusher); ok {
			flusher.Flush()
		}
		close(started)
		<-request.Context().Done()
	}))
	defer upstream.Close()
	client, err := New(context.Background(), upstream.URL, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	done := make(chan error, 1)
	go func() {
		done <- client.PostStream(ctx, StreamingRequest{
			Path: "/v1/chat/completions", JSONBody: []byte(`{}`),
		}, func(response StreamingResponse) error {
			_, err := io.Copy(io.Discard, response.Body)
			return err
		})
	}()
	<-started
	cancel()
	requireErrorCode(t, <-done, CodeCanceled)
}

func deadlineContext(t *testing.T, duration time.Duration) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), duration)
	t.Cleanup(cancel)
	return ctx
}
