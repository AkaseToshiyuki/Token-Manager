package catalog

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	healthstate "github.com/AkaseToshiyuki/TokenManager/internal/health"
)

func TestHealthProbeCompletionAdvancesStateVersionAndRejectsCopiedAttempt(t *testing.T) {
	repository, database, clock, _ := newTestRepository(t)
	ctx := context.Background()
	backend := createTestBackend(t, repository, "health-cas", "http://localhost:8400", NoCredential())
	before, err := repository.GetBackendHealth(ctx, backend.ID)
	if err != nil {
		t.Fatal(err)
	}
	beforeEvents := healthEventCount(t, database.DB(), backend.ID)

	attempt, err := repository.BeginHealthProbe(ctx, backend.ID, backend.Revision, healthstate.DefaultPolicy())
	if err != nil {
		t.Fatal(err)
	}
	if attempt.BackendID() != backend.ID || attempt.BackendRevision() != backend.Revision {
		t.Fatalf("attempt identity = %q/%d", attempt.BackendID(), attempt.BackendRevision())
	}
	clock.Advance(1250*time.Millisecond + 999*time.Microsecond)
	after, err := repository.CompleteHealthProbe(ctx, attempt, HealthProbeObservation{
		Signal: ProbeSuccess, LatencyMillis: 17, ReasonCode: ReasonProbeOK,
	})
	if err != nil {
		t.Fatal(err)
	}
	if after.StateVersion != before.StateVersion+1 || after.Health != HealthHealthy || after.Circuit != CircuitClosed {
		t.Fatalf("completed health = %+v, before = %+v", after, before)
	}
	wantObserved := clock.Now().UTC().Truncate(time.Millisecond).UnixMilli()
	if after.LastProbeAt == nil || *after.LastProbeAt != wantObserved ||
		after.LastSuccessAt == nil || *after.LastSuccessAt != wantObserved ||
		after.LastLatencyMillis == nil || *after.LastLatencyMillis != 17 {
		t.Fatalf("completed observation = %+v, want time %d and latency 17", after, wantObserved)
	}
	if got := healthEventCount(t, database.DB(), backend.ID); got != beforeEvents {
		t.Fatalf("unchanged healthy completion appended event: before=%d after=%d", beforeEvents, got)
	}
	if _, err := repository.CompleteHealthProbe(ctx, attempt, HealthProbeObservation{
		Signal: ProbeSuccess, LatencyMillis: 18, ReasonCode: ReasonProbeOK,
	}); !errors.Is(err, ErrStaleProbeResult) {
		t.Fatalf("copied attempt completion error = %v, want stale result", err)
	}
}

