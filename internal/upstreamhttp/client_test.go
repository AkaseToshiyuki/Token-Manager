package upstreamhttp

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type resolverFunc func(context.Context, string, string) ([]netip.Addr, error)

func (function resolverFunc) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	return function(ctx, network, host)
}

type resolverReply struct {
	addresses []netip.Addr
	err       error
}

type resolverCall struct {
	network string
	host    string
}

type scriptedResolver struct {
	mu      sync.Mutex
	replies []resolverReply
	calls   []resolverCall
}

func (resolver *scriptedResolver) LookupNetIP(_ context.Context, network, host string) ([]netip.Addr, error) {
	resolver.mu.Lock()
	defer resolver.mu.Unlock()

	callIndex := len(resolver.calls)
	resolver.calls = append(resolver.calls, resolverCall{network: network, host: host})
	if len(resolver.replies) == 0 {
		return nil, nil
	}
	replyIndex := min(callIndex, len(resolver.replies)-1)
	reply := resolver.replies[replyIndex]
	return append([]netip.Addr(nil), reply.addresses...), reply.err
}

func (resolver *scriptedResolver) Calls() []resolverCall {
	resolver.mu.Lock()
	defer resolver.mu.Unlock()
	return append([]resolverCall(nil), resolver.calls...)
}

func TestNewAppliesAddressPolicy(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		baseURL    string
		additional []netip.Prefix
		wantCode   ErrorCode
	}{
		{name: "IPv4 loopback", baseURL: "http://127.0.0.1"},
		{name: "IPv6 loopback", baseURL: "http://[::1]"},
		{name: "RFC1918 10", baseURL: "http://10.1.2.3"},
		{name: "RFC1918 172", baseURL: "http://172.16.2.3"},
		{name: "RFC1918 192", baseURL: "http://192.168.2.3"},
		{name: "IPv6 ULA", baseURL: "http://[fc00::1234]"},
		{name: "public denied by default", baseURL: "http://203.0.113.10", wantCode: CodeDestinationDenied},
		{
			name:       "public explicitly allowed",
			baseURL:    "http://203.0.113.10",
			additional: []netip.Prefix{netip.MustParsePrefix("203.0.113.10/32")},
		},
		{name: "unspecified", baseURL: "http://0.0.0.0", wantCode: CodeDestinationDenied},
		{name: "reserved", baseURL: "http://192.0.0.10", wantCode: CodeDestinationDenied},
		{name: "class E", baseURL: "http://240.0.0.1", wantCode: CodeDestinationDenied},
		{name: "link local", baseURL: "http://169.254.169.254", wantCode: CodeDestinationDenied},
		{name: "multicast", baseURL: "http://224.0.0.1", wantCode: CodeDestinationDenied},
		{name: "IPv6 unspecified", baseURL: "http://[::]", wantCode: CodeDestinationDenied},
		{name: "IPv6 link local", baseURL: "http://[fe80::1]", wantCode: CodeDestinationDenied},
		{name: "IPv6 multicast", baseURL: "http://[ff02::1]", wantCode: CodeDestinationDenied},
		{name: "AWS IPv6 metadata", baseURL: "http://[fd00:ec2::254]", wantCode: CodeDestinationDenied},
		{name: "Alibaba metadata", baseURL: "http://100.100.100.200", wantCode: CodeDestinationDenied},
		{name: "mapped metadata", baseURL: "http://[::ffff:169.254.169.254]", wantCode: CodeDestinationDenied},
		{
			name:       "denylist overrides broad allowlist",
			baseURL:    "http://169.254.169.254",
			additional: []netip.Prefix{netip.MustParsePrefix("0.0.0.0/0")},
			wantCode:   CodeDestinationDenied,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			client, err := New(context.Background(), test.baseURL, Options{
				AdditionalAllowedCIDRs: test.additional,
			})
			if test.wantCode != "" {
				requireErrorCode(t, err, test.wantCode)
				if client != nil {
					client.CloseIdleConnections()
					t.Fatal("New() returned a client for a denied destination")
				}
				return
			}
			if err != nil {
				t.Fatalf("New() error = %v", err)
			}
			client.CloseIdleConnections()
		})
	}
}

