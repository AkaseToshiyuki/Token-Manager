package backendservice

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"reflect"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	"github.com/AkaseToshiyuki/TokenManager/internal/provider"
	"github.com/AkaseToshiyuki/TokenManager/internal/upstreamhttp"
)

const testBaseURL = "http://model.internal:8000"

type recordedRequest struct {
	path          string
	authorization string
	host          string
}

type fakeHTTPResponse struct {
	status int
	body   string
	header http.Header
}

type pipeUpstream struct {
	handler func(*http.Request) fakeHTTPResponse

	mu        sync.Mutex
	requests  []recordedRequest
	dialAddrs []string
	closed    bool
	clients   map[*cancelingPipeConn]struct{}
	workers   sync.WaitGroup
}

type cancelingPipeConn struct {
	net.Conn
	cancel context.CancelFunc
}

func (connection *cancelingPipeConn) Close() error {
	connection.cancel()
	return connection.Conn.Close()
}

func (upstream *pipeUpstream) dial(ctx context.Context, _, address string) (net.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	client, server := net.Pipe()
	// net/http's dialing context may be detached from the HTTP request.
	// Model server-side cancellation explicitly when the client closes its pipe.
	serverCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	wrapped := &cancelingPipeConn{Conn: client, cancel: cancel}
	upstream.mu.Lock()
	if upstream.closed {
		upstream.mu.Unlock()
		_ = wrapped.Close()
		_ = server.Close()
		return nil, net.ErrClosed
	}
	if upstream.clients == nil {
		upstream.clients = make(map[*cancelingPipeConn]struct{})
	}
	upstream.clients[wrapped] = struct{}{}
	upstream.workers.Add(1)
	upstream.dialAddrs = append(upstream.dialAddrs, address)
	upstream.mu.Unlock()
	go func() {
		defer upstream.workers.Done()
		defer cancel()
		defer func() { upstream.mu.Lock(); delete(upstream.clients, wrapped); upstream.mu.Unlock() }()
		upstream.serveOne(serverCtx, server)
	}()
	return wrapped, nil
}

func (upstream *pipeUpstream) serveOne(ctx context.Context, connection net.Conn) {
	defer connection.Close()
	request, err := http.ReadRequest(bufio.NewReader(connection))
	if err != nil {
		return
	}
	defer request.Body.Close()
	request = request.WithContext(ctx)
	upstream.mu.Lock()
	upstream.requests = append(upstream.requests, recordedRequest{
		path:          request.URL.RequestURI(),
		authorization: request.Header.Get("Authorization"),
		host:          request.Host,
	})
	upstream.mu.Unlock()
	output := upstream.handler(request)
	if output.status == 0 {
		output.status = http.StatusOK
	}
	if output.header == nil {
		output.header = make(http.Header)
	}
	output.header.Set("Content-Type", "application/json")
	output.header.Set("Connection", "close")
	response := &http.Response{
		StatusCode:    output.status,
		Status:        fmt.Sprintf("%d %s", output.status, http.StatusText(output.status)),
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        output.header,
		Body:          io.NopCloser(strings.NewReader(output.body)),
		ContentLength: int64(len(output.body)),
		Close:         true,
		Request:       request,
	}
	_ = response.Write(connection)
}

func (upstream *pipeUpstream) cleanup(t *testing.T) {
	t.Helper()
	upstream.mu.Lock()
	upstream.closed = true
	clients := make([]*cancelingPipeConn, 0, len(upstream.clients))
	for client := range upstream.clients {
		clients = append(clients, client)
	}
	upstream.mu.Unlock()
	for _, client := range clients {
		_ = client.Close()
	}
	done := make(chan struct{})
	go func() { upstream.workers.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Error("fake upstream workers did not exit")
	}
}

func (upstream *pipeUpstream) snapshot() ([]recordedRequest, []string) {
	upstream.mu.Lock()
	defer upstream.mu.Unlock()
	requests := append([]recordedRequest(nil), upstream.requests...)
	addresses := append([]string(nil), upstream.dialAddrs...)
	return requests, addresses
}

type fakeResolver struct {
	addresses []netip.Addr
	calls     atomic.Int64
}

func (resolver *fakeResolver) LookupNetIP(_ context.Context, network, host string) ([]netip.Addr, error) {
	resolver.calls.Add(1)
	if network != "ip" || host != "model.internal" {
		return nil, errors.New("unexpected resolver input")
	}
	return append([]netip.Addr(nil), resolver.addresses...), nil
}

func newPipeProber(t *testing.T, handler func(*http.Request) fakeHTTPResponse) (*Prober, *pipeUpstream, *fakeResolver) {
	t.Helper()
	upstream := &pipeUpstream{handler: handler}
	t.Cleanup(func() { upstream.cleanup(t) })
	resolver := &fakeResolver{addresses: []netip.Addr{netip.MustParseAddr("127.0.0.1")}}
	prober, err := NewProber(Options{Resolver: resolver, DialContext: upstream.dial})
	if err != nil {
		t.Fatal(err)
	}
	return prober, upstream, resolver
}

