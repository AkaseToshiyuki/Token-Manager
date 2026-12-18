package catalog

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/store"
)

type testClock struct {
	current time.Time
}

func (clock *testClock) Now() time.Time {
	return clock.current
}

func (clock *testClock) Advance(duration time.Duration) {
	clock.current = clock.current.Add(duration)
}

func newTestRepository(t *testing.T, options ...Option) (*Repository, *store.Store, *testClock, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tokenmanager.db")
	database, err := store.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	clock := &testClock{current: time.Unix(1_786_867_200, 0)}
	sequence := 0
	defaults := []Option{
		WithClock(clock.Now),
		WithIDGenerator(func() (string, error) {
			sequence++
			return fmt.Sprintf("%032x", sequence), nil
		}),
	}
	defaults = append(defaults, options...)
	repository, err := NewRepository(database.DB(), bytes.Repeat([]byte{0x7a}, masterKeyBytes), defaults...)
	if err != nil {
		t.Fatal(err)
	}
	return repository, database, clock, path
}

func createTestBackend(t *testing.T, repository *Repository, name, baseURL string, credential CredentialInput) Backend {
	t.Helper()
	backend, err := repository.CreateFromVerifiedProbe(context.Background(), CreateVerifiedBackendInput{
		Name:               name,
		BaseURL:            baseURL,
		ConfiguredProvider: ProviderAuto,
		Credential:         credential,
		Probe:              verifiedSnapshot(repository.now().UTC().Add(-time.Millisecond), nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	return backend
}

func verifiedSnapshot(observedAt time.Time, models []DiscoveredModel) VerifiedProbeSnapshot {
	return VerifiedProbeSnapshot{
		ObservedAt:         observedAt,
		EffectiveProvider:  ProviderVLLM,
		ProviderConfidence: ConfidenceHigh,
		HealthState:        HealthHealthy,
		LatencyMillis:      12,
		ReasonCode:         "probe_ok",
		Models:             ModelDiscoveryResult{Complete: true, Models: models},
		ProviderEvidence:   []ProviderEvidence{canonicalEvidence(ProviderVLLM, observedAt)},
	}
}

func canonicalEvidence(provider Provider, observedAt time.Time) ProviderEvidence {
	switch provider {
	case ProviderVLLM:
		return ProviderEvidence{
			Provider: provider, Source: EvidenceSourceVersion, Code: EvidenceCodeVLLMVersion,
			Confidence: ConfidenceHigh, ObservedAt: observedAt, Summary: evidenceSummaryVLLM,
		}
	case ProviderLlamaCPP:
		return ProviderEvidence{
			Provider: provider, Source: EvidenceSourceProps, Code: EvidenceCodeLlamaCPPProps,
			Confidence: ConfidenceHigh, ObservedAt: observedAt, Summary: evidenceSummaryLlama,
		}
	case ProviderGenericOpenAI:
		return ProviderEvidence{
			Provider: provider, Source: EvidenceSourceModels, Code: EvidenceCodeGenericModels,
			Confidence: ConfidenceLow, ObservedAt: observedAt, Summary: evidenceSummaryGeneric,
		}
	default:
		return ProviderEvidence{}
	}
}

func TestRepositoryCRUDRevisionAndCredentialPatchSemantics(t *testing.T) {
	repository, database, clock, _ := newTestRepository(t)
	ctx := context.Background()
	firstSecret := []byte("first-db-secret")
	backend := createTestBackend(t, repository, "primary", "http://localhost:8000", BearerCredential(firstSecret))
	if backend.Revision != 1 || !backend.Enabled {
		t.Fatalf("created Backend = %+v, want enabled revision 1", backend)
	}
	if backend.Credential != (CredentialView{Type: CredentialBearer, Configured: true}) {
		t.Fatalf("credential view = %+v", backend.Credential)
	}
	serialized, err := json.Marshal(backend)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(serialized, firstSecret) {
		t.Fatal("Backend domain output exposed credential secret")
	}

	beforeEnvelope := readCredentialEnvelope(t, database, backend.ID)
	plaintext, err := repository.cipher.decrypt(backend.ID, beforeEnvelope)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(plaintext, firstSecret) {
		t.Fatalf("stored credential decrypts to %q", plaintext)
	}
	clearBytes(plaintext)

	clock.Advance(time.Second)
	updated, err := repository.Update(ctx, backend.ID, backend.Revision, UpdateBackendInput{
		Name:               "renamed",
		BaseURL:            backend.BaseURL,
		ConfiguredProvider: backend.ConfiguredProvider,
		EffectiveProvider:  backend.EffectiveProvider,
		ProviderConfidence: backend.ProviderConfidence,
	})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Revision != 2 || updated.Name != "renamed" {
		t.Fatalf("updated Backend = %+v", updated)
	}
	afterPreserve := readCredentialEnvelope(t, database, backend.ID)
	if !bytes.Equal(beforeEnvelope.Nonce, afterPreserve.Nonce) || !bytes.Equal(beforeEnvelope.Ciphertext, afterPreserve.Ciphertext) {
		t.Fatal("ordinary update did not preserve credential envelope")
	}
	_, err = repository.Update(ctx, backend.ID, 1, UpdateBackendInput{
		Name:               "stale",
		BaseURL:            updated.BaseURL,
		ConfiguredProvider: updated.ConfiguredProvider,
		EffectiveProvider:  updated.EffectiveProvider,
		ProviderConfidence: updated.ProviderConfidence,
	})
	if !errors.Is(err, ErrRevisionConflict) {
		t.Fatalf("stale update error = %v, want revision conflict", err)
	}

	clock.Advance(time.Second)
	disabled, err := repository.Disable(ctx, backend.ID, updated.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if disabled.Enabled || disabled.Revision != 3 {
		t.Fatalf("disabled Backend = %+v", disabled)
	}
	assertHealthState(t, database, backend.ID, HealthDisabled, CircuitClosed, 3)
	clock.Advance(time.Second)
	_, err = repository.Enable(ctx, backend.ID, disabled.Revision)
	if !errors.Is(err, ErrVerifiedProbeRequired) {
		t.Fatalf("Enable without probe error = %v, want verified probe required", err)
	}
	enabled, err := repository.UpdateFromVerifiedProbe(ctx, backend.ID, disabled.Revision, UpdateVerifiedBackendInput{
		Name:               disabled.Name,
		BaseURL:            disabled.BaseURL,
		ConfiguredProvider: disabled.ConfiguredProvider,
		Credential:         PreserveCredential(),
		Probe:              verifiedSnapshot(clock.Now(), nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !enabled.Enabled || enabled.Revision != 4 {
		t.Fatalf("enabled Backend = %+v", enabled)
	}
	assertHealthState(t, database, backend.ID, HealthHealthy, CircuitClosed, 4)

	clock.Advance(time.Second)
	secondSecret := []byte("replacement-db-secret")
	replaced, err := repository.UpdateFromVerifiedProbe(ctx, backend.ID, enabled.Revision, UpdateVerifiedBackendInput{
		Name:               enabled.Name,
		BaseURL:            enabled.BaseURL,
		ConfiguredProvider: enabled.ConfiguredProvider,
		Credential:         ReplaceCredential(secondSecret),
		Probe:              verifiedSnapshot(clock.Now(), nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	if replaced.Revision != 5 || !replaced.Credential.Configured {
		t.Fatalf("credential replacement Backend = %+v", replaced)
	}
	replacedEnvelope := readCredentialEnvelope(t, database, backend.ID)
	if bytes.Equal(afterPreserve.Nonce, replacedEnvelope.Nonce) || bytes.Equal(afterPreserve.Ciphertext, replacedEnvelope.Ciphertext) {
		t.Fatal("credential replacement reused its envelope")
	}
	plaintext, err = repository.cipher.decrypt(backend.ID, replacedEnvelope)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(plaintext, secondSecret) {
		t.Fatalf("replacement credential decrypts to %q", plaintext)
	}
	clearBytes(plaintext)

	clock.Advance(time.Second)
	cleared, err := repository.UpdateFromVerifiedProbe(ctx, backend.ID, replaced.Revision, UpdateVerifiedBackendInput{
		Name:               replaced.Name,
		BaseURL:            replaced.BaseURL,
		ConfiguredProvider: replaced.ConfiguredProvider,
		Credential:         RemoveCredential(),
		Probe:              verifiedSnapshot(clock.Now(), nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	if cleared.Revision != 6 || cleared.Credential != (CredentialView{Type: CredentialNone, Configured: false}) {
		t.Fatalf("cleared credential Backend = %+v", cleared)
	}
	var credentialCount int
	if err := database.DB().QueryRow("SELECT COUNT(*) FROM backend_credentials WHERE backend_id = ?", backend.ID).Scan(&credentialCount); err != nil {
		t.Fatal(err)
	}
	if credentialCount != 0 {
		t.Fatal("clear credential retained an envelope")
	}

	clock.Advance(time.Second)
	if err := repository.Archive(ctx, backend.ID, cleared.Revision); err != nil {
		t.Fatal(err)
	}
	if _, err := repository.Get(ctx, backend.ID); !errors.Is(err, ErrBackendNotFound) {
		t.Fatalf("Get archived Backend error = %v, want not found", err)
	}
	listed, err := repository.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 0 {
		t.Fatalf("default list returned archived Backend: %+v", listed)
	}
}

func TestRepositoryActiveUniquenessArchiveReuseAndRetention(t *testing.T) {
	repository, database, clock, _ := newTestRepository(t)
	ctx := context.Background()
	backend := createTestBackend(t, repository, "UniqueName", "http://127.0.0.1:8000", BearerCredential([]byte("retained-secret")))

	_, err := repository.Create(ctx, CreateBackendInput{
		Name: "uniquename", BaseURL: "http://127.0.0.1:8001",
		ConfiguredProvider: ProviderVLLM, Enabled: false, Credential: NoCredential(),
	})
	if !errors.Is(err, ErrBackendConflict) {
		t.Fatalf("duplicate active name error = %v, want conflict", err)
	}
	_, err = repository.Create(ctx, CreateBackendInput{
		Name: "another", BaseURL: backend.BaseURL,
		ConfiguredProvider: ProviderVLLM, Enabled: false, Credential: NoCredential(),
	})
	if !errors.Is(err, ErrBackendConflict) {
		t.Fatalf("duplicate active URL error = %v, want conflict", err)
	}

	if err := repository.ReconcileModels(ctx, backend.ID, backend.Revision, clock.Now(), ModelDiscoveryResult{
		Complete: true,
		Models:   []DiscoveredModel{{UpstreamModelID: "model-a", MetadataJSON: "{}"}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := database.DB().Exec(`
INSERT INTO backend_health_events (
    backend_id, previous_health_state, health_state, previous_circuit_state,
    circuit_state, reason_code, observed_at, backend_revision
) VALUES (?, 'unknown', 'healthy', 'closed', 'closed', 'probe_ok', ?, ?)`, backend.ID, clock.Now().UnixMilli(), backend.Revision); err != nil {
		t.Fatal(err)
	}
	clock.Advance(time.Second)
	if err := repository.Archive(ctx, backend.ID, backend.Revision); err != nil {
		t.Fatal(err)
	}
	for table, want := range map[string]int{
		"backend_credentials":   1,
		"physical_models":       0,
		"backend_health":        1,
		"backend_health_events": 3,
		"provider_evidence":     1,
	} {
		var count int
		query := "SELECT COUNT(*) FROM " + table + " WHERE backend_id = ?"
		if err := database.DB().QueryRow(query, backend.ID).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != want {
			t.Fatalf("%s rows after archive = %d, want %d", table, count, want)
		}
	}

	reused, err := repository.Create(ctx, CreateBackendInput{
		Name: "uniquename", BaseURL: backend.BaseURL,
		ConfiguredProvider: ProviderVLLM, Enabled: false, Credential: NoCredential(),
	})
	if err != nil {
		t.Fatalf("reuse archived name and URL: %v", err)
	}
	if reused.ID == backend.ID {
		t.Fatal("reused Backend id after archive")
	}
}

func TestRepositoryNeverPersistsCredentialPlaintext(t *testing.T) {
	repository, database, _, path := newTestRepository(t)
	secret := []byte("plaintext-marker-4ba58674f424")
	backend := createTestBackend(t, repository, "secret-test", "http://localhost:9000", BearerCredential(secret))
	envelope := readCredentialEnvelope(t, database, backend.ID)
	for label, value := range map[string][]byte{
		"nonce": envelope.Nonce, "ciphertext": envelope.Ciphertext, "key id": []byte(envelope.KeyID),
	} {
		if bytes.Contains(value, secret) {
			t.Fatalf("%s contains credential plaintext", label)
		}
	}
	if _, err := database.DB().Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatal(err)
	}
	for _, candidate := range []string{path, path + "-wal", path + "-shm"} {
		contents, err := os.ReadFile(candidate)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(contents, secret) {
			t.Fatalf("database artifact %s contains credential plaintext", filepath.Base(candidate))
		}
	}
	if strings.Contains(fmt.Sprintf("%+v", backend), string(secret)) {
		t.Fatal("formatted Backend domain value contains credential plaintext")
	}
}

func TestMutationHookFailureRollsBackCatalogTransaction(t *testing.T) {
	hookFailure := errors.New("audit unavailable")
	repository, database, _, _ := newTestRepository(t, WithMutationHook(MutationHookFunc(
		func(context.Context, *sql.Tx, Mutation) error { return hookFailure },
	)))
	_, err := repository.Create(context.Background(), CreateBackendInput{
		Name: "rolled-back", BaseURL: "http://localhost:9999",
		ConfiguredProvider: ProviderVLLM, Enabled: false, Credential: NoCredential(),
	})
	if !errors.Is(err, hookFailure) {
		t.Fatalf("Create error = %v, want hook failure", err)
	}
	var count int
	if err := database.DB().QueryRow("SELECT COUNT(*) FROM backends").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("hook failure left %d partial Backends", count)
	}
}

func TestConcurrentMutationsWithSameRevisionHaveOneWinner(t *testing.T) {
	repository, _, _, _ := newTestRepository(t)
	backend := createTestBackend(t, repository, "concurrent", "http://localhost:8010", NoCredential())

	start := make(chan struct{})
	results := make(chan error, 2)
	var ready atomic.Int32
	var group sync.WaitGroup
	for _, name := range []string{"winner-a", "winner-b"} {
		group.Add(1)
		go func(candidate string) {
			defer group.Done()
			ready.Add(1)
			<-start
			_, err := repository.Update(context.Background(), backend.ID, backend.Revision, UpdateBackendInput{
				Name:               candidate,
				BaseURL:            backend.BaseURL,
				ConfiguredProvider: backend.ConfiguredProvider,
				EffectiveProvider:  backend.EffectiveProvider,
				ProviderConfidence: backend.ProviderConfidence,
			})
			results <- err
		}(name)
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
			t.Fatalf("concurrent mutation error = %v", err)
		}
	}
	if succeeded != 1 || conflicted != 1 {
		t.Fatalf("concurrent results: succeeded=%d conflicted=%d, want 1/1", succeeded, conflicted)
	}
	current, err := repository.Get(context.Background(), backend.ID)
	if err != nil {
		t.Fatal(err)
	}
	if current.Revision != backend.Revision+1 {
		t.Fatalf("revision = %d, want %d", current.Revision, backend.Revision+1)
	}
}

func TestExplicitConfiguredProviderCannotBeOverridden(t *testing.T) {
	repository, _, _, _ := newTestRepository(t)
	_, err := repository.Create(context.Background(), CreateBackendInput{
		Name:               "provider-mismatch",
		BaseURL:            "http://localhost:8011",
		ConfiguredProvider: ProviderVLLM,
		EffectiveProvider:  ProviderLlamaCPP,
		ProviderConfidence: ConfidenceHigh,
		Credential:         NoCredential(),
	})
	if !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("Create provider mismatch error = %v, want invalid input", err)
	}
}

func readCredentialEnvelope(t *testing.T, database *store.Store, backendID string) credentialEnvelope {
	t.Helper()
	var envelope credentialEnvelope
	if err := database.DB().QueryRow(`
SELECT credential_type, key_id, envelope_version, algorithm, nonce, ciphertext
FROM backend_credentials WHERE backend_id = ?`, backendID).Scan(
		&envelope.Type, &envelope.KeyID, &envelope.EnvelopeVersion,
		&envelope.Algorithm, &envelope.Nonce, &envelope.Ciphertext,
	); err != nil {
		t.Fatal(err)
	}
	return envelope
}

func assertHealthState(t *testing.T, database *store.Store, backendID string, health HealthState, circuit CircuitState, revision int64) {
	t.Helper()
	var gotHealth HealthState
	var gotCircuit CircuitState
	var gotRevision int64
	if err := database.DB().QueryRow(`
SELECT health_state, circuit_state, backend_revision
FROM backend_health WHERE backend_id = ?`, backendID).Scan(&gotHealth, &gotCircuit, &gotRevision); err != nil {
		t.Fatal(err)
	}
	if gotHealth != health || gotCircuit != circuit || gotRevision != revision {
		t.Fatalf("health = %s/%s revision %d, want %s/%s revision %d", gotHealth, gotCircuit, gotRevision, health, circuit, revision)
	}
}