func TestNewRequiresEveryDNSResultToBeAllowed(t *testing.T) {
	t.Parallel()

	resolver := &scriptedResolver{replies: []resolverReply{{addresses: []netip.Addr{
		netip.MustParseAddr("127.0.0.1"),
		netip.MustParseAddr("169.254.169.254"),
	}}}}
	client, err := New(context.Background(), "http://MODEL.INTERNAL:8000", Options{Resolver: resolver})
	requireErrorCode(t, err, CodeDestinationDenied)
	if client != nil {
		client.CloseIdleConnections()
		t.Fatal("New() returned a client for mixed DNS results")
	}
	calls := resolver.Calls()
	if len(calls) != 1 || calls[0] != (resolverCall{network: "ip", host: "model.internal"}) {
		t.Fatalf("resolver calls = %#v", calls)
	}
}

func TestNewResolutionFailuresAreClassified(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		ctx      func() context.Context
		resolver Resolver
		options  Options
		wantCode ErrorCode
	}{
		{
			name: "empty result",
			ctx:  context.Background,
			resolver: resolverFunc(func(context.Context, string, string) ([]netip.Addr, error) {
				return nil, nil
			}),
			wantCode: CodeResolveFailed,
		},
		{
			name: "resolver error",
			ctx:  context.Background,
			resolver: resolverFunc(func(context.Context, string, string) ([]netip.Addr, error) {
				return nil, errors.New("private resolver detail")
			}),
			wantCode: CodeResolveFailed,
		},
		{
			name: "DNS timeout",
			ctx:  context.Background,
			resolver: resolverFunc(func(ctx context.Context, _ string, _ string) ([]netip.Addr, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			}),
			options:  Options{DNSLookupTimeout: 20 * time.Millisecond},
			wantCode: CodeTimeout,
		},
		{
			name: "caller cancellation",
			ctx: func() context.Context {
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				return ctx
			},
			resolver: resolverFunc(func(ctx context.Context, _ string, _ string) ([]netip.Addr, error) {
				return nil, ctx.Err()
			}),
			wantCode: CodeCanceled,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			options := test.options
			options.Resolver = test.resolver
			client, err := New(test.ctx(), "http://resolver-failure.internal", options)
			requireErrorCode(t, err, test.wantCode)
			if client != nil {
				client.CloseIdleConnections()
				t.Fatal("New() unexpectedly returned a client")
			}
			if strings.Contains(fmt.Sprint(err), "private resolver detail") {
				t.Fatalf("classified error disclosed resolver detail: %v", err)
			}
		})
	}
}

func TestNewRejectsInvalidOptions(t *testing.T) {
	t.Parallel()

	tests := []Options{
		{AdditionalAllowedCIDRs: []netip.Prefix{{}}},
		{AdditionalAllowedCIDRs: []netip.Prefix{netip.MustParsePrefix("::ffff:127.0.0.1/128")}},
		{DNSLookupTimeout: -time.Second},
		{ConnectTimeout: -time.Second},
		{TLSHandshakeTimeout: -time.Second},
		{ResponseHeaderTimeout: -time.Second},
		{RequestTimeout: -time.Second},
		{IdleConnTimeout: -time.Second},
		{MaxResponseHeaderBytes: -1},
		{DNSLookupTimeout: defaultDNSLookupTimeout + time.Nanosecond},
		{ConnectTimeout: defaultConnectTimeout + time.Nanosecond},
		{TLSHandshakeTimeout: defaultTLSHandshakeTimeout + time.Nanosecond},
		{ResponseHeaderTimeout: defaultResponseHeaderTimeout + time.Nanosecond},
		{RequestTimeout: defaultRequestTimeout + time.Nanosecond},
		{IdleConnTimeout: defaultIdleConnTimeout + time.Nanosecond},
		{MaxResponseHeaderBytes: defaultMaxResponseHeaders + 1},
	}

	for index, options := range tests {
		t.Run(strconv.Itoa(index), func(t *testing.T) {
			t.Parallel()
			client, err := New(context.Background(), "http://127.0.0.1", options)
			requireErrorCode(t, err, CodeInvalidOptions)
			if client != nil {
				client.CloseIdleConnections()
				t.Fatal("New() returned a client for invalid options")
			}
		})
	}
}

