package catalog

import (
	"bytes"
	"context"
	"database/sql"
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

func TestReconcileModelsRejectsOlderOrEqualDiscoveryWatermark(t *testing.T) {
	repository, database, clock, _ := newTestRepository(t)
	ctx := context.Background()
	backend := createTestBackend(t, repository, "watermark", "http://localhost:8004", NoCredential())
	observed := clock.Now()
	if err := repository.ReconcileModels(ctx, backend.ID, backend.Revision, observed, ModelDiscoveryResult{
		Complete: true,
		Models:   []DiscoveredModel{{UpstreamModelID: "stable", MetadataJSON: `{}`}},
	}); err != nil {
		t.Fatal(err)
	}
	before, err := repository.ListModels(ctx, backend.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, staleTime := range []time.Time{observed, observed.Add(-time.Millisecond)} {
		err := repository.ReconcileModels(ctx, backend.ID, backend.Revision, staleTime, ModelDiscoveryResult{
			Complete: true,
			Models:   []DiscoveredModel{{UpstreamModelID: "must-not-appear", MetadataJSON: `{}`}},
		})
		if !errors.Is(err, ErrStaleProbeResult) {
			t.Fatalf("snapshot at %s error = %v, want stale", staleTime, err)
		}
	}
	after, err := repository.ListModels(ctx, backend.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(after, before) {
		t.Fatalf("stale snapshot changed models\nbefore: %+v\nafter:  %+v", before, after)
	}
	var watermark int64
	if err := database.DB().QueryRow(`
SELECT last_discovery_at FROM backend_health WHERE backend_id = ?`, backend.ID).Scan(&watermark); err != nil {
		t.Fatal(err)
	}
	if watermark != observed.UnixMilli() || after[0].LastSeenAt != observed.UnixMilli() {
		t.Fatalf("watermark/last_seen moved: watermark=%d model=%+v", watermark, after[0])
	}
}

func TestReconcileModelsAuditHookSharesTransactionAndRollsBack(t *testing.T) {
	repository, database, clock, _ := newTestRepository(t)
	ctx := context.Background()
	backend := createTestBackend(t, repository, "model-audit", "http://localhost:8005", NoCredential())
	if err := repository.ReconcileModels(ctx, backend.ID, backend.Revision, clock.Now(), ModelDiscoveryResult{
		Complete: true,
		Models:   []DiscoveredModel{{UpstreamModelID: "before", MetadataJSON: `{}`}},
	}); err != nil {
		t.Fatal(err)
	}
	before, err := repository.ListModels(ctx, backend.ID)
	if err != nil {
		t.Fatal(err)
	}
	var beforeWatermark int64
	if err := database.DB().QueryRow(`
SELECT last_discovery_at FROM backend_health WHERE backend_id = ?`, backend.ID).Scan(&beforeWatermark); err != nil {
		t.Fatal(err)
	}

	hookFailure := errors.New("model audit failed")
	var captured Mutation
	failing, err := NewRepository(
		database.DB(),
		bytes.Repeat([]byte{0x7a}, masterKeyBytes),
		WithClock(clock.Now),
		WithMutationHook(MutationHookFunc(func(_ context.Context, _ *sql.Tx, mutation Mutation) error {
			captured = mutation
			return hookFailure
		})),
	)
	if err != nil {
		t.Fatal(err)
	}
	clock.Advance(time.Minute)
	err = failing.ReconcileModels(ctx, backend.ID, backend.Revision, clock.Now(), ModelDiscoveryResult{
		Complete: true,
		Models:   []DiscoveredModel{{UpstreamModelID: "after", MetadataJSON: `{}`}},
	})
	if !errors.Is(err, hookFailure) {
		t.Fatalf("ReconcileModels error = %v, want hook failure", err)
	}
	if captured.Kind != MutationReconcileModels || captured.BackendID != backend.ID ||
		captured.Revision != backend.Revision || !reflect.DeepEqual(captured.ChangedFields, []string{"models"}) {
		t.Fatalf("captured mutation = %+v", captured)
	}
	after, err := repository.ListModels(ctx, backend.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(after, before) {
		t.Fatalf("hook failure changed models\nbefore: %+v\nafter:  %+v", before, after)
	}
	var afterWatermark int64
	if err := database.DB().QueryRow(`
SELECT last_discovery_at FROM backend_health WHERE backend_id = ?`, backend.ID).Scan(&afterWatermark); err != nil {
		t.Fatal(err)
	}
	if afterWatermark != beforeWatermark {
		t.Fatalf("hook failure advanced watermark: before=%d after=%d", beforeWatermark, afterWatermark)
	}
}

func modelsByUpstreamID(models []PhysicalModel) map[string]PhysicalModel {
	result := make(map[string]PhysicalModel, len(models))
	for _, model := range models {
		result[model.UpstreamModelID] = model
	}
	return result
}
