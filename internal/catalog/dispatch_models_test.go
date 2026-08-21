package catalog

import (
	"context"
	"errors"
	"testing"
	"time"

	healthstate "github.com/AkaseToshiyuki/TokenManager/internal/health"
)

func TestGetDispatchModelResolvesAuthorizedLiveTargetSnapshot(t *testing.T) {
	repository, _, clock, _ := newTestRepository(t)
	ctx := context.Background()
	firstBackend, firstModels := createBackendModels(t, repository, "dispatch-a", "http://localhost:8900", "upstream-a")
	secondBackend, secondModels := createBackendModels(t, repository, "dispatch-b", "http://localhost:8901", "upstream-b")
	degradeBackendForDispatch(t, repository, clock, secondBackend, 1)
	logical, err := repository.CreateLogicalModel(ctx, CreateLogicalModelInput{
		Name: "chat/dispatch", Enabled: true, Targets: []RouteTargetInput{
			{PhysicalModelID: secondModels[0].ID, Enabled: true, Weight: 200, MaxConcurrency: 4},
			{PhysicalModelID: firstModels[0].ID, Enabled: true, Weight: 100, MaxConcurrency: 2},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	snapshot, err := repository.GetDispatchModel(ctx, logical.Name, []string{logical.ID})
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.ID != logical.ID || snapshot.Name != logical.Name || snapshot.Revision != logical.Revision || len(snapshot.Targets) != 2 {
		t.Fatalf("dispatch snapshot = %+v", snapshot)
	}
	if snapshot.Targets[0].PhysicalModelID > snapshot.Targets[1].PhysicalModelID {
		t.Fatalf("dispatch targets are unstable: %+v", snapshot.Targets)
	}
	seen := map[string]DispatchTarget{}
	for _, target := range snapshot.Targets {
		seen[target.BackendID] = target
	}
	if seen[firstBackend.ID].BaseURL != firstBackend.BaseURL || seen[firstBackend.ID].UpstreamModelID != "upstream-a" ||
		seen[firstBackend.ID].BackendRevision != firstBackend.Revision || seen[firstBackend.ID].Weight != 100 ||
		seen[secondBackend.ID].BaseURL != secondBackend.BaseURL || seen[secondBackend.ID].Weight != 200 ||
		seen[secondBackend.ID].MaxConcurrency != 4 {
		t.Fatalf("dispatch target projection = %+v", snapshot.Targets)
	}

	for name, grants := range map[string][]string{
		"no grants":   nil,
		"wrong grant": {"000000000000000000000000000000ff"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := repository.GetDispatchModel(ctx, logical.Name, grants); !errors.Is(err, ErrLogicalModelNotFound) {
				t.Fatalf("error = %v, want not found", err)
			}
		})
	}
	if _, err := repository.GetDispatchModel(ctx, "../unsafe", []string{logical.ID}); !errors.Is(err, ErrLogicalModelNotFound) {
		t.Fatalf("unsafe model name error = %v", err)
	}

	if err := repository.Archive(ctx, firstBackend.ID, firstBackend.Revision); err != nil {
		t.Fatal(err)
	}
	degradeBackendForDispatch(t, repository, clock, secondBackend, healthstate.DefaultPolicy().HardFailureThreshold-1)
	if _, err := repository.GetDispatchModel(ctx, logical.Name, []string{logical.ID}); !errors.Is(err, ErrLogicalModelUnavailable) {
		t.Fatalf("no live target error = %v, want unavailable", err)
	}
}

func TestGetDispatchModelHidesDisabledAndArchivedLogicalModels(t *testing.T) {
	repository, _, _, _ := newTestRepository(t)
	_, models := createBackendModels(t, repository, "dispatch-state", "http://localhost:8902", "upstream")
	disabled, err := repository.CreateLogicalModel(context.Background(), CreateLogicalModelInput{
		Name: "chat/disabled", Enabled: false,
		Targets: []RouteTargetInput{{PhysicalModelID: models[0].ID, Enabled: true, Weight: 100, MaxConcurrency: 1}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repository.GetDispatchModel(context.Background(), disabled.Name, []string{disabled.ID}); !errors.Is(err, ErrLogicalModelNotFound) {
		t.Fatalf("disabled error = %v", err)
	}
	archived, err := repository.CreateLogicalModel(context.Background(), CreateLogicalModelInput{
		Name: "chat/archived", Enabled: true,
		Targets: []RouteTargetInput{{PhysicalModelID: models[0].ID, Enabled: true, Weight: 100, MaxConcurrency: 1}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := repository.ArchiveLogicalModel(context.Background(), archived.ID, archived.Revision); err != nil {
		t.Fatal(err)
	}
	if _, err := repository.GetDispatchModel(context.Background(), archived.Name, []string{archived.ID}); !errors.Is(err, ErrLogicalModelNotFound) {
		t.Fatalf("archived error = %v", err)
	}
}

func degradeBackendForDispatch(
	t *testing.T,
	repository *Repository,
	clock *testClock,
	backend Backend,
	failures int,
) {
	t.Helper()
	for range failures {
		attempt, err := repository.BeginHealthProbe(context.Background(), backend.ID, backend.Revision, healthstate.DefaultPolicy())
		if err != nil {
			t.Fatal(err)
		}
		clock.Advance(time.Millisecond)
		if _, err := repository.CompleteHealthProbe(context.Background(), attempt, HealthProbeObservation{
			Signal: ProbeHardFailure, LatencyMillis: 10, ReasonCode: ReasonTransportFailure,
		}); err != nil {
			t.Fatal(err)
		}
	}
}