func TestLiteralAddressDoesNotUseResolver(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32
	resolver := resolverFunc(func(context.Context, string, string) ([]netip.Addr, error) {
		calls.Add(1)
		return nil, errors.New("must not be called")
	})
	client, err := New(context.Background(), "http://127.0.0.1:8000", Options{Resolver: resolver})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	client.CloseIdleConnections()
	if got := calls.Load(); got != 0 {
		t.Fatalf("resolver calls = %d, want 0", got)
	}
}

func TestDialRevalidatesDNSAndBlocksRebinding(t *testing.T) {
	t.Parallel()

	resolver := &scriptedResolver{replies: []resolverReply{
		{addresses: []netip.Addr{netip.MustParseAddr("127.0.0.1")}},
		{addresses: []netip.Addr{netip.MustParseAddr("169.254.169.254")}},
	}}
	var dialCalls atomic.Int32
	client, err := New(context.Background(), "http://rebind.internal:8000", Options{
		Resolver: resolver,
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			dialCalls.Add(1)
			return nil, errors.New("dialer must not receive a denied address")
		},
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	t.Cleanup(client.CloseIdleConnections)

	_, err = client.Get(context.Background(), Request{Path: "/v1/models", MaxBodyBytes: 1024})
	requireErrorCode(t, err, CodeDestinationDenied)
	if got := dialCalls.Load(); got != 0 {
		t.Fatalf("dial calls = %d, want 0", got)
	}
	if got := len(resolver.Calls()); got != 2 {
		t.Fatalf("resolver calls = %d, want 2", got)
	}
}

// DNS 返回多条地址时，排前地址超时（如 SYN 被丢）不得放弃其余健康地址；
// 全部穷尽后再按最后错误分类。
func TestDialTriesRemainingAddressesAfterTimeout(t *testing.T) {
	t.Parallel()

	observed := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		observed <- request.URL.RequestURI()
		_, _ = io.WriteString(writer, "ok")
	}))
	defer server.Close()
	port := testServerPort(t, server)

	resolver := &scriptedResolver{replies: []resolverReply{
		{addresses: []netip.Addr{netip.MustParseAddr("10.255.255.1"), netip.MustParseAddr("127.0.0.1")}},
	}}
	dialer := &net.Dialer{}
	client, err := New(context.Background(), "http://backend.test:"+port, Options{
		Resolver: resolver,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			// 模拟排在前列的地址对 SYN 丢包：立即以连接超时失败。
			if strings.HasPrefix(address, "10.255.255.1:") {
				return nil, context.DeadlineExceeded
			}
			return dialer.DialContext(ctx, network, address)
		},
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer client.CloseIdleConnections()

	response, err := client.Get(context.Background(), Request{Path: "/v1/models", MaxBodyBytes: 1024})
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	if response.StatusCode != http.StatusOK || string(response.Body) != "ok" {
		t.Fatalf("Get() response = %#v", response)
	}
	if got := <-observed; got != "/v1/models" {
		t.Fatalf("request URI = %q", got)
	}
}

func TestGetDialsValidatedIPAndPreservesHost(t *testing.T) {
	t.Parallel()

	type observation struct {
		host          string
		requestURI    string
		authorization string
		accept        string
		userAgent     string
	}
	observed := make(chan observation, 1)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		observed <- observation{
			host:          request.Host,
			requestURI:    request.URL.RequestURI(),
			authorization: request.Header.Get("Authorization"),
			accept:        request.Header.Get("Accept"),
			userAgent:     request.Header.Get("User-Agent"),
		}
		writer.Header().Set("X-Upstream", "ready")
		writer.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(writer, "ok")
	}))
	defer server.Close()

	port := testServerPort(t, server)
	resolver := &scriptedResolver{replies: []resolverReply{{addresses: []netip.Addr{netip.MustParseAddr("127.0.0.1")}}}}
	dialer := &net.Dialer{}
	var dialMu sync.Mutex
	var dialAddresses []string
	client, err := New(context.Background(), "http://BACKEND.TEST:"+port, Options{
		Resolver: resolver,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			dialMu.Lock()
			dialAddresses = append(dialAddresses, address)
			dialMu.Unlock()
			return dialer.DialContext(ctx, network, address)
		},
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer client.CloseIdleConnections()
	if got, want := client.BaseURL(), "http://backend.test:"+port; got != want {
		t.Fatalf("BaseURL() = %q, want %q", got, want)
	}

	response, err := client.Get(context.Background(), Request{
		Path:         "/v1/models?limit=1",
		BearerToken:  []byte("catalog-token"),
		MaxBodyBytes: 1024,
	})
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	if response.StatusCode != http.StatusOK || string(response.Body) != "ok" || response.Header.Get("X-Upstream") != "ready" {
		t.Fatalf("Get() response = %#v", response)
	}
	wantHost := "backend.test:" + port
	if got := <-observed; got != (observation{
		host:          wantHost,
		requestURI:    "/v1/models?limit=1",
		authorization: "Bearer catalog-token",
		accept:        "application/json",
		userAgent:     probeUserAgent,
	}) {
		t.Fatalf("upstream observation = %#v", got)
	}
	dialMu.Lock()
	gotDialAddresses := append([]string(nil), dialAddresses...)
	dialMu.Unlock()
	if len(gotDialAddresses) != 1 || gotDialAddresses[0] != net.JoinHostPort("127.0.0.1", port) {
		t.Fatalf("dial addresses = %#v", gotDialAddresses)
	}
	if got := len(resolver.Calls()); got != 2 {
		t.Fatalf("resolver calls = %d, want validation plus connection lookup", got)
	}
}