func TestProbeAutoVLLMProducesVerifiedSnapshot(t *testing.T) {
	prober, upstream, resolver := newPipeProber(t, func(request *http.Request) fakeHTTPResponse {
		switch request.URL.Path {
		case "/version":
			return fakeHTTPResponse{status: 200, body: `{"version":"0.27.1"}`}
		case "/health":
			return fakeHTTPResponse{status: 204}
		case "/v1/models":
			return fakeHTTPResponse{status: 200, body: `{"object":"list","data":[{"id":"model-a","owned_by":"team"},{"id":"model-b","unknown":"discard"}]}`}
		default:
			return fakeHTTPResponse{status: 404}
		}
	})
	start := time.Date(2026, 8, 16, 10, 0, 0, 0, time.FixedZone("CST", 8*60*60))
	clockCalls := 0
	prober.now = func() time.Time {
		clockCalls++
		if clockCalls == 1 {
			return start
		}
		return start.Add(12 * time.Millisecond)
	}
	token := []byte("synthetic-test-bearer")
	result, err := prober.Probe(context.Background(), ProbeInput{
		BaseURL:            testBaseURL,
		ConfiguredProvider: catalog.ProviderAuto,
		BearerToken:        token,
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Selection.Effective != provider.KindVLLM || result.Selection.Evidence.Confidence != provider.ConfidenceHigh {
		t.Fatalf("selection = %+v", result.Selection)
	}
	wantObserved := start.Add(12 * time.Millisecond).UTC()
	if result.Snapshot.ObservedAt != wantObserved || result.Snapshot.LatencyMillis != 12 {
		t.Fatalf("snapshot timing = %s/%d, want %s/12", result.Snapshot.ObservedAt, result.Snapshot.LatencyMillis, wantObserved)
	}
	if result.Snapshot.EffectiveProvider != catalog.ProviderVLLM ||
		result.Snapshot.ProviderConfidence != catalog.ConfidenceHigh ||
		result.Snapshot.HealthState != catalog.HealthHealthy ||
		result.Snapshot.ReasonCode != catalog.ReasonProbeOK {
		t.Fatalf("snapshot state = %+v", result.Snapshot)
	}
	wantEvidence := catalog.ProviderEvidence{
		Provider:   catalog.ProviderVLLM,
		Source:     catalog.EvidenceSourceVersion,
		Code:       catalog.EvidenceCodeVLLMVersion,
		Confidence: catalog.ConfidenceHigh,
		ObservedAt: wantObserved,
		Summary:    "vLLM version contract matched",
	}
	if len(result.Snapshot.ProviderEvidence) != 1 || result.Snapshot.ProviderEvidence[0] != wantEvidence {
		t.Fatalf("provider evidence = %+v, want %+v", result.Snapshot.ProviderEvidence, wantEvidence)
	}
	wantModels := []catalog.DiscoveredModel{
		{UpstreamModelID: "model-a", OwnedBy: "team", MetadataJSON: safeModelMetadata(provider.KindVLLM, provider.Model{ID: "model-a", OwnedBy: "team"})},
		{UpstreamModelID: "model-b", MetadataJSON: safeModelMetadata(provider.KindVLLM, provider.Model{ID: "model-b"})},
	}
	if fmt.Sprint(result.Snapshot.Models.Models) != fmt.Sprint(wantModels) || !result.Snapshot.Models.Complete {
		t.Fatalf("models = %+v, want %+v", result.Snapshot.Models, wantModels)
	}
	requests, addresses := upstream.snapshot()
	if len(requests) != 5 || resolver.calls.Load() != 6 {
		t.Fatalf("requests/resolutions = %d/%d, want 5/6", len(requests), resolver.calls.Load())
	}
	paths := []string{requests[0].path, requests[1].path, requests[2].path, requests[3].path, requests[4].path}
	if fmt.Sprint(paths) != fmt.Sprint([]string{"/model_info", "/get_model_info", "/version", "/health", "/v1/models"}) {
		t.Fatalf("paths = %v", paths)
	}
	for _, request := range requests {
		if request.authorization != "Bearer "+string(token) || request.host != "model.internal:8000" {
			t.Fatalf("fixed request = %+v", request)
		}
	}
	for _, address := range addresses {
		if address != "127.0.0.1:8000" {
			t.Fatalf("dial address = %q", address)
		}
	}
}

func TestProbeAutoGenericCachesModelsAcrossAllAdapterOperations(t *testing.T) {
	var modelRequests atomic.Int64
	prober, upstream, _ := newPipeProber(t, func(request *http.Request) fakeHTTPResponse {
		switch request.URL.Path {
		case "/version", "/props":
			return fakeHTTPResponse{status: 404}
		case "/v1/models":
			modelRequests.Add(1)
			return fakeHTTPResponse{status: 200, body: `{"data":[{"id":"generic"}]}`}
		default:
			return fakeHTTPResponse{status: 404}
		}
	})
	result, err := prober.Probe(context.Background(), ProbeInput{
		BaseURL:            testBaseURL,
		ConfiguredProvider: catalog.ProviderAuto,
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Snapshot.EffectiveProvider != catalog.ProviderGenericOpenAI || modelRequests.Load() != 1 {
		t.Fatalf("provider/model requests = %s/%d", result.Snapshot.EffectiveProvider, modelRequests.Load())
	}
	requests, _ := upstream.snapshot()
	if len(requests) != 5 {
		t.Fatalf("network requests = %d, want model_info, get_model_info, version, props, and one models", len(requests))
	}
}

func TestProbeManualProviderKeepsIntentAndOptionalEvidenceCannotBlock(t *testing.T) {
	t.Run("unrelated fingerprint failure is ignored", func(t *testing.T) {
		prober, _, _ := newPipeProber(t, func(request *http.Request) fakeHTTPResponse {
			switch request.URL.Path {
			case "/health":
				return fakeHTTPResponse{status: 200, body: `{"status":"ok"}`}
			case "/v1/models":
				return fakeHTTPResponse{status: 200, body: `{"data":[{"id":"llama"}]}`}
			case "/version":
				return fakeHTTPResponse{status: 500}
			default:
				return fakeHTTPResponse{status: 404}
			}
		})
		result, err := prober.Probe(context.Background(), ProbeInput{
			BaseURL:               testBaseURL,
			ConfiguredProvider:    catalog.ProviderLlamaCPP,
			CollectManualEvidence: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if result.Selection.Effective != provider.KindLlamaCPP || result.Selection.Mismatch || result.Selection.Evidence.Matched ||
			len(result.Snapshot.ProviderEvidence) != 0 {
			t.Fatalf("selection = %+v", result.Selection)
		}
		if result.Snapshot.EffectiveProvider != catalog.ProviderLlamaCPP || result.Snapshot.ProviderConfidence != catalog.ConfidenceMedium {
			t.Fatalf("snapshot provider = %+v", result.Snapshot)
		}
	})

	t.Run("successful mismatching evidence is display only", func(t *testing.T) {
		prober, _, _ := newPipeProber(t, func(request *http.Request) fakeHTTPResponse {
			switch request.URL.Path {
			case "/health":
				return fakeHTTPResponse{status: 200, body: `{"status":"ok"}`}
			case "/v1/models":
				return fakeHTTPResponse{status: 200, body: `{"data":[{"id":"manual"}]}`}
			case "/version":
				return fakeHTTPResponse{status: 200, body: `{"version":"0.27.1"}`}
			default:
				return fakeHTTPResponse{status: 404}
			}
		})
		result, err := prober.Probe(context.Background(), ProbeInput{
			BaseURL:               testBaseURL,
			ConfiguredProvider:    catalog.ProviderLlamaCPP,
			CollectManualEvidence: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if !result.Selection.Mismatch || result.Selection.Evidence.Provider != provider.KindVLLM ||
			result.Selection.Effective != provider.KindLlamaCPP || result.Snapshot.EffectiveProvider != catalog.ProviderLlamaCPP ||
			len(result.Snapshot.ProviderEvidence) != 1 || result.Snapshot.ProviderEvidence[0].Provider != catalog.ProviderVLLM {
			t.Fatalf("manual selection was not preserved: %+v / %+v", result.Selection, result.Snapshot)
		}
	})
}

func TestManualOptionalEvidenceInternalDeadlineDoesNotUndoMandatorySuccess(t *testing.T) {
	optionalStarted := make(chan struct{}, 1)
	release := make(chan struct{})
	defer close(release)
	prober, _, _ := newPipeProber(t, func(request *http.Request) fakeHTTPResponse {
		switch request.URL.Path {
		case "/health":
			return fakeHTTPResponse{status: 200}
		case "/v1/models":
			return fakeHTTPResponse{status: 200, body: `{"data":[{"id":"manual"}]}`}
		case "/version":
			optionalStarted <- struct{}{}
			<-release
			return fakeHTTPResponse{status: 200, body: `{"version":"0.27.1"}`}
		default:
			return fakeHTTPResponse{status: 404}
		}
	})
	prober.duration = 20 * time.Millisecond
	result, err := prober.Probe(context.Background(), ProbeInput{
		BaseURL:               testBaseURL,
		ConfiguredProvider:    catalog.ProviderVLLM,
		CollectManualEvidence: true,
	})
	if err != nil {
		t.Fatalf("optional timeout overturned mandatory success: %v", err)
	}
	if result.Snapshot.HealthState != catalog.HealthHealthy ||
		result.Snapshot.EffectiveProvider != catalog.ProviderVLLM ||
		len(optionalStarted) != 1 {
		t.Fatalf("result = %+v, optional started=%d", result, len(optionalStarted))
	}
}

func TestManualOptionalEvidenceStillHonorsParentCancellation(t *testing.T) {
	optionalStarted := make(chan struct{}, 1)
	release := make(chan struct{})
	defer close(release)
	prober, _, _ := newPipeProber(t, func(request *http.Request) fakeHTTPResponse {
		switch request.URL.Path {
		case "/health":
			return fakeHTTPResponse{status: 200}
		case "/v1/models":
			return fakeHTTPResponse{status: 200, body: `{"data":[{"id":"manual"}]}`}
		case "/version":
			optionalStarted <- struct{}{}
			<-release
			return fakeHTTPResponse{status: 404}
		default:
			return fakeHTTPResponse{status: 404}
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	resultChannel := make(chan error, 1)
	go func() {
		_, err := prober.Probe(ctx, ProbeInput{
			BaseURL:               testBaseURL,
			ConfiguredProvider:    catalog.ProviderVLLM,
			CollectManualEvidence: true,
		})
		resultChannel <- err
	}()
	select {
	case <-optionalStarted:
	case <-time.After(time.Second):
		t.Fatal("optional fingerprint did not start")
	}
	cancel()
	select {
	case err := <-resultChannel:
		assertError(t, err, CodeProbeCanceled, "")
	case <-time.After(time.Second):
		t.Fatal("parent cancellation did not stop optional fingerprint")
	}
}

func TestProbeOverloadProducesDegradedUsableSnapshot(t *testing.T) {
	prober, _, _ := newPipeProber(t, func(request *http.Request) fakeHTTPResponse {
		if request.URL.Path == "/health" {
			return fakeHTTPResponse{status: 429}
		}
		return fakeHTTPResponse{status: 200, body: `{"data":[{"id":"busy-model"}]}`}
	})
	result, err := prober.Probe(context.Background(), ProbeInput{
		BaseURL:            testBaseURL,
		ConfiguredProvider: catalog.ProviderVLLM,
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Snapshot.HealthState != catalog.HealthDegraded || result.Snapshot.ReasonCode != catalog.ReasonOverloaded {
		t.Fatalf("overload snapshot = %+v", result.Snapshot)
	}
}

func TestProbeHardHealthFailureHasStableSafeClassification(t *testing.T) {
	t.Run("authentication", func(t *testing.T) {
		prober, _, _ := newPipeProber(t, func(*http.Request) fakeHTTPResponse {
			return fakeHTTPResponse{status: 401, body: `{"malicious":"http://secret.internal"}`}
		})
		result, err := prober.Probe(context.Background(), ProbeInput{
			BaseURL:            testBaseURL,
			ConfiguredProvider: catalog.ProviderVLLM,
		})
		if !reflect.DeepEqual(result, ProbeResult{}) {
			t.Fatalf("failure returned snapshot = %+v", result)
		}
		assertError(t, err, CodeUpstreamInvalidResponse, provider.ReasonAuthenticationFailed)
		if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "http") {
			t.Fatalf("error leaked response or URL: %q", err)
		}
	})

	t.Run("transport", func(t *testing.T) {
		resolver := &fakeResolver{addresses: []netip.Addr{netip.MustParseAddr("127.0.0.1")}}
		prober, err := NewProber(Options{
			Resolver: resolver,
			DialContext: func(context.Context, string, string) (net.Conn, error) {
				return nil, errors.New("dial http://private.invalid with synthetic-secret")
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		_, err = prober.Probe(context.Background(), ProbeInput{
			BaseURL:            testBaseURL,
			ConfiguredProvider: catalog.ProviderVLLM,
		})
		assertError(t, err, CodeUpstreamUnreachable, provider.ReasonTransportFailure)
		if strings.Contains(err.Error(), "private") || strings.Contains(err.Error(), "synthetic") {
			t.Fatalf("error leaked cause: %q", err)
		}
	})
}

func TestProbeCancellationIsAnErrorNotAHealthSnapshot(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	defer close(release)
	prober, _, _ := newPipeProber(t, func(request *http.Request) fakeHTTPResponse {
		if request.URL.Path == "/health" {
			started <- struct{}{}
			<-release
		}
		return fakeHTTPResponse{status: 200, body: `{}`}
	})
	ctx, cancel := context.WithCancel(context.Background())
	resultChannel := make(chan struct {
		result ProbeResult
		err    error
	}, 1)
	go func() {
		result, err := prober.Probe(ctx, ProbeInput{
			BaseURL:            testBaseURL,
			ConfiguredProvider: catalog.ProviderVLLM,
		})
		resultChannel <- struct {
			result ProbeResult
			err    error
		}{result: result, err: err}
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("probe did not reach health request")
	}
	cancel()
	select {
	case output := <-resultChannel:
		if !reflect.DeepEqual(output.result, ProbeResult{}) {
			t.Fatalf("canceled probe returned snapshot = %+v", output.result)
		}
		assertError(t, output.err, CodeProbeCanceled, "")
	case <-time.After(time.Second):
		t.Fatal("canceled probe did not return promptly")
	}
}

func TestProbeCapacityIsProcessWideAndNonBlocking(t *testing.T) {
	started := make(chan struct{}, MaxConcurrentProbes)
	release := make(chan struct{})
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	prober, pipeServer, resolver := newPipeProber(t, func(request *http.Request) fakeHTTPResponse {
		switch request.URL.Path {
		case "/health":
			started <- struct{}{}
			<-release
			return fakeHTTPResponse{status: 200}
		case "/v1/models":
			return fakeHTTPResponse{status: 200, body: `{"data":[{"id":"model"}]}`}
		default:
			return fakeHTTPResponse{status: 404}
		}
	})
	results := make(chan error, MaxConcurrentProbes)
	for range MaxConcurrentProbes {
		go func() {
			_, err := prober.Probe(context.Background(), ProbeInput{
				BaseURL:            testBaseURL,
				ConfiguredProvider: catalog.ProviderVLLM,
			})
			results <- err
		}()
	}
	for range MaxConcurrentProbes {
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("did not occupy all probe permits")
		}
	}
	secondProber, err := NewProber(Options{Resolver: resolver, DialContext: pipeServer.dial})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_, err = secondProber.Probe(context.Background(), ProbeInput{
		BaseURL:            testBaseURL,
		ConfiguredProvider: catalog.ProviderVLLM,
	})
	if !errors.Is(err, ErrProbeBusy) {
		t.Fatalf("ninth probe error = %v, want ErrProbeBusy", err)
	}
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Fatalf("busy probe waited %s", elapsed)
	}
	releaseOnce.Do(func() { close(release) })
	for range MaxConcurrentProbes {
		if err := <-results; err != nil {
			t.Fatalf("permitted probe failed: %v", err)
		}
	}
}

func TestAdditionalCIDRsAreDefensivelyCopied(t *testing.T) {
	additional := []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")}
	upstream := &pipeUpstream{handler: func(request *http.Request) fakeHTTPResponse {
		if request.URL.Path == "/health" {
			return fakeHTTPResponse{status: 200}
		}
		return fakeHTTPResponse{status: 200, body: `{"data":[{"id":"model"}]}`}
	}}
	t.Cleanup(func() { upstream.cleanup(t) })
	resolver := &fakeResolver{addresses: []netip.Addr{netip.MustParseAddr("203.0.113.9")}}
	prober, err := NewProber(Options{
		AdditionalAllowedCIDRs: additional,
		Resolver:               resolver,
		DialContext:            upstream.dial,
	})
	if err != nil {
		t.Fatal(err)
	}
	additional[0] = netip.MustParsePrefix("10.0.0.0/8")
	_, err = prober.Probe(context.Background(), ProbeInput{
		BaseURL:            testBaseURL,
		ConfiguredProvider: catalog.ProviderVLLM,
	})
	if err != nil {
		t.Fatalf("caller mutation affected immutable options: %v", err)
	}
	addresses := func() []string {
		_, values := upstream.snapshot()
		return values
	}()
	for _, address := range addresses {
		if address != "203.0.113.9:8000" {
			t.Fatalf("dialed %q", address)
		}
	}
	if _, err := NewProber(Options{AdditionalAllowedCIDRs: []netip.Prefix{{}}}); code(t, err) != CodeValidationFailed {
		t.Fatalf("invalid prefix error = %v", err)
	}
}

func TestAdditionalCIDRCannotOverridePermanentDestinationDeny(t *testing.T) {
	var dialed atomic.Bool
	resolver := &fakeResolver{addresses: []netip.Addr{netip.MustParseAddr("169.254.169.254")}}
	prober, err := NewProber(Options{
		AdditionalAllowedCIDRs: []netip.Prefix{netip.MustParsePrefix("169.254.0.0/16")},
		Resolver:               resolver,
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			dialed.Store(true)
			return nil, errors.New("must not dial")
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = prober.Probe(context.Background(), ProbeInput{
		BaseURL:            testBaseURL,
		ConfiguredProvider: catalog.ProviderVLLM,
	})
	if code(t, err) != CodeDestinationNotAllowed || dialed.Load() {
		t.Fatalf("permanent deny error/dial = %v/%t", err, dialed.Load())
	}
}

func TestRedirectAndCompositeTimeoutStayClassifiedAndDoNotYieldSnapshots(t *testing.T) {
	t.Run("redirect", func(t *testing.T) {
		prober, upstream, _ := newPipeProber(t, func(*http.Request) fakeHTTPResponse {
			header := make(http.Header)
			header.Set("Location", "http://169.254.169.254/latest/meta-data")
			return fakeHTTPResponse{status: 307, header: header}
		})
		_, err := prober.Probe(context.Background(), ProbeInput{
			BaseURL:            testBaseURL,
			ConfiguredProvider: catalog.ProviderVLLM,
			BearerToken:        []byte("synthetic-redirect-token"),
		})
		assertError(t, err, CodeUpstreamRedirectForbidden, provider.ReasonTransportFailure)
		requests, _ := upstream.snapshot()
		if len(requests) != 1 || requests[0].host != "model.internal:8000" {
			t.Fatalf("redirect was followed: %+v", requests)
		}
	})

	t.Run("total deadline", func(t *testing.T) {
		started := make(chan struct{}, 1)
		release := make(chan struct{})
		defer close(release)
		prober, _, _ := newPipeProber(t, func(*http.Request) fakeHTTPResponse {
			started <- struct{}{}
			<-release
			return fakeHTTPResponse{status: 200}
		})
		prober.duration = 20 * time.Millisecond
		start := time.Now()
		_, err := prober.Probe(context.Background(), ProbeInput{
			BaseURL:            testBaseURL,
			ConfiguredProvider: catalog.ProviderVLLM,
		})
		assertError(t, err, CodeUpstreamTimeout, provider.ReasonTimeout)
		if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
			t.Fatalf("composite timeout returned after %s", elapsed)
		}
		if len(started) != 1 {
			t.Fatal("timeout did not reach upstream request")
		}
	})
}

func TestProbeRejectsNonCanonicalAndInvalidBorrowedInputsWithoutNetwork(t *testing.T) {
	prober, upstream, resolver := newPipeProber(t, func(*http.Request) fakeHTTPResponse {
		return fakeHTTPResponse{status: 500}
	})
	tests := []struct {
		name  string
		input ProbeInput
		want  ErrorCode
	}{
		{name: "noncanonical URL", input: ProbeInput{BaseURL: "HTTP://MODEL.INTERNAL:8000/", ConfiguredProvider: catalog.ProviderVLLM}, want: CodeInvalidBackendURL},
		{name: "invalid provider", input: ProbeInput{BaseURL: testBaseURL, ConfiguredProvider: "other"}, want: CodeValidationFailed},
		{name: "whitespace bearer", input: ProbeInput{BaseURL: testBaseURL, ConfiguredProvider: catalog.ProviderVLLM, BearerToken: []byte("bad token")}, want: CodeValidationFailed},
		{name: "oversized bearer", input: ProbeInput{BaseURL: testBaseURL, ConfiguredProvider: catalog.ProviderVLLM, BearerToken: make([]byte, maxBearerTokenBytes+1)}, want: CodeValidationFailed},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := prober.Probe(context.Background(), test.input)
			if code(t, err) != test.want {
				t.Fatalf("error = %v", err)
			}
		})
	}
	if _, err := (*Prober)(nil).Probe(context.Background(), ProbeInput{}); code(t, err) != CodeValidationFailed {
		t.Fatalf("nil prober error = %v", err)
	}
	if _, err := (&Prober{}).Probe(context.Background(), ProbeInput{}); code(t, err) != CodeValidationFailed {
		t.Fatalf("zero prober error = %v", err)
	}
	if _, err := prober.Probe(nil, ProbeInput{}); code(t, err) != CodeValidationFailed {
		t.Fatalf("nil context error = %v", err)
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := prober.Probe(canceled, ProbeInput{BaseURL: testBaseURL, ConfiguredProvider: catalog.ProviderVLLM}); code(t, err) != CodeProbeCanceled {
		t.Fatalf("pre-canceled context error = %v", err)
	}
	expired, expire := context.WithDeadline(context.Background(), time.Unix(1, 0))
	defer expire()
	if _, err := prober.Probe(expired, ProbeInput{BaseURL: testBaseURL, ConfiguredProvider: catalog.ProviderVLLM}); code(t, err) != CodeUpstreamTimeout {
		t.Fatalf("expired context error = %v", err)
	}
	requests, addresses := upstream.snapshot()
	if len(requests) != 0 || len(addresses) != 0 || resolver.calls.Load() != 0 {
		t.Fatalf("invalid input touched network: requests=%d dials=%d resolves=%d", len(requests), len(addresses), resolver.calls.Load())
	}
}

func TestFixedBridgePathLimitCacheAndErrorMappings(t *testing.T) {
	upstream := &pipeUpstream{handler: func(*http.Request) fakeHTTPResponse {
		return fakeHTTPResponse{status: 200, body: `{"data":[]}`}
	}}
	t.Cleanup(func() { upstream.cleanup(t) })
	resolver := &fakeResolver{addresses: []netip.Addr{netip.MustParseAddr("127.0.0.1")}}
	httpClient, err := upstreamhttp.New(context.Background(), testBaseURL, upstreamhttp.Options{
		Resolver: resolver, DialContext: upstream.dial,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer httpClient.CloseIdleConnections()
	client := newFixedProbeClient(httpClient, []byte("borrowed"))
	defer client.close()
	invalid := []struct {
		path  string
		limit int64
	}{
		{path: "/evil", limit: 1},
		{path: "/health", limit: provider.MaxFingerprintBodyBytes + 1},
		{path: "/v1/models", limit: provider.MaxModelsBodyBytes + 1},
	}
	for _, input := range invalid {
		_, err := client.Get(context.Background(), input.path, input.limit)
		if providerCode(t, err) != provider.CodeProbeFailed {
			t.Fatalf("bridge accepted path/limit %+v: %v", input, err)
		}
	}
	first, err := client.Get(context.Background(), "/v1/models", provider.MaxModelsBodyBytes)
	if err != nil {
		t.Fatal(err)
	}
	first.Body[0] = 'x'
	second, err := client.Get(context.Background(), "/v1/models", provider.MaxModelsBodyBytes)
	if err != nil {
		t.Fatal(err)
	}
	if string(second.Body) != `{"data":[]}` {
		t.Fatalf("cache escaped caller mutation: %q", second.Body)
	}
	requests, _ := upstream.snapshot()
	if len(requests) != 1 {
		t.Fatalf("bridge network requests = %d, want one cached request", len(requests))
	}

	mappings := []struct {
		upstream upstreamhttp.ErrorCode
		provider provider.ErrorCode
	}{
		{upstreamhttp.CodeTimeout, provider.CodeProbeTimeout},
		{upstreamhttp.CodeCanceled, provider.CodeProbeCanceled},
		{upstreamhttp.CodeTLSFailed, provider.CodeProbeTLSFailed},
		{upstreamhttp.CodeDestinationDenied, provider.CodeDestinationDenied},
		{upstreamhttp.CodeRedirectForbidden, provider.CodeRedirectForbidden},
		{upstreamhttp.CodeResponseTooLarge, provider.CodeResponseTooLarge},
		{upstreamhttp.CodeConnectFailed, provider.CodeProbeFailed},
		{upstreamhttp.CodeInvalidRequest, provider.CodeProbeFailed},
	}
	for _, mapping := range mappings {
		err := mapUpstreamProbeFailure(&upstreamhttp.Error{Code: mapping.upstream})
		if providerCode(t, err) != mapping.provider {
			t.Fatalf("mapping %s = %v", mapping.upstream, err)
		}
	}
	if providerCode(t, mapUpstreamProbeFailure(errors.New("unsafe"))) != provider.CodeProbeFailed {
		t.Fatal("unknown bridge error did not collapse")
	}
	if _, err := (*fixedProbeClient)(nil).Get(context.Background(), "/health", 1); providerCode(t, err) != provider.CodeProbeFailed {
		t.Fatalf("nil bridge error = %v", err)
	}
}

func TestProbeAutoDetectionAndDiscoveryErrorsMapToStableCodes(t *testing.T) {
	tests := []struct {
		name    string
		handler func(*http.Request) fakeHTTPResponse
		want    ErrorCode
	}{
		{
			name: "inconclusive",
			handler: func(*http.Request) fakeHTTPResponse {
				return fakeHTTPResponse{status: 404}
			},
			want: CodeProviderDetectionInconclusive,
		},
		{
			name: "invalid models",
			handler: func(request *http.Request) fakeHTTPResponse {
				if request.URL.Path == "/health" {
					return fakeHTTPResponse{status: 200}
				}
				return fakeHTTPResponse{status: 200, body: `{"data":[{"id":"duplicate"},{"id":"duplicate"}]}`}
			},
			want: CodeUpstreamInvalidResponse,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			prober, _, _ := newPipeProber(t, test.handler)
			configured := catalog.ProviderAuto
			if test.name == "invalid models" {
				configured = catalog.ProviderVLLM
			}
			_, err := prober.Probe(context.Background(), ProbeInput{
				BaseURL: testBaseURL, ConfiguredProvider: configured,
			})
			if code(t, err) != test.want {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

func TestMappingAndBoundsAreClosedAndStable(t *testing.T) {
	if got := boundedLatencyMillis(time.Unix(10, 0), time.Unix(9, 0)); got != 0 {
		t.Fatalf("negative latency = %d", got)
	}
	if got := boundedLatencyMillis(time.Unix(0, 0), time.Unix(60, 0)); got != MaxCompositeProbeDuration.Milliseconds() {
		t.Fatalf("bounded latency = %d", got)
	}
	if got := boundedCompositeDuration(MaxCompositeProbeDuration + time.Second); got != MaxCompositeProbeDuration {
		t.Fatalf("oversized composite deadline = %s", got)
	}
	if got := boundedCompositeDuration(0); got != MaxCompositeProbeDuration {
		t.Fatalf("zero composite deadline = %s", got)
	}
	if got := boundedCompositeDuration(time.Second); got != time.Second {
		t.Fatalf("valid composite deadline = %s", got)
	}
	if !validBorrowedBearer(nil) || validBorrowedBearer([]byte{'a', 0x7f}) || validBorrowedBearer([]byte{'a', '\n'}) {
		t.Fatal("bearer validation boundary failed")
	}

	upstreamMappings := map[upstreamhttp.ErrorCode]ErrorCode{
		upstreamhttp.CodeInvalidBaseURL:    CodeInvalidBackendURL,
		upstreamhttp.CodeInvalidOptions:    CodeValidationFailed,
		upstreamhttp.CodeInvalidRequest:    CodeValidationFailed,
		upstreamhttp.CodeDestinationDenied: CodeDestinationNotAllowed,
		upstreamhttp.CodeTLSFailed:         CodeUpstreamTLSError,
		upstreamhttp.CodeTimeout:           CodeUpstreamTimeout,
		upstreamhttp.CodeCanceled:          CodeProbeCanceled,
		upstreamhttp.CodeRedirectForbidden: CodeUpstreamRedirectForbidden,
		upstreamhttp.CodeResponseTooLarge:  CodeUpstreamInvalidResponse,
		upstreamhttp.CodeResolveFailed:     CodeUpstreamUnreachable,
	}
	keys := make([]string, 0, len(upstreamMappings))
	for input, want := range upstreamMappings {
		keys = append(keys, string(input))
		if got := code(t, mapUpstreamError(&upstreamhttp.Error{Code: input})); got != want {
			t.Fatalf("upstream mapping %s = %s, want %s", input, got, want)
		}
	}
	sort.Strings(keys)
	if len(keys) != 10 {
		t.Fatalf("mapping table has %d cases", len(keys))
	}
	if code(t, mapUpstreamError(errors.New("unsafe"))) != CodeUpstreamUnreachable {
		t.Fatal("unknown upstream error did not collapse")
	}

	providerMappings := map[provider.ErrorCode]ErrorCode{
		provider.CodeInvalidProvider:       CodeValidationFailed,
		provider.CodeDetectionInconclusive: CodeProviderDetectionInconclusive,
		provider.CodeProbeTimeout:          CodeUpstreamTimeout,
		provider.CodeProbeCanceled:         CodeProbeCanceled,
		provider.CodeProbeTLSFailed:        CodeUpstreamTLSError,
		provider.CodeDestinationDenied:     CodeDestinationNotAllowed,
		provider.CodeRedirectForbidden:     CodeUpstreamRedirectForbidden,
		provider.CodeResponseTooLarge:      CodeUpstreamInvalidResponse,
		provider.CodeInvalidResponse:       CodeUpstreamInvalidResponse,
		provider.CodeAuthenticationFailed:  CodeUpstreamInvalidResponse,
		provider.CodeOverloaded:            CodeUpstreamInvalidResponse,
		provider.CodeUnexpectedStatus:      CodeUpstreamInvalidResponse,
		provider.CodeProbeFailed:           CodeUpstreamUnreachable,
	}
	for input, want := range providerMappings {
		if got := code(t, mapProviderError(&provider.Error{Code: input})); got != want {
			t.Fatalf("provider mapping %s = %s, want %s", input, got, want)
		}
	}
	if code(t, mapProviderError(errors.New("unsafe"))) != CodeUpstreamUnreachable {
		t.Fatal("unknown provider error did not collapse")
	}
	if code(t, mapContextError(errors.New("unsafe"))) != CodeUpstreamUnreachable {
		t.Fatal("unknown context error did not collapse")
	}

	healthMappings := []struct {
		reason      provider.HealthReason
		lastFailure provider.ErrorCode
		want        ErrorCode
	}{
		{provider.ReasonTimeout, "", CodeUpstreamTimeout},
		{provider.ReasonTransportFailure, "", CodeUpstreamUnreachable},
		{provider.ReasonTransportFailure, provider.CodeProbeTimeout, CodeUpstreamTimeout},
		{provider.ReasonTransportFailure, provider.CodeProbeTLSFailed, CodeUpstreamTLSError},
		{provider.ReasonTransportFailure, provider.CodeDestinationDenied, CodeDestinationNotAllowed},
		{provider.ReasonTransportFailure, provider.CodeRedirectForbidden, CodeUpstreamRedirectForbidden},
		{provider.ReasonTransportFailure, provider.CodeProbeFailed, CodeUpstreamUnreachable},
		{provider.ReasonInvalidResponse, provider.CodeResponseTooLarge, CodeUpstreamInvalidResponse},
		{provider.ReasonLoading, "", CodeUpstreamInvalidResponse},
	}
	for _, mapping := range healthMappings {
		err := healthFailure(mapping.reason, mapping.lastFailure)
		if got := code(t, err); got != mapping.want {
			t.Fatalf("health mapping %s/%s = %s, want %s", mapping.reason, mapping.lastFailure, got, mapping.want)
		}
		if reason, ok := HealthReasonOf(err); !ok || string(reason) != string(mapping.reason) {
			t.Fatalf("health reason = %s/%t, want %s", reason, ok, mapping.reason)
		}
	}
}

func TestProviderEvidenceMappingUsesCatalogClosedEnums(t *testing.T) {
	observedAt := time.Date(2026, 8, 16, 12, 0, 0, 0, time.FixedZone("CST", 8*60*60))
	tests := []struct {
		name       string
		detection  provider.Detection
		wantSource catalog.ProviderEvidenceSource
		wantCode   catalog.ProviderEvidenceCode
	}{
		{
			name: "vllm",
			detection: provider.Detection{
				Matched: true, Provider: provider.KindVLLM, Confidence: provider.ConfidenceHigh,
				Source: provider.EvidenceVersionEndpoint, Code: provider.EvidenceVLLMVersionJSON,
				Summary: "vLLM version contract matched",
			},
			wantSource: catalog.EvidenceSourceVersion,
			wantCode:   catalog.EvidenceCodeVLLMVersion,
		},
		{
			name: "llama.cpp",
			detection: provider.Detection{
				Matched: true, Provider: provider.KindLlamaCPP, Confidence: provider.ConfidenceHigh,
				Source: provider.EvidencePropsEndpoint, Code: provider.EvidenceLlamaPropsJSON,
				Summary: "llama.cpp properties contract matched",
			},
			wantSource: catalog.EvidenceSourceProps,
			wantCode:   catalog.EvidenceCodeLlamaCPPProps,
		},
		{
			name: "generic",
			detection: provider.Detection{
				Matched: true, Provider: provider.KindGenericOpenAI, Confidence: provider.ConfidenceLow,
				Source: provider.EvidenceModelsEndpoint, Code: provider.EvidenceOpenAIModels,
				Summary: "OpenAI models contract matched",
			},
			wantSource: catalog.EvidenceSourceModels,
			wantCode:   catalog.EvidenceCodeGenericModels,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			evidence, ok := catalogEvidence(test.detection, observedAt)
			if !ok || len(evidence) != 1 {
				t.Fatalf("evidence = %+v/%t", evidence, ok)
			}
			if evidence[0].Provider != catalog.Provider(test.detection.Provider) ||
				evidence[0].Confidence != catalog.ProviderConfidence(test.detection.Confidence) ||
				evidence[0].Source != test.wantSource || evidence[0].Code != test.wantCode ||
				evidence[0].ObservedAt != observedAt.UTC() || evidence[0].ExpiresAt != nil ||
				evidence[0].Summary != test.detection.Summary {
				t.Fatalf("mapped evidence = %+v", evidence[0])
			}
		})
	}
	if evidence, ok := catalogEvidence(provider.Detection{}, observedAt); !ok || evidence != nil {
		t.Fatalf("empty evidence = %+v/%t", evidence, ok)
	}
	invalidSource := tests[0].detection
	invalidSource.Source = "invalid"
	if _, ok := catalogEvidence(invalidSource, observedAt); ok {
		t.Fatal("unknown evidence source was accepted")
	}
	invalidCode := tests[0].detection
	invalidCode.Code = "invalid"
	if _, ok := catalogEvidence(invalidCode, observedAt); ok {
		t.Fatal("unknown evidence code was accepted")
	}
}

func TestStableErrorsAreComparableAndNeverContainDynamicData(t *testing.T) {
	codes := []ErrorCode{
		CodeInvalidBackendURL,
		CodeValidationFailed,
		CodeProbeBusy,
		CodeDestinationNotAllowed,
		CodeProviderDetectionInconclusive,
		CodeUpstreamUnreachable,
		CodeUpstreamTLSError,
		CodeUpstreamRedirectForbidden,
		CodeUpstreamInvalidResponse,
		CodeUpstreamTimeout,
		CodeProbeCanceled,
		"unknown",
	}
	for _, value := range codes {
		err := newError(value)
		if err.Error() == "" || strings.Contains(err.Error(), "http://") {
			t.Fatalf("unsafe error for %s: %q", value, err)
		}
		if value != "unknown" && !errors.Is(err, &Error{code: value}) {
			t.Fatalf("error code %s is not comparable", value)
		}
	}
	if errors.Is(newError(CodeProbeBusy), errors.New("other")) {
		t.Fatal("classified error matched an unrelated error")
	}
	if _, ok := CodeOf(errors.New("unknown")); ok {
		t.Fatal("CodeOf classified an unrelated error")
	}
	if _, ok := HealthReasonOf(errors.New("unknown")); ok {
		t.Fatal("HealthReasonOf classified an unrelated error")
	}
	if reason, ok := HealthReasonOf(newHealthError(CodeUpstreamInvalidResponse, provider.HealthReason("unknown"))); !ok || reason != catalog.ReasonInvalidResponse {
		t.Fatalf("invalid provider health reason = %q/%t", reason, ok)
	}
	tooMany := make([]netip.Prefix, MaxAdditionalCIDRs+1)
	for index := range tooMany {
		tooMany[index] = netip.MustParsePrefix("10.0.0.0/8")
	}
	if _, err := NewProber(Options{AdditionalAllowedCIDRs: tooMany}); code(t, err) != CodeValidationFailed {
		t.Fatalf("too many CIDRs error = %v", err)
	}
}

func assertError(t *testing.T, err error, wantCode ErrorCode, wantReason provider.HealthReason) {
	t.Helper()
	if got := code(t, err); got != wantCode {
		t.Fatalf("error code = %q, want %q (error %v)", got, wantCode, err)
	}
	reason, ok := HealthReasonOf(err)
	if wantReason == "" {
		if ok {
			t.Fatalf("unexpected health reason %q", reason)
		}
		return
	}
	if !ok || string(reason) != string(wantReason) {
		t.Fatalf("health reason = %q/%t, want %q", reason, ok, wantReason)
	}
}

func code(t *testing.T, err error) ErrorCode {
	t.Helper()
	value, ok := CodeOf(err)
	if !ok {
		t.Fatalf("unclassified error %T: %v", err, err)
	}
	return value
}

func providerCode(t *testing.T, err error) provider.ErrorCode {
	t.Helper()
	value, ok := provider.CodeOf(err)
	if !ok {
		t.Fatalf("unclassified provider error %T: %v", err, err)
	}
	return value
}
