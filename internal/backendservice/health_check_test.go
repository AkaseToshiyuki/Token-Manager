package backendservice

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
)

func TestCheckHealthWithPermitReturnsBoundedProviderSignals(t *testing.T) {
	tests := []struct {
		name       string
		status     int
		wantSignal catalog.HealthProbeSignal
		wantReason catalog.HealthReasonCode
	}{
		{name: "success", status: http.StatusNoContent, wantSignal: catalog.ProbeSuccess, wantReason: catalog.ReasonProbeOK},
		{name: "overload", status: http.StatusTooManyRequests, wantSignal: catalog.ProbeSoftOverload, wantReason: catalog.ReasonOverloaded},
		{name: "server failure", status: http.StatusServiceUnavailable, wantSignal: catalog.ProbeHardFailure, wantReason: catalog.ReasonUpstreamServerError},
		{name: "authentication", status: http.StatusUnauthorized, wantSignal: catalog.ProbeHardFailure, wantReason: catalog.ReasonAuthenticationFailed},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			prober, upstream, _ := newPipeProber(t, func(request *http.Request) fakeHTTPResponse {
				if request.URL.Path != "/health" {
					t.Fatalf("health-only check requested %q", request.URL.Path)
				}
				return fakeHTTPResponse{status: test.status}
			})
			start := time.Unix(100, 0)
			calls := 0
			prober.now = func() time.Time {
				calls++
				return start.Add(time.Duration(calls-1) * 7 * time.Millisecond)
			}
			backendID := "health-check-" + test.name
			permit, err := prober.coordinator.TryAcquireBackend(backendID)
			if err != nil {
				t.Fatal(err)
			}
			defer permit.Release()
			observation, err := prober.CheckHealthWithPermit(context.Background(), permit, backendID, HealthCheckInput{
				BaseURL: testBaseURL, EffectiveProvider: catalog.ProviderVLLM, BearerToken: []byte("health-secret"),
			})
			if err != nil {
				t.Fatal(err)
			}
			if observation.Signal != test.wantSignal || observation.ReasonCode != test.wantReason || observation.LatencyMillis != 7 {
				t.Fatalf("observation = %+v", observation)
			}
			requests, _ := upstream.snapshot()
			if len(requests) != 1 || requests[0].authorization != "Bearer health-secret" {
				t.Fatalf("health requests = %+v", requests)
			}
		})
	}
}

func TestCheckHealthWithPermitClassifiesSetupDenialAsHardFailure(t *testing.T) {
	resolver := &fakeResolver{addresses: []netip.Addr{netip.MustParseAddr("169.254.169.254")}}
	prober, err := NewProber(Options{
		Resolver: resolver,
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			t.Fatal("denied destination reached dialer")
			return nil, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	permit, err := prober.coordinator.TryAcquireBackend("denied-health")
	if err != nil {
		t.Fatal(err)
	}
	defer permit.Release()
	observation, err := prober.CheckHealthWithPermit(context.Background(), permit, "denied-health", HealthCheckInput{
		BaseURL: testBaseURL, EffectiveProvider: catalog.ProviderVLLM,
	})
	if err != nil {
		t.Fatal(err)
	}
	if observation.Signal != catalog.ProbeHardFailure || observation.ReasonCode != catalog.ReasonTransportFailure {
		t.Fatalf("setup denial observation = %+v", observation)
	}
}

func TestCheckHealthWithPermitCancellationReturnsNoObservation(t *testing.T) {
	started := make(chan struct{}, 1)
	exited := make(chan struct{})
	prober, _, _ := newPipeProber(t, func(request *http.Request) fakeHTTPResponse {
		defer close(exited)
		started <- struct{}{}
		<-request.Context().Done()
		return fakeHTTPResponse{status: http.StatusServiceUnavailable}
	})
	permit, err := prober.coordinator.TryAcquireBackend("canceled-health")
	if err != nil {
		t.Fatal(err)
	}
	defer permit.Release()
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan struct {
		observation catalog.HealthProbeObservation
		err         error
	}, 1)
	go func() {
		observation, err := prober.CheckHealthWithPermit(ctx, permit, "canceled-health", HealthCheckInput{
			BaseURL: testBaseURL, EffectiveProvider: catalog.ProviderVLLM,
		})
		result <- struct {
			observation catalog.HealthProbeObservation
			err         error
		}{observation: observation, err: err}
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("health check did not start")
	}
	cancel()
	select {
	case output := <-result:
		if code(t, output.err) != CodeProbeCanceled || output.observation != (catalog.HealthProbeObservation{}) {
			t.Fatalf("canceled health output = %+v / %v", output.observation, output.err)
		}
	case <-time.After(time.Second):
		t.Fatal("health cancellation did not return")
	}
	select {
	case <-exited:
	case <-time.After(time.Second):
		t.Fatal("canceled fake upstream worker did not exit")
	}
}