func TestEveryNewConnectionRevalidatesDNS(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(writer, "ok")
	}))
	defer server.Close()
	port := testServerPort(t, server)
	resolver := &scriptedResolver{replies: []resolverReply{{addresses: []netip.Addr{netip.MustParseAddr("127.0.0.1")}}}}
	client, err := New(context.Background(), "http://pool.internal:"+port, Options{Resolver: resolver})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer client.CloseIdleConnections()

	for index := 0; index < 2; index++ {
		if _, err := client.Get(context.Background(), Request{Path: "/health", MaxBodyBytes: 16}); err != nil {
			t.Fatalf("Get() %d error = %v", index, err)
		}
	}
	beforeClose := len(resolver.Calls())
	client.CloseIdleConnections()
	if _, err := client.Get(context.Background(), Request{Path: "/health", MaxBodyBytes: 16}); err != nil {
		t.Fatalf("Get() after CloseIdleConnections error = %v", err)
	}
	afterClose := len(resolver.Calls())
	if beforeClose < 2 {
		t.Fatalf("resolver calls before close = %d, want at least 2", beforeClose)
	}
	if afterClose != beforeClose+1 {
		t.Fatalf("resolver calls after close = %d, want %d", afterClose, beforeClose+1)
	}
}

func TestGetDoesNotUseEnvironmentProxy(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	t.Setenv("NO_PROXY", "")

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(writer, "direct")
	}))
	defer server.Close()
	port := testServerPort(t, server)
	resolver := &scriptedResolver{replies: []resolverReply{{addresses: []netip.Addr{netip.MustParseAddr("127.0.0.1")}}}}
	client, err := New(context.Background(), "http://proxy-test.internal:"+port, Options{Resolver: resolver})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer client.CloseIdleConnections()

	response, err := client.Get(context.Background(), Request{Path: "/health", MaxBodyBytes: 32})
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	if string(response.Body) != "direct" {
		t.Fatalf("body = %q, want direct", response.Body)
	}
}

func TestGetForbidsRedirectWithoutFollowingIt(t *testing.T) {
	t.Parallel()

	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		targetHits.Add(1)
	}))
	defer target.Close()
	source := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		http.Redirect(writer, request, target.URL+"/metadata", http.StatusTemporaryRedirect)
	}))
	defer source.Close()

	port := testServerPort(t, source)
	resolver := &scriptedResolver{replies: []resolverReply{{addresses: []netip.Addr{netip.MustParseAddr("127.0.0.1")}}}}
	client, err := New(context.Background(), "http://redirect.internal:"+port, Options{Resolver: resolver})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer client.CloseIdleConnections()

	_, err = client.Get(context.Background(), Request{Path: "/health", MaxBodyBytes: 1024})
	requireErrorCode(t, err, CodeRedirectForbidden)
	if got := targetHits.Load(); got != 0 {
		t.Fatalf("redirect target hits = %d, want 0", got)
	}
}