func TestConcurrentClosedProbeAttemptsUseStateVersionCAS(t *testing.T) {
	repository, _, clock, _ := newTestRepository(t)
	ctx := context.Background()
	backend := createTestBackend(t, repository, "health-race", "http://localhost:8401", NoCredential())
	first, err := repository.BeginHealthProbe(ctx, backend.ID, backend.Revision, healthstate.DefaultPolicy())
	if err != nil {
		t.Fatal(err)
	}
	second, err := repository.BeginHealthProbe(ctx, backend.ID, backend.Revision, healthstate.DefaultPolicy())
	if err != nil {
		t.Fatal(err)
	}
	clock.Advance(time.Second)
	if _, err := repository.CompleteHealthProbe(ctx, first, HealthProbeObservation{
		Signal: ProbeHardFailure, LatencyMillis: 9, ReasonCode: ReasonTransportFailure,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := repository.CompleteHealthProbe(ctx, second, HealthProbeObservation{
		Signal: ProbeSuccess, LatencyMillis: 10, ReasonCode: ReasonProbeOK,
	}); !errors.Is(err, ErrStaleProbeResult) {
		t.Fatalf("losing completion error = %v, want stale result", err)
	}
	health, err := repository.GetBackendHealth(ctx, backend.ID)
	if err != nil {
		t.Fatal(err)
	}
	if health.Health != HealthDegraded || health.ConsecutiveFailures != 1 || health.LastReasonCode != ReasonTransportFailure {
		t.Fatalf("winning health result was overwritten: %+v", health)
	}
}

func TestHealthProbeAttemptCannotCrossConfigurationRevision(t *testing.T) {
	repository, _, clock, _ := newTestRepository(t)
	ctx := context.Background()
	backend := createTestBackend(t, repository, "health-revision", "http://localhost:8406", NoCredential())
	attempt, err := repository.BeginHealthProbe(ctx, backend.ID, backend.Revision, healthstate.DefaultPolicy())
	if err != nil {
		t.Fatal(err)
	}
	clock.Advance(time.Second)
	disabled, err := repository.Disable(ctx, backend.ID, backend.Revision)
	if err != nil {
		t.Fatal(err)
	}
	before, err := repository.GetBackendHealth(ctx, backend.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repository.CompleteHealthProbe(ctx, attempt, HealthProbeObservation{
		Signal: ProbeSuccess, LatencyMillis: 8, ReasonCode: ReasonProbeOK,
	}); !errors.Is(err, ErrStaleProbeResult) {
		t.Fatalf("completion across revision error = %v, want stale result", err)
	}
	after, err := repository.GetBackendHealth(ctx, disabled.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(after, before) {
		t.Fatalf("stale completion changed disabled health: before=%+v after=%+v", before, after)
	}
}

func TestOpenCircuitHalfOpenLeasePersistsAndExpires(t *testing.T) {
	repository, _, clock, _ := newTestRepository(t)
	ctx := context.Background()
	backend := createTestBackend(t, repository, "health-lease", "http://localhost:8402", NoCredential())
	policy := healthstate.DefaultPolicy()

	for failure := 1; failure <= policy.HardFailureThreshold; failure++ {
		attempt, err := repository.BeginHealthProbe(ctx, backend.ID, backend.Revision, policy)
		if err != nil {
			t.Fatalf("begin failure %d: %v", failure, err)
		}
		clock.Advance(time.Second)
		if _, err := repository.CompleteHealthProbe(ctx, attempt, HealthProbeObservation{
			Signal: ProbeHardFailure, LatencyMillis: int64(failure), ReasonCode: ReasonUpstreamServerError,
		}); err != nil {
			t.Fatalf("complete failure %d: %v", failure, err)
		}
	}
	opened, err := repository.GetBackendHealth(ctx, backend.ID)
	if err != nil {
		t.Fatal(err)
	}
	if opened.Health != HealthUnhealthy || opened.Circuit != CircuitOpen || opened.CircuitOpenUntil == nil {
		t.Fatalf("opened health = %+v", opened)
	}
	versionAtOpen := opened.StateVersion
	if _, err := repository.BeginHealthProbe(ctx, backend.ID, backend.Revision, policy); !errors.Is(err, ErrProbeNotPermitted) {
		t.Fatalf("probe during cooldown error = %v, want not permitted", err)
	}
	stillOpen, err := repository.GetBackendHealth(ctx, backend.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stillOpen.StateVersion != versionAtOpen {
		t.Fatalf("denied open probe advanced version to %d, want %d", stillOpen.StateVersion, versionAtOpen)
	}

	clock.current = time.UnixMilli(*opened.CircuitOpenUntil).UTC()
	expiring, err := repository.BeginHealthProbe(ctx, backend.ID, backend.Revision, policy)
	if err != nil {
		t.Fatal(err)
	}
	halfOpen, err := repository.GetBackendHealth(ctx, backend.ID)
	if err != nil {
		t.Fatal(err)
	}
	if halfOpen.Circuit != CircuitHalfOpen || halfOpen.StateVersion != versionAtOpen+1 || halfOpen.CircuitOpenUntil == nil {
		t.Fatalf("half-open lease = %+v", halfOpen)
	}
	clock.current = time.UnixMilli(*halfOpen.CircuitOpenUntil).UTC()
	if _, err := repository.CompleteHealthProbe(ctx, expiring, HealthProbeObservation{
		Signal: ProbeSuccess, LatencyMillis: 2, ReasonCode: ReasonProbeOK,
	}); !errors.Is(err, ErrProbeLeaseExpired) {
		t.Fatalf("completion at lease deadline error = %v, want expired lease", err)
	}
	afterExpiry, err := repository.GetBackendHealth(ctx, backend.ID)
	if err != nil {
		t.Fatal(err)
	}
	if afterExpiry.StateVersion != halfOpen.StateVersion || afterExpiry.Circuit != CircuitHalfOpen {
		t.Fatalf("expired completion mutated health: before=%+v after=%+v", halfOpen, afterExpiry)
	}

	renewed, err := repository.BeginHealthProbe(ctx, backend.ID, backend.Revision, policy)
	if err != nil {
		t.Fatal(err)
	}
	clock.Advance(time.Millisecond)
	firstRecovery, err := repository.CompleteHealthProbe(ctx, renewed, HealthProbeObservation{
		Signal: ProbeSuccess, LatencyMillis: 3, ReasonCode: ReasonProbeOK,
	})
	if err != nil {
		t.Fatal(err)
	}
	if firstRecovery.Health != HealthDegraded || firstRecovery.Circuit != CircuitHalfOpen || firstRecovery.CircuitOpenUntil != nil {
		t.Fatalf("first half-open recovery = %+v", firstRecovery)
	}
	secondRecovery, err := repository.BeginHealthProbe(ctx, backend.ID, backend.Revision, policy)
	if err != nil {
		t.Fatal(err)
	}
	clock.Advance(time.Millisecond)
	recovered, err := repository.CompleteHealthProbe(ctx, secondRecovery, HealthProbeObservation{
		Signal: ProbeSuccess, LatencyMillis: 4, ReasonCode: ReasonProbeOK,
	})
	if err != nil {
		t.Fatal(err)
	}
	if recovered.Health != HealthHealthy || recovered.Circuit != CircuitClosed || recovered.CircuitOpenUntil != nil {
		t.Fatalf("recovered health = %+v", recovered)
	}
}

func TestHealthProbeRejectsDisabledRevisionAndInvalidObservations(t *testing.T) {
	repository, _, _, _ := newTestRepository(t)
	ctx := context.Background()
	draft, err := repository.Create(ctx, CreateBackendInput{
		Name: "disabled-health", BaseURL: "http://localhost:8403", ConfiguredProvider: ProviderAuto,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repository.BeginHealthProbe(ctx, draft.ID, draft.Revision, healthstate.DefaultPolicy()); !errors.Is(err, ErrBackendNotEnabled) {
		t.Fatalf("disabled BeginHealthProbe error = %v", err)
	}
	backend := createTestBackend(t, repository, "health-validation", "http://localhost:8404", NoCredential())
	if _, err := repository.BeginHealthProbe(ctx, backend.ID, backend.Revision+1, healthstate.DefaultPolicy()); !errors.Is(err, ErrStaleProbeResult) {
		t.Fatalf("stale revision BeginHealthProbe error = %v", err)
	}
	attempt, err := repository.BeginHealthProbe(ctx, backend.ID, backend.Revision, healthstate.DefaultPolicy())
	if err != nil {
		t.Fatal(err)
	}
	cases := []HealthProbeObservation{
		{Signal: ProbeSuccess, ReasonCode: ReasonTimeout},
		{Signal: ProbeSoftOverload, ReasonCode: ReasonProbeOK},
		{Signal: ProbeHardFailure, ReasonCode: ReasonCircuitOpened},
		{Signal: "other", ReasonCode: ReasonProbeOK},
		{Signal: ProbeSuccess, LatencyMillis: maximumProbeLatencyMillis + 1, ReasonCode: ReasonProbeOK},
	}
	for _, observation := range cases {
		if _, err := repository.CompleteHealthProbe(ctx, attempt, observation); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("observation %+v error = %v, want invalid input", observation, err)
		}
	}
}

func TestModelDiscoveryDoesNotAdvanceHealthStateVersion(t *testing.T) {
	repository, _, clock, _ := newTestRepository(t)
	ctx := context.Background()
	backend := createTestBackend(t, repository, "health-discovery", "http://localhost:8405", NoCredential())
	before, err := repository.GetBackendHealth(ctx, backend.ID)
	if err != nil {
		t.Fatal(err)
	}
	clock.Advance(time.Second)
	if err := repository.ReconcileModels(ctx, backend.ID, backend.Revision, clock.Now(), ModelDiscoveryResult{
		Complete: true,
		Models:   []DiscoveredModel{{UpstreamModelID: "model-after-health", MetadataJSON: "{}"}},
	}); err != nil {
		t.Fatal(err)
	}
	after, err := repository.GetBackendHealth(ctx, backend.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.StateVersion != before.StateVersion {
		t.Fatalf("discovery advanced state version from %d to %d", before.StateVersion, after.StateVersion)
	}
	if after.LastDiscoveryAt == nil || *after.LastDiscoveryAt != clock.Now().UTC().UnixMilli() {
		t.Fatalf("discovery watermark = %v", after.LastDiscoveryAt)
	}
}

func TestListEnabledBackendHealthExcludesUnverifiedAndArchivedRows(t *testing.T) {
	repository, _, clock, _ := newTestRepository(t)
	ctx := context.Background()
	first := createTestBackend(t, repository, "listed-health", "http://localhost:8407", NoCredential())
	archived := createTestBackend(t, repository, "archived-health", "http://localhost:8408", NoCredential())
	if err := repository.Archive(ctx, archived.ID, archived.Revision); err != nil {
		t.Fatal(err)
	}
	clock.Advance(time.Second)
	if _, err := repository.Create(ctx, CreateBackendInput{
		Name: "disabled-health-list", BaseURL: "http://localhost:8409", ConfiguredProvider: ProviderAuto,
	}); err != nil {
		t.Fatal(err)
	}
	rows, err := repository.ListEnabledBackendHealth(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].BackendID != first.ID || rows[0].BackendRevision != first.Revision ||
		rows[0].StateVersion < 1 || rows[0].Health != HealthHealthy {
		t.Fatalf("enabled health rows = %+v", rows)
	}
}

func TestPassiveFailuresOpenCircuitWithoutChangingProbeTimestamp(t *testing.T) {
	r, db, clock, _ := newTestRepository(t)
	b := createTestBackend(t, r, "passive", "http://localhost:8940", NoCredential())
	ctx := context.Background()
	before, err := r.GetBackendHealth(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	count := healthEventCount(t, db.DB(), b.ID)
	clock.Advance(time.Second)
	for range 3 {
		if err := r.RecordDispatchFailure(ctx, b.ID, b.Revision, ReasonTransportFailure); err != nil {
			t.Fatal(err)
		}
	}
	after, err := r.GetBackendHealth(ctx, b.ID)
	if err != nil || after.Circuit != CircuitOpen || after.Health != HealthUnhealthy || !reflect.DeepEqual(before.LastProbeAt, after.LastProbeAt) || healthEventCount(t, db.DB(), b.ID) != count+2 {
		t.Fatalf("passive circuit %+v %v", after, err)
	}
	if err := r.RecordDispatchFailure(ctx, b.ID, b.Revision, ReasonUnexpectedStatus); err != nil {
		t.Fatal(err)
	}
	again, err := r.GetBackendHealth(ctx, b.ID)
	if err != nil || after.StateVersion != again.StateVersion {
		t.Fatal("open circuit mutated by pending completion")
	}
}
