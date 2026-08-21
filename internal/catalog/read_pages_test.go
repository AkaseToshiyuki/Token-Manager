package catalog

import (
	"context"
	"testing"
	"time"

	healthstate "github.com/AkaseToshiyuki/TokenManager/internal/health"
)

func TestModelAndHealthEventPagesAreBoundedAndStable(t *testing.T) {
	repository, _, clock, _ := newTestRepository(t)
	ctx := context.Background()
	backend, err := repository.CreateFromVerifiedProbe(ctx, CreateVerifiedBackendInput{
		Name: "paged", BaseURL: "http://localhost:8500", ConfiguredProvider: ProviderAuto,
		Credential: NoCredential(),
		Probe: verifiedSnapshot(clock.Now().Add(-time.Millisecond), []DiscoveredModel{
			{UpstreamModelID: "model-c", MetadataJSON: "{}"},
			{UpstreamModelID: "model-a", MetadataJSON: "{}"},
			{UpstreamModelID: "model-b", MetadataJSON: "{}"},
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	first, err := repository.ListModelsPage(ctx, backend.ID, 2, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Items) != 2 || first.Items[0].UpstreamModelID != "model-a" ||
		first.Items[1].UpstreamModelID != "model-b" || first.NextCursor == nil {
		t.Fatalf("first model page = %+v", first)
	}
	second, err := repository.ListModelsPage(ctx, backend.ID, 2, first.NextCursor)
	if err != nil {
		t.Fatal(err)
	}
	if len(second.Items) != 1 || second.Items[0].UpstreamModelID != "model-c" || second.NextCursor != nil {
		t.Fatalf("second model page = %+v", second)
	}
	summary, err := repository.GetModelSummary(ctx, backend.ID)
	if err != nil {
		t.Fatal(err)
	}
	if summary.Available != 3 || summary.Unavailable != 0 {
		t.Fatalf("model summary = %+v", summary)
	}

	policy := healthstate.DefaultPolicy()
	for range policy.HardFailureThreshold {
		attempt, err := repository.BeginHealthProbe(ctx, backend.ID, backend.Revision, policy)
		if err != nil {
			t.Fatal(err)
		}
		clock.Advance(time.Second)
		if _, err := repository.CompleteHealthProbe(ctx, attempt, HealthProbeObservation{
			Signal: ProbeHardFailure, LatencyMillis: 1, ReasonCode: ReasonTransportFailure,
		}); err != nil {
			t.Fatal(err)
		}
	}
	events, err := repository.ListHealthEvents(ctx, backend.ID, 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(events.Items) != 1 || events.Items[0].CircuitState != CircuitOpen || events.NextBeforeID == nil {
		t.Fatalf("first health event page = %+v", events)
	}
	older, err := repository.ListHealthEvents(ctx, backend.ID, 2, *events.NextBeforeID)
	if err != nil {
		t.Fatal(err)
	}
	if len(older.Items) != 2 || older.Items[0].ID >= events.Items[0].ID || older.NextBeforeID != nil {
		t.Fatalf("older health event page = %+v", older)
	}
	if _, err := repository.ListModelsPage(ctx, backend.ID, 201, nil); err == nil {
		t.Fatal("oversized model page was accepted")
	}
	if _, err := repository.ListHealthEvents(ctx, backend.ID, 0, 0); err == nil {
		t.Fatal("empty health event page was accepted")
	}
}