func TestGetRejectsUnsafeEndpointAndHeadersBeforeDial(t *testing.T) {
	t.Parallel()

	var dialCalls atomic.Int32
	client, err := New(context.Background(), "http://127.0.0.1:65535", Options{
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			dialCalls.Add(1)
			return nil, errors.New("unexpected dial")
		},
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer client.CloseIdleConnections()

	tests := []Request{
		{Path: "", MaxBodyBytes: 1},
		{Path: "relative", MaxBodyBytes: 1},
		{Path: "//other.internal/path", MaxBodyBytes: 1},
		{Path: "http://other.internal/path", MaxBodyBytes: 1},
		{Path: "/v1/models#fragment", MaxBodyBytes: 1},
		{Path: "/%2f%2fother.internal", MaxBodyBytes: 1},
		{Path: `/v1\models`, MaxBodyBytes: 1},
		{Path: "/v1/models", MaxBodyBytes: 0},
		{Path: "/v1/models", MaxBodyBytes: maximumProbeBodyBytes + 1},
		{Path: "/v1/models", BearerToken: []byte(" leading-space"), MaxBodyBytes: 1},
		{Path: "/v1/models", BearerToken: []byte("embedded\ttab"), MaxBodyBytes: 1},
		{Path: "/v1/models", BearerToken: []byte("line\rbreak"), MaxBodyBytes: 1},
		{Path: "/v1/models", BearerToken: []byte(strings.Repeat("x", maximumBearerTokenBytes+1)), MaxBodyBytes: 1},
	}

	for index, request := range tests {
		t.Run(strconv.Itoa(index), func(t *testing.T) {
			_, requestErr := client.Get(context.Background(), request)
			requireErrorCode(t, requestErr, CodeInvalidRequest)
		})
	}
	if got := dialCalls.Load(); got != 0 {
		t.Fatalf("dial calls = %d, want 0", got)
	}
}

func TestGetEnforcesResponseBodyLimit(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		handler http.HandlerFunc
	}{
		{
			name: "declared content length",
			handler: func(writer http.ResponseWriter, _ *http.Request) {
				writer.Header().Set("Content-Length", "6")
				_, _ = io.WriteString(writer, "abcdef")
			},
		},
		{
			name: "streamed response",
			handler: func(writer http.ResponseWriter, _ *http.Request) {
				writer.WriteHeader(http.StatusOK)
				writer.(http.Flusher).Flush()
				_, _ = io.WriteString(writer, "abcdef")
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(test.handler)
			defer server.Close()
			port := testServerPort(t, server)
			resolver := &scriptedResolver{replies: []resolverReply{{addresses: []netip.Addr{netip.MustParseAddr("127.0.0.1")}}}}
			client, err := New(context.Background(), "http://size.internal:"+port, Options{Resolver: resolver})
			if err != nil {
				t.Fatalf("New() error = %v", err)
			}
			defer client.CloseIdleConnections()

			_, err = client.Get(context.Background(), Request{Path: "/health", MaxBodyBytes: 5})
			requireErrorCode(t, err, CodeResponseTooLarge)
		})
	}
}

func TestGetHonorsRequestTimeout(t *testing.T) {
	t.Parallel()

	release := make(chan struct{})
	defer close(release)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		select {
		case <-request.Context().Done():
		case <-release:
		}
	}))
	defer server.Close()
	port := testServerPort(t, server)
	resolver := &scriptedResolver{replies: []resolverReply{{addresses: []netip.Addr{netip.MustParseAddr("127.0.0.1")}}}}
	client, err := New(context.Background(), "http://timeout.internal:"+port, Options{
		Resolver:              resolver,
		RequestTimeout:        50 * time.Millisecond,
		ResponseHeaderTimeout: time.Second,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer client.CloseIdleConnections()

	started := time.Now()
	_, err = client.Get(context.Background(), Request{Path: "/health", MaxBodyBytes: 16})
	requireErrorCode(t, err, CodeTimeout)
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("request timeout took %v", elapsed)
	}
}

func TestGetHonorsCallerCancellation(t *testing.T) {
	t.Parallel()

	requestStarted := make(chan struct{})
	release := make(chan struct{})
	defer close(release)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		close(requestStarted)
		writer.WriteHeader(http.StatusOK)
		writer.(http.Flusher).Flush()
		select {
		case <-request.Context().Done():
		case <-release:
		}
	}))
	defer server.Close()
	port := testServerPort(t, server)
	resolver := &scriptedResolver{replies: []resolverReply{{addresses: []netip.Addr{netip.MustParseAddr("127.0.0.1")}}}}
	client, err := New(context.Background(), "http://cancel.internal:"+port, Options{Resolver: resolver})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer client.CloseIdleConnections()

	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		_, requestErr := client.Get(ctx, Request{Path: "/health", MaxBodyBytes: 16})
		result <- requestErr
	}()
	select {
	case <-requestStarted:
	case <-time.After(time.Second):
		t.Fatal("upstream request did not start")
	}
	cancel()
	select {
	case requestErr := <-result:
		requireErrorCode(t, requestErr, CodeCanceled)
	case <-time.After(time.Second):
		t.Fatal("Get() did not stop after caller cancellation")
	}
}

