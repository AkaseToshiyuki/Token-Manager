package backendservice

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
)

func TestCoordinatorEnforcesProcessAndBackendCapacity(t *testing.T) {
	first := ProcessCoordinator()
	second := ProcessCoordinator()
	backendPermit, err := first.TryAcquireBackend("backend-a")
	if err != nil {
		t.Fatal(err)
	}
	if backendPermit.BackendID() != "backend-a" {
		t.Fatalf("permit Backend id = %q", backendPermit.BackendID())
	}
	if _, err := second.TryAcquireBackend("backend-a"); !errors.Is(err, ErrProbeBusy) {
		t.Fatalf("duplicate Backend permit error = %v, want busy", err)
	}
	backendPermit.Release()
	backendPermit.Release()
	reacquired, err := second.TryAcquireBackend("backend-a")
	if err != nil {
		t.Fatalf("reacquire Backend permit: %v", err)
	}
	reacquired.Release()

	permits := make([]*ProbePermit, 0, MaxConcurrentProbes)
	for range MaxConcurrentProbes {
		permit, err := first.TryAcquire()
		if err != nil {
			t.Fatalf("fill global capacity: %v", err)
		}
		permits = append(permits, permit)
	}
	if _, err := second.TryAcquireBackend("backend-after-global-full"); !errors.Is(err, ErrProbeBusy) {
		t.Fatalf("global overflow error = %v, want busy", err)
	}
	permits[0].Release()
	permit, err := second.TryAcquireBackend("backend-after-global-full")
	if err != nil {
		t.Fatalf("failed global acquisition leaked Backend reservation: %v", err)
	}
	permit.Release()
	for _, held := range permits[1:] {
		held.Release()
	}
	if _, err := (*Coordinator)(nil).TryAcquire(); code(t, err) != CodeValidationFailed {
		t.Fatalf("nil coordinator error = %v", err)
	}
	if _, err := first.TryAcquireBackend(" backend "); code(t, err) != CodeValidationFailed {
		t.Fatalf("invalid Backend id error = %v", err)
	}
}

func TestProbeWithPermitRequiresMatchingSingleUseBackendCapability(t *testing.T) {
	coordinator := ProcessCoordinator()
	prober, _, _ := newPipeProber(t, func(request *http.Request) fakeHTTPResponse {
		if request.URL.Path == "/health" {
			return fakeHTTPResponse{status: http.StatusOK}
		}
		return fakeHTTPResponse{status: http.StatusOK, body: `{"data":[{"id":"model"}]}`}
	})
	permit, err := coordinator.TryAcquireBackend("backend-bound")
	if err != nil {
		t.Fatal(err)
	}
	defer permit.Release()
	input := ProbeInput{BaseURL: testBaseURL, ConfiguredProvider: catalog.ProviderVLLM}
	if _, err := prober.ProbeWithPermit(context.Background(), permit, "wrong-backend", input); code(t, err) != CodeValidationFailed {
		t.Fatalf("wrong Backend permit error = %v", err)
	}
	if _, err := prober.ProbeWithPermit(context.Background(), permit, "backend-bound", input); err != nil {
		t.Fatal(err)
	}
	if _, err := coordinator.TryAcquireBackend("backend-bound"); !errors.Is(err, ErrProbeBusy) {
		t.Fatalf("ProbeWithPermit released caller permit: %v", err)
	}
	if _, err := prober.ProbeWithPermit(context.Background(), permit, "backend-bound", input); code(t, err) != CodeValidationFailed {
		t.Fatalf("reused permit error = %v", err)
	}
	permit.Release()
	if _, err := prober.ProbeWithPermit(context.Background(), permit, "backend-bound", input); code(t, err) != CodeValidationFailed {
		t.Fatalf("released permit error = %v", err)
	}

	anonymous, err := coordinator.TryAcquire()
	if err != nil {
		t.Fatal(err)
	}
	defer anonymous.Release()
	if _, err := prober.ProbeWithPermit(context.Background(), anonymous, "backend-bound", input); code(t, err) != CodeValidationFailed {
		t.Fatalf("anonymous permit error = %v", err)
	}
}
