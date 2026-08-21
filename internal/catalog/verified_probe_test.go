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

func TestCreateFromVerifiedProbePersistsOneAtomicSnapshot(t *testing.T) {
	var mutations []Mutation
	repository, database, clock, _ := newTestRepository(t, WithMutationHook(MutationHookFunc(
		func(_ context.Context, _ *sql.Tx, mutation Mutation) error {
			mutations = append(mutations, mutation)
			return nil
		},
	)))
	secret := []byte("atomic-create-secret")
	backend, err := repository.CreateFromVerifiedProbe(context.Background(), CreateVerifiedBackendInput{
		Name:               "atomic-create",
		BaseURL:            "http://localhost:8000",
		ConfiguredProvider: ProviderAuto,
		Credential:         BearerCredential(secret),
		Probe: verifiedSnapshot(clock.Now(), []DiscoveredModel{
			{UpstreamModelID: "model-a", OwnedBy: "team", MetadataJSON: `{"source":"probe"}`},
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !backend.Enabled || backend.EffectiveProvider != ProviderVLLM || backend.ProviderConfidence != ConfidenceHigh {
		t.Fatalf("created Backend = %+v", backend)
	}
	models, err := repository.ListModels(context.Background(), backend.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 1 || models[0].UpstreamModelID != "model-a" || models[0].LastSeenAt != clock.Now().UnixMilli() {
		t.Fatalf("created models = %+v", models)
	}
	assertHealthState(t, database, backend.ID, HealthHealthy, CircuitClosed, 1)
	assertLastHealthEvent(t, database, backend.ID,
		HealthUnknown, HealthHealthy, CircuitClosed, CircuitClosed, "probe_ok")
	var watermark int64
	if err := database.DB().QueryRow(`
SELECT last_discovery_at FROM backend_health WHERE backend_id = ?`, backend.ID).Scan(&watermark); err != nil {
		t.Fatal(err)
	}
	if watermark != clock.Now().UnixMilli() {
		t.Fatalf("discovery watermark = %d, want %d", watermark, clock.Now().UnixMilli())
	}
	if len(mutations) != 1 || mutations[0].Kind != MutationCreateVerified || mutations[0].Revision != 1 {
		t.Fatalf("mutations = %+v", mutations)
	}
}

func TestVerifiedProbeHookFailureRollsBackEveryUpdateTable(t *testing.T) {
	repository, database, clock, _ := newTestRepository(t)
	ctx := context.Background()
	backend := createTestBackend(t, repository, "before", "http://localhost:8000", BearerCredential([]byte("before-secret")))
	clock.Advance(time.Second)
	if err := repository.ReconcileModels(ctx, backend.ID, backend.Revision, clock.Now(), ModelDiscoveryResult{
		Complete: true,
		Models:   []DiscoveredModel{{UpstreamModelID: "before-model", MetadataJSON: `{}`}},
	}); err != nil {
		t.Fatal(err)
	}
	beforeBackend, err := repository.Get(ctx, backend.ID)
	if err != nil {
		t.Fatal(err)
	}
	beforeModels, err := repository.ListModels(ctx, backend.ID)
	if err != nil {
		t.Fatal(err)
	}
	beforeEnvelope := readCredentialEnvelope(t, database, backend.ID)
	beforeHealth := readHealthRow(t, database.DB(), backend.ID)
	beforeEvents := healthEventCount(t, database.DB(), backend.ID)

	hookFailure := errors.New("audit failed")
	failing, err := NewRepository(
		database.DB(),
		bytes.Repeat([]byte{0x7a}, masterKeyBytes),
		WithClock(clock.Now),
		WithMutationHook(MutationHookFunc(func(context.Context, *sql.Tx, Mutation) error {
			return hookFailure
		})),
	)
	if err != nil {
		t.Fatal(err)
	}
	clock.Advance(time.Second)
	_, err = failing.UpdateFromVerifiedProbe(ctx, backend.ID, beforeBackend.Revision, UpdateVerifiedBackendInput{
		Name:               "after",
		BaseURL:            "http://localhost:8001",
		ConfiguredProvider: ProviderLlamaCPP,
		Credential:         ReplaceCredential([]byte("after-secret")),
		Probe: VerifiedProbeSnapshot{
			ObservedAt:         clock.Now(),
			EffectiveProvider:  ProviderLlamaCPP,
			ProviderConfidence: ConfidenceHigh,
			HealthState:        HealthDegraded,
			LatencyMillis:      25,
			ReasonCode:         ReasonOverloaded,
			Models: ModelDiscoveryResult{Complete: true, Models: []DiscoveredModel{
				{UpstreamModelID: "after-model", MetadataJSON: `{}`},
			}},
		},
	})
	if !errors.Is(err, hookFailure) {
		t.Fatalf("verified update error = %v, want hook failure", err)
	}

	afterBackend, err := repository.Get(ctx, backend.ID)
	if err != nil {
		t.Fatal(err)
	}
	afterModels, err := repository.ListModels(ctx, backend.ID)
	if err != nil {
		t.Fatal(err)
	}
	afterEnvelope := readCredentialEnvelope(t, database, backend.ID)
	afterHealth := readHealthRow(t, database.DB(), backend.ID)
	afterEvents := healthEventCount(t, database.DB(), backend.ID)
	if !reflect.DeepEqual(afterBackend, beforeBackend) {
		t.Fatalf("Backend changed after rollback\nbefore: %+v\nafter:  %+v", beforeBackend, afterBackend)
	}
	if !reflect.DeepEqual(afterModels, beforeModels) {
		t.Fatalf("models changed after rollback\nbefore: %+v\nafter:  %+v", beforeModels, afterModels)
	}
	if !reflect.DeepEqual(afterEnvelope, beforeEnvelope) {
		t.Fatal("credential envelope changed after rollback")
	}
	if afterHealth != beforeHealth {
		t.Fatalf("health changed after rollback\nbefore: %+v\nafter:  %+v", beforeHealth, afterHealth)
	}
	if afterEvents != beforeEvents {
		t.Fatalf("health event count changed after rollback: before=%d after=%d", beforeEvents, afterEvents)
	}
}

func TestVerifiedProbeCreateHookFailureLeavesNoPartialRows(t *testing.T) {
	hookFailure := errors.New("audit failed")
	repository, database, clock, _ := newTestRepository(t, WithMutationHook(MutationHookFunc(
		func(context.Context, *sql.Tx, Mutation) error { return hookFailure },
	)))
	_, err := repository.CreateFromVerifiedProbe(context.Background(), CreateVerifiedBackendInput{
		Name: "rollback-create", BaseURL: "http://localhost:8000",
		ConfiguredProvider: ProviderAuto,
		Credential:         BearerCredential([]byte("rollback-secret")),
		Probe: verifiedSnapshot(clock.Now(), []DiscoveredModel{
			{UpstreamModelID: "rollback-model", MetadataJSON: `{}`},
		}),
	})
	if !errors.Is(err, hookFailure) {
		t.Fatalf("verified Create error = %v, want hook failure", err)
	}
	for _, table := range []string{
		"backends", "backend_credentials", "backend_health", "physical_models", "backend_health_events",
	} {
		var count int
		if err := database.DB().QueryRow("SELECT COUNT(*) FROM " + table).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Fatalf("%s has %d partial rows", table, count)
		}
	}
}

type persistedHealthRow struct {
	health          HealthState
	circuit         CircuitState
	failures        int
	successes       int
	lastProbe       sql.NullInt64
	lastSuccess     sql.NullInt64
	latency         sql.NullInt64
	reason          string
	circuitOpenTill sql.NullInt64
	revision        int64
	stateVersion    int64
	updatedAt       int64
	watermark       sql.NullInt64
}

func readHealthRow(t *testing.T, database *sql.DB, backendID string) persistedHealthRow {
	t.Helper()
	var row persistedHealthRow
	if err := database.QueryRow(`
SELECT health_state, circuit_state, consecutive_failures, consecutive_successes,
       last_probe_at, last_success_at, last_latency_ms, last_reason_code,
       circuit_open_until, backend_revision, state_version, updated_at, last_discovery_at
FROM backend_health WHERE backend_id = ?`, backendID).Scan(
		&row.health, &row.circuit, &row.failures, &row.successes,
		&row.lastProbe, &row.lastSuccess, &row.latency, &row.reason,
		&row.circuitOpenTill, &row.revision, &row.stateVersion, &row.updatedAt, &row.watermark,
	); err != nil {
		t.Fatal(err)
	}
	return row
}

func healthEventCount(t *testing.T, database *sql.DB, backendID string) int {
	t.Helper()
	var count int
	if err := database.QueryRow(`
SELECT COUNT(*) FROM backend_health_events WHERE backend_id = ?`, backendID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestVerifiedProbeValidationRejectsStaleAndUnsafeSnapshotsBeforeMutation(t *testing.T) {
	repository, _, clock, _ := newTestRepository(t)
	ctx := context.Background()
	backend := createTestBackend(t, repository, "validation", "http://localhost:8000", NoCredential())
	invalid := []VerifiedProbeSnapshot{
		{},
		{
			ObservedAt: clock.Now(), EffectiveProvider: ProviderVLLM,
			ProviderConfidence: ConfidenceHigh, HealthState: HealthUnhealthy,
			ReasonCode: "probe_failed", Models: ModelDiscoveryResult{Complete: true},
		},
		{
			ObservedAt: clock.Now(), EffectiveProvider: ProviderVLLM,
			ProviderConfidence: ConfidenceHigh, HealthState: HealthHealthy,
			ReasonCode: "contains-secret-value!", Models: ModelDiscoveryResult{Complete: true},
		},
		{
			ObservedAt: clock.Now(), EffectiveProvider: ProviderVLLM,
			ProviderConfidence: ConfidenceHigh, HealthState: HealthHealthy,
			ReasonCode: "probe_ok", Models: ModelDiscoveryResult{Complete: false},
		},
	}
	for index, snapshot := range invalid {
		_, err := repository.UpdateFromVerifiedProbe(ctx, backend.ID, backend.Revision, UpdateVerifiedBackendInput{
			Name: backend.Name, BaseURL: backend.BaseURL,
			ConfiguredProvider: backend.ConfiguredProvider,
			Credential:         PreserveCredential(), Probe: snapshot,
		})
		if err == nil {
			t.Fatalf("invalid snapshot %d unexpectedly succeeded", index)
		}
	}
	current, err := repository.Get(ctx, backend.ID)
	if err != nil {
		t.Fatal(err)
	}
	if current.Revision != backend.Revision {
		t.Fatalf("invalid snapshot advanced revision to %d", current.Revision)
	}

	clock.Advance(time.Second)
	first, err := repository.UpdateFromVerifiedProbe(ctx, backend.ID, backend.Revision, UpdateVerifiedBackendInput{
		Name: "validation-renamed", BaseURL: backend.BaseURL,
		ConfiguredProvider: backend.ConfiguredProvider,
		Credential:         PreserveCredential(), Probe: verifiedSnapshot(clock.Now(), nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = repository.UpdateFromVerifiedProbe(ctx, backend.ID, first.Revision, UpdateVerifiedBackendInput{
		Name: "validation-renamed-again", BaseURL: first.BaseURL,
		ConfiguredProvider: first.ConfiguredProvider,
		Credential:         PreserveCredential(), Probe: verifiedSnapshot(clock.Now(), nil),
	})
	if !errors.Is(err, ErrStaleProbeResult) {
		t.Fatalf("equal observedAt update error = %v, want stale probe", err)
	}
}

func TestVerifiedProbeNewOriginAllowsEqualDurableMillisecond(t *testing.T) {
	repository, _, clock, _ := newTestRepository(t)
	ctx := context.Background()
	backend := createTestBackend(t, repository, "new-origin", "http://localhost:8000", NoCredential())
	if err := repository.ReconcileModels(ctx, backend.ID, backend.Revision, clock.Now(), ModelDiscoveryResult{
		Complete: true,
		Models:   []DiscoveredModel{{UpstreamModelID: "old-origin", MetadataJSON: `{}`}},
	}); err != nil {
		t.Fatal(err)
	}
	updated, err := repository.UpdateFromVerifiedProbe(ctx, backend.ID, backend.Revision, UpdateVerifiedBackendInput{
		Name:               backend.Name,
		BaseURL:            "http://localhost:8001",
		ConfiguredProvider: backend.ConfiguredProvider,
		Credential:         PreserveCredential(),
		Probe: verifiedSnapshot(clock.Now(), []DiscoveredModel{
			{UpstreamModelID: "new-origin", MetadataJSON: `{}`},
		}),
	})
	if err != nil {
		t.Fatalf("equal-millisecond new-origin snapshot: %v", err)
	}
	if updated.Revision != backend.Revision+1 || updated.BaseURL != "http://localhost:8001" {
		t.Fatalf("updated Backend = %+v", updated)
	}
	models, err := repository.ListModels(ctx, backend.ID)
	if err != nil {
		t.Fatal(err)
	}
	byID := modelsByUpstreamID(models)
	if byID["new-origin"].Availability != ModelAvailable || byID["old-origin"].Availability != ModelUnavailable {
		t.Fatalf("new-origin models = %+v", models)
	}
}

func TestVerifiedProbeHealthInitializesStreaksAndSuccessTime(t *testing.T) {
	repository, database, clock, _ := newTestRepository(t)
	ctx := context.Background()
	degraded := verifiedSnapshot(clock.Now(), nil)
	degraded.HealthState = HealthDegraded
	degraded.ReasonCode = "overloaded"
	backend, err := repository.CreateFromVerifiedProbe(ctx, CreateVerifiedBackendInput{
		Name: "degraded", BaseURL: "http://localhost:8000",
		ConfiguredProvider: ProviderAuto, Credential: NoCredential(), Probe: degraded,
	})
	if err != nil {
		t.Fatal(err)
	}
	row := readHealthRow(t, database.DB(), backend.ID)
	if row.failures != 0 || row.successes != 0 || row.lastSuccess.Valid {
		t.Fatalf("initial degraded health = %+v, want zero streaks and no success time", row)
	}

	clock.Advance(time.Second)
	healthy := verifiedSnapshot(clock.Now(), nil)
	if _, err := repository.UpdateFromVerifiedProbe(ctx, backend.ID, backend.Revision, UpdateVerifiedBackendInput{
		Name: "degraded-probed", BaseURL: backend.BaseURL,
		ConfiguredProvider: backend.ConfiguredProvider,
		Credential:         PreserveCredential(), Probe: healthy,
	}); err != nil {
		t.Fatal(err)
	}
	row = readHealthRow(t, database.DB(), backend.ID)
	if row.failures != 0 || row.successes != 0 || !row.lastSuccess.Valid || row.lastSuccess.Int64 != clock.Now().UnixMilli() {
		t.Fatalf("verified healthy health = %+v, want zero streaks and current success time", row)
	}
}