func TestHTTPSPreservesSNIAndVerifiesHostname(t *testing.T) {
	t.Parallel()

	type observation struct {
		host string
		sni  string
	}
	observed := make(chan observation, 1)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		observed <- observation{host: request.Host, sni: request.TLS.ServerName}
		_, _ = io.WriteString(writer, "secure")
	}))
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.StartTLS()
	defer server.Close()
	certificate := server.Certificate()
	if len(certificate.DNSNames) == 0 {
		t.Fatal("httptest certificate has no DNS name")
	}
	hostname := certificate.DNSNames[0]
	port := testServerPort(t, server)
	rootCAs := x509.NewCertPool()
	rootCAs.AddCert(certificate)
	resolver := &scriptedResolver{replies: []resolverReply{{addresses: []netip.Addr{netip.MustParseAddr("127.0.0.1")}}}}
	client, err := New(context.Background(), "https://"+hostname+":"+port, Options{
		Resolver: resolver,
		rootCAs:  rootCAs,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer client.CloseIdleConnections()

	response, err := client.Get(context.Background(), Request{Path: "/health", MaxBodyBytes: 32})
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	if string(response.Body) != "secure" {
		t.Fatalf("body = %q", response.Body)
	}
	want := observation{host: hostname + ":" + port, sni: hostname}
	if got := <-observed; got != want {
		t.Fatalf("TLS observation = %#v, want %#v", got, want)
	}
}

func TestHTTPSRejectsHostnameMismatch(t *testing.T) {
	t.Parallel()

	server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.StartTLS()
	defer server.Close()
	rootCAs := x509.NewCertPool()
	rootCAs.AddCert(server.Certificate())
	port := testServerPort(t, server)
	resolver := &scriptedResolver{replies: []resolverReply{{addresses: []netip.Addr{netip.MustParseAddr("127.0.0.1")}}}}
	client, err := New(context.Background(), "https://wrong-host.invalid:"+port, Options{
		Resolver: resolver,
		rootCAs:  rootCAs,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer client.CloseIdleConnections()

	_, err = client.Get(context.Background(), Request{Path: "/health", MaxBodyBytes: 32})
	requireErrorCode(t, err, CodeTLSFailed)
}

func TestDialFailuresAreSanitized(t *testing.T) {
	t.Parallel()

	const sensitive = "10.2.3.4 secret-token"
	resolver := &scriptedResolver{replies: []resolverReply{{addresses: []netip.Addr{netip.MustParseAddr("127.0.0.1")}}}}
	client, err := New(context.Background(), "http://failure.internal:8000", Options{
		Resolver: resolver,
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			return nil, errors.New(sensitive)
		},
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer client.CloseIdleConnections()

	_, err = client.Get(context.Background(), Request{Path: "/health", MaxBodyBytes: 32})
	requireErrorCode(t, err, CodeConnectFailed)
	if strings.Contains(err.Error(), sensitive) || strings.Contains(err.Error(), "failure.internal") {
		t.Fatalf("error disclosed target detail: %v", err)
	}
}

func testServerPort(t *testing.T, server *httptest.Server) string {
	t.Helper()
	_, port, err := net.SplitHostPort(server.Listener.Addr().String())
	if err != nil {
		t.Fatalf("SplitHostPort(%q): %v", server.Listener.Addr(), err)
	}
	return port
}

func requireErrorCode(t *testing.T, err error, want ErrorCode) {
	t.Helper()
	if err == nil {
		t.Fatalf("error = nil, want code %q", want)
	}
	got, ok := CodeOf(err)
	if !ok {
		t.Fatalf("error %T is not classified: %v", err, err)
	}
	if got != want {
		t.Fatalf("error code = %q, want %q (error: %v)", got, want, err)
	}
}
