package catalog

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestReconcileModelsAppliesOnlyCompleteSuccessfulSnapshots(t *testing.T) {
	repository, _, clock, _ := newTestRepository(t)
	ctx := context.Background()
	backend := createTestBackend(t, repository, "models", "http://localhost:8002", NoCredential())
	firstObserved := clock.Now()
	if err := repository.ReconcileModels(ctx, backend.ID, backend.Revision, firstObserved, ModelDiscoveryResult{
		Complete: true,
		Models: []DiscoveredModel{
			{UpstreamModelID: "Model-A", OwnedBy: "team-a", MetadataJSON: `{"source":"models"}`},
			{UpstreamModelID: "model-a", OwnedBy: "team-b", MetadataJSON: `{}`},
			{UpstreamModelID: "model-b", MetadataJSON: `{}`},
		},
	}); err != nil {
		t.Fatal(err)
	}
	first, err := repository.ListModels(ctx, backend.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 3 {
		t.Fatalf("first snapshot model count = %d, want 3", len(first))
	}
	if first[0].UpstreamModelID != "Model-A" || first[1].UpstreamModelID != "model-a" {
		t.Fatalf("model ids lost case-sensitive identity: %+v", first)
	}
	for _, model := range first {
		if model.Availability != ModelAvailable || model.FirstSeenAt != firstObserved.UnixMilli() || model.LastSeenAt != firstObserved.UnixMilli() {
			t.Fatalf("new model state = %+v", model)
		}
	}

	clock.Advance(time.Minute)
	secondObserved := clock.Now()
	if err := repository.ReconcileModels(ctx, backend.ID, backend.Revision, secondObserved, ModelDiscoveryResult{
		Complete: true,
		Models: []DiscoveredModel{
			{UpstreamModelID: "Model-A", OwnedBy: "team-new", MetadataJSON: `{"refreshed":true}`},
			{UpstreamModelID: "model-c", MetadataJSON: `{}`},
		},
	}); err != nil {
		t.Fatal(err)
	}
	second, err := repository.ListModels(ctx, backend.ID)
	if err != nil {
		t.Fatal(err)
	}
	byID := modelsByUpstreamID(second)
	if len(byID) != 4 {
		t.Fatalf("second snapshot retained model count = %d, want 4", len(byID))
	}
	refreshed := byID["Model-A"]
	if refreshed.Availability != ModelAvailable || refreshed.FirstSeenAt != firstObserved.UnixMilli() || refreshed.LastSeenAt != secondObserved.UnixMilli() || refreshed.OwnedBy != "team-new" {
		t.Fatalf("refreshed model = %+v", refreshed)
	}
	for _, missingID := range []string{"model-a", "model-b"} {
		missing := byID[missingID]
		if missing.Availability != ModelUnavailable || missing.UnavailableSince == nil || *missing.UnavailableSince != secondObserved.UnixMilli() {
			t.Fatalf("missing model %s = %+v", missingID, missing)
		}
	}

	beforeFailure := append([]PhysicalModel(nil), second...)
	clock.Advance(time.Minute)
	err = repository.ReconcileModels(ctx, backend.ID, backend.Revision, clock.Now(), ModelDiscoveryResult{
		Complete: false,
		Models:   []DiscoveredModel{{UpstreamModelID: "partial", MetadataJSON: `{}`}},
	})
	if !errors.Is(err, ErrIncompleteModelSnapshot) {
		t.Fatalf("incomplete snapshot error = %v", err)
	}
	afterFailure, err := repository.ListModels(ctx, backend.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(afterFailure, beforeFailure) {
		t.Fatalf("incomplete snapshot changed models\nbefore: %+v\nafter:  %+v", beforeFailure, afterFailure)
	}

	err = repository.ReconcileModels(ctx, backend.ID, backend.Revision, clock.Now(), ModelDiscoveryResult{
		Complete: true,
		Models: []DiscoveredModel{
			{UpstreamModelID: "duplicate", MetadataJSON: `{}`},
			{UpstreamModelID: "duplicate", MetadataJSON: `{}`},
		},
	})
	if !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("duplicate snapshot error = %v, want invalid input", err)
	}
	afterInvalid, err := repository.ListModels(ctx, backend.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(afterInvalid, beforeFailure) {
		t.Fatal("invalid complete snapshot changed prior model availability")
	}
}

func TestReconcileModelsRejectsStaleBackendRevisionWithoutChanges(t *testing.T) {
	repository, _, clock, _ := newTestRepository(t)
	ctx := context.Background()
	backend := createTestBackend(t, repository, "stale-models", "http://localhost:8003", NoCredential())
	if err := repository.ReconcileModels(ctx, backend.ID, backend.Revision, clock.Now(), ModelDiscoveryResult{
		Complete: true,
		Models:   []DiscoveredModel{{UpstreamModelID: "stable", MetadataJSON: `{}`}},
	}); err != nil {
		t.Fatal(err)
	}
	before, err := repository.ListModels(ctx, backend.ID)
	if err != nil {
		t.Fatal(err)
	}
	updated, err := repository.Update(ctx, backend.ID, backend.Revision, UpdateBackendInput{
		Name:               "stale-models-renamed",
		BaseURL:            backend.BaseURL,
		ConfiguredProvider: backend.ConfiguredProvider,
		EffectiveProvider:  backend.EffectiveProvider,
		ProviderConfidence: backend.ProviderConfidence,
	})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Revision == backend.Revision {
		t.Fatal("Backend revision did not advance")
	}
	clock.Advance(time.Minute)
	err = repository.ReconcileModels(ctx, backend.ID, backend.Revision, clock.Now(), ModelDiscoveryResult{
		Complete: true,
		Models:   []DiscoveredModel{{UpstreamModelID: "stale-result", MetadataJSON: `{}`}},
	})
	if !errors.Is(err, ErrStaleProbeResult) {
		t.Fatalf("stale reconciliation error = %v", err)
	}
	after, err := repository.ListModels(ctx, backend.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(after, before) {
		t.Fatalf("stale reconciliation changed models\nbefore: %+v\nafter:  %+v", before, after)
	}
}

func modelsByUpstreamID(models []PhysicalModel) map[string]PhysicalModel {
	result := make(map[string]PhysicalModel, len(models))
	for _, model := range models {
		result[model.UpstreamModelID] = model
	}
	return result
}
