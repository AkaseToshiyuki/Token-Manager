package catalog

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/store"
)

func TestRepositoryRequiresAlreadyCanonicalBaseURL(t *testing.T) {
	repository, _, _, _ := newTestRepository(t)
	ctx := context.Background()
	for _, baseURL := range []string{
		"HTTP://localhost:8000",
		"http://LOCALHOST:8000",
		"http://localhost:80",
		"http://localhost:8000/",
	} {
		_, err := repository.Create(ctx, CreateBackendInput{
			Name: "draft", BaseURL: baseURL, ConfiguredProvider: ProviderAuto,
			Credential: NoCredential(),
		})
		if !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("Create BaseURL %q error = %v, want invalid input", baseURL, err)
		}
	}

	draft, err := repository.Create(ctx, CreateBackendInput{
		Name: "draft", BaseURL: "http://localhost:8000",
		ConfiguredProvider: ProviderVLLM, Credential: NoCredential(),
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = repository.Update(ctx, draft.ID, draft.Revision, UpdateBackendInput{
		Name: "draft", BaseURL: "http://LOCALHOST:8001",
		ConfiguredProvider: ProviderVLLM,
	})
	if !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("Update noncanonical BaseURL error = %v, want invalid input", err)
	}
}

func TestUnverifiedMethodsCannotProduceEnabledUnprobedBackend(t *testing.T) {
	repository, _, clock, _ := newTestRepository(t)
	ctx := context.Background()
	_, err := repository.Create(ctx, CreateBackendInput{
		Name:               "unverified",
		BaseURL:            "http://localhost:8000",
		ConfiguredProvider: ProviderVLLM,
		EffectiveProvider:  ProviderVLLM,
		ProviderConfidence: ConfidenceHigh,
		Enabled:            true,
		Credential:         NoCredential(),
	})
	if !errors.Is(err, ErrVerifiedProbeRequired) {
		t.Fatalf("unverified enabled Create error = %v, want verified probe required", err)
	}

	draft, err := repository.Create(ctx, CreateBackendInput{
		Name: "draft", BaseURL: "http://localhost:8000",
		ConfiguredProvider: ProviderVLLM, Credential: NoCredential(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if draft.EffectiveProvider != "" || draft.ProviderConfidence != "" || draft.Enabled {
		t.Fatalf("disabled draft = %+v", draft)
	}
	if _, err := repository.Enable(ctx, draft.ID, draft.Revision); !errors.Is(err, ErrVerifiedProbeRequired) {
		t.Fatalf("unverified Enable error = %v, want verified probe required", err)
	}

	enabled, err := repository.UpdateFromVerifiedProbe(ctx, draft.ID, draft.Revision, UpdateVerifiedBackendInput{
		Name:               draft.Name,
		BaseURL:            draft.BaseURL,
		ConfiguredProvider: draft.ConfiguredProvider,
		Credential:         PreserveCredential(),
		Probe:              verifiedSnapshot(clock.Now(), nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = repository.Update(ctx, enabled.ID, enabled.Revision, UpdateBackendInput{
		Name:               enabled.Name,
		BaseURL:            "http://localhost:8001",
		ConfiguredProvider: enabled.ConfiguredProvider,
		EffectiveProvider:  enabled.EffectiveProvider,
		ProviderConfidence: enabled.ProviderConfidence,
	})
	if !errors.Is(err, ErrVerifiedProbeRequired) {
		t.Fatalf("enabled URL Update error = %v, want verified probe required", err)
	}
	if _, err := repository.ReplaceBearerCredential(ctx, enabled.ID, enabled.Revision, []byte("new-secret")); !errors.Is(err, ErrVerifiedProbeRequired) {
		t.Fatalf("enabled credential replacement error = %v, want verified probe required", err)
	}
}

func TestEnabledProviderInvariantAndExplicitProviderIdentity(t *testing.T) {
	repository, database, clock, _ := newTestRepository(t)
	ctx := context.Background()
	_, err := repository.CreateFromVerifiedProbe(ctx, CreateVerifiedBackendInput{
		Name: "mismatch", BaseURL: "http://localhost:8000",
		ConfiguredProvider: ProviderLlamaCPP,
		Credential:         NoCredential(),
		Probe:              verifiedSnapshot(clock.Now(), nil),
	})
	if !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("explicit/effective mismatch error = %v, want invalid input", err)
	}

	_, err = repository.Create(ctx, CreateBackendInput{
		Name: "missing-provider", BaseURL: "http://localhost:8001",
		ConfiguredProvider: ProviderAuto, Enabled: true, Credential: NoCredential(),
	})
	if !errors.Is(err, ErrVerifiedProbeRequired) {
		t.Fatalf("enabled missing effective provider error = %v, want verified probe required", err)
	}
	draft, err := repository.Create(ctx, CreateBackendInput{
		Name: "database-guard", BaseURL: "http://localhost:8002",
		ConfiguredProvider: ProviderAuto, Credential: NoCredential(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.DB().Exec(`UPDATE backends SET enabled = 1 WHERE id = ?`, draft.ID); err == nil {
		t.Fatal("database trigger allowed enabled Backend without provider state")
	}
}

func TestHealthResetAppendsOnlyActualTransitionWithStableReason(t *testing.T) {
	repository, database, clock, _ := newTestRepository(t)
	ctx := context.Background()
	draft, err := repository.Create(ctx, CreateBackendInput{
		Name: "transition", BaseURL: "http://localhost:8000",
		ConfiguredProvider: ProviderAuto, Credential: NoCredential(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.DB().Exec(`
UPDATE backend_health SET
    health_state = 'unhealthy', circuit_state = 'open', state_version = state_version + 1
WHERE backend_id = ?`, draft.ID); err != nil {
		t.Fatal(err)
	}
	clock.Advance(time.Second)
	updated, err := repository.Update(ctx, draft.ID, draft.Revision, UpdateBackendInput{
		Name: "transition", BaseURL: "http://localhost:8001",
		ConfiguredProvider: ProviderLlamaCPP,
	})
	if err != nil {
		t.Fatal(err)
	}
	assertLastHealthEvent(t, database, draft.ID,
		HealthUnhealthy, HealthDisabled, CircuitOpen, CircuitClosed, ReasonConfigurationChanged)
	var before int
	if err := database.DB().QueryRow(`
SELECT COUNT(*) FROM backend_health_events WHERE backend_id = ?`, draft.ID).Scan(&before); err != nil {
		t.Fatal(err)
	}
	clock.Advance(time.Second)
	if err := repository.Archive(ctx, draft.ID, updated.Revision); err != nil {
		t.Fatal(err)
	}
	var after int
	if err := database.DB().QueryRow(`
SELECT COUNT(*) FROM backend_health_events WHERE backend_id = ?`, draft.ID).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("archive without health/circuit change appended event: before=%d after=%d", before, after)
	}
}

func TestDisableArchiveAndProviderChangeAppendStableTransitions(t *testing.T) {
	repository, database, clock, _ := newTestRepository(t)
	ctx := context.Background()

	disabled := createTestBackend(t, repository, "disable-event", "http://localhost:8100", NoCredential())
	clock.Advance(time.Second)
	if _, err := repository.Disable(ctx, disabled.ID, disabled.Revision); err != nil {
		t.Fatal(err)
	}
	assertLastHealthEvent(t, database, disabled.ID,
		HealthHealthy, HealthDisabled, CircuitClosed, CircuitClosed, ReasonBackendDisabled)

	archived := createTestBackend(t, repository, "archive-event", "http://localhost:8101", NoCredential())
	clock.Advance(time.Second)
	if err := repository.Archive(ctx, archived.ID, archived.Revision); err != nil {
		t.Fatal(err)
	}
	assertLastHealthEvent(t, database, archived.ID,
		HealthHealthy, HealthDisabled, CircuitClosed, CircuitClosed, ReasonBackendArchived)

	providerChanged := createTestBackend(t, repository, "provider-event", "http://localhost:8102", NoCredential())
	if _, err := database.DB().Exec(`
UPDATE backend_health SET
    circuit_state = 'open', state_version = state_version + 1
WHERE backend_id = ?`, providerChanged.ID); err != nil {
		t.Fatal(err)
	}
	clock.Advance(time.Second)
	snapshot := verifiedSnapshot(clock.Now(), nil)
	snapshot.EffectiveProvider = ProviderLlamaCPP
	snapshot.ProviderEvidence = []ProviderEvidence{canonicalEvidence(ProviderLlamaCPP, clock.Now())}
	if _, err := repository.UpdateFromVerifiedProbe(ctx, providerChanged.ID, providerChanged.Revision, UpdateVerifiedBackendInput{
		Name:               providerChanged.Name,
		BaseURL:            providerChanged.BaseURL,
		ConfiguredProvider: ProviderAuto,
		Credential:         PreserveCredential(),
		Probe:              snapshot,
	}); err != nil {
		t.Fatal(err)
	}
	assertLastHealthEvent(t, database, providerChanged.ID,
		HealthHealthy, HealthHealthy, CircuitOpen, CircuitClosed, "probe_ok")
}

func TestConcurrentIndependentRepositoriesHaveOneRevisionWinner(t *testing.T) {
	first, _, _, path := newTestRepository(t)
	backend := createTestBackend(t, first, "cross-connection", "http://localhost:8010", NoCredential())

	secondStore, err := store.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = secondStore.Close() })
	second, err := NewRepository(secondStore.DB(), bytes.Repeat([]byte{0x7a}, masterKeyBytes))
	if err != nil {
		t.Fatal(err)
	}

	type candidate struct {
		repository *Repository
		name       string
	}
	start := make(chan struct{})
	results := make(chan error, 2)
	var ready atomic.Int32
	var group sync.WaitGroup
	for _, item := range []candidate{{first, "first-winner"}, {second, "second-winner"}} {
		group.Add(1)
		go func(item candidate) {
			defer group.Done()
			ready.Add(1)
			<-start
			_, err := item.repository.Update(context.Background(), backend.ID, backend.Revision, UpdateBackendInput{
				Name:               item.name,
				BaseURL:            backend.BaseURL,
				ConfiguredProvider: backend.ConfiguredProvider,
				EffectiveProvider:  backend.EffectiveProvider,
				ProviderConfidence: backend.ProviderConfidence,
			})
			results <- err
		}(item)
	}
	for ready.Load() != 2 {
		time.Sleep(time.Millisecond)
	}
	close(start)
	group.Wait()
	close(results)

	var succeeded, conflicted int
	for err := range results {
		switch {
		case err == nil:
			succeeded++
		case errors.Is(err, ErrRevisionConflict):
			conflicted++
		default:
			t.Fatalf("independent Repository mutation error = %v", err)
		}
	}
	if succeeded != 1 || conflicted != 1 {
		t.Fatalf("results succeeded=%d conflicted=%d, want 1/1", succeeded, conflicted)
	}
	current, err := first.Get(context.Background(), backend.ID)
	if err != nil {
		t.Fatal(err)
	}
	if current.Revision != backend.Revision+1 {
		t.Fatalf("revision = %d, want %d", current.Revision, backend.Revision+1)
	}
}

func assertLastHealthEvent(
	t *testing.T,
	database *store.Store,
	backendID string,
	previousHealth HealthState,
	health HealthState,
	previousCircuit CircuitState,
	circuit CircuitState,
	reason HealthReasonCode,
) {
	t.Helper()
	var gotPreviousHealth, gotHealth HealthState
	var gotPreviousCircuit, gotCircuit CircuitState
	var gotReason HealthReasonCode
	if err := database.DB().QueryRow(`
SELECT previous_health_state, health_state, previous_circuit_state, circuit_state, reason_code
FROM backend_health_events WHERE backend_id = ? ORDER BY id DESC LIMIT 1`, backendID).Scan(
		&gotPreviousHealth, &gotHealth, &gotPreviousCircuit, &gotCircuit, &gotReason,
	); err != nil {
		t.Fatal(err)
	}
	got := fmt.Sprintf("%s/%s -> %s/%s (%s)", gotPreviousHealth, gotPreviousCircuit, gotHealth, gotCircuit, gotReason)
	want := fmt.Sprintf("%s/%s -> %s/%s (%s)", previousHealth, previousCircuit, health, circuit, reason)
	if got != want {
		t.Fatalf("health transition = %s, want %s", got, want)
	}
}
