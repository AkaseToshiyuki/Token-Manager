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

func TestUpdateDisabledDraftAtomicallyChangesConfigurationCredentialAndHealth(t *testing.T) {
	repository, database, clock, _ := newTestRepository(t)
	ctx := context.Background()
	draft, err := repository.Create(ctx, CreateBackendInput{
		Name: "old-draft", BaseURL: "http://localhost:8000",
		ConfiguredProvider: ProviderAuto,
		Credential:         BearerCredential([]byte("old-draft-secret")),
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

	var captured Mutation
	updater, err := NewRepository(
		database.DB(),
		bytes.Repeat([]byte{0x7a}, masterKeyBytes),
		WithClock(clock.Now),
		WithMutationHook(MutationHookFunc(func(_ context.Context, _ *sql.Tx, mutation Mutation) error {
			captured = mutation
			return nil
		})),
	)
	if err != nil {
		t.Fatal(err)
	}
	clock.Advance(time.Second)
	updated, err := updater.UpdateDisabledDraft(ctx, draft.ID, draft.Revision, UpdateBackendInput{
		Name:               "new-draft",
		BaseURL:            "http://localhost:8001",
		ConfiguredProvider: ProviderVLLM,
		EffectiveProvider:  ProviderVLLM,
		ProviderConfidence: ConfidenceHigh,
	}, ReplaceCredential([]byte("new-draft-secret")))
	if err != nil {
		t.Fatal(err)
	}
	if updated.Enabled || updated.Revision != draft.Revision+1 ||
		updated.Name != "new-draft" || updated.BaseURL != "http://localhost:8001" ||
		updated.EffectiveProvider != ProviderVLLM || !updated.Credential.Configured {
		t.Fatalf("updated draft = %+v", updated)
	}
	if captured.Kind != MutationUpdateDraft || captured.Revision != updated.Revision ||
		!containsAll(captured.ChangedFields,
			"name", "base_url", "configured_provider", "effective_provider", "provider_confidence", "credential") {
		t.Fatalf("captured draft mutation = %+v", captured)
	}
	assertHealthState(t, database, draft.ID, HealthDisabled, CircuitClosed, updated.Revision)
	assertLastHealthEvent(t, database, draft.ID,
		HealthUnhealthy, HealthDisabled, CircuitOpen, CircuitClosed, ReasonConfigurationChanged)
	var credentialCopy []byte
	if err := updater.WithCredentialAtRevision(ctx, draft.ID, updated.Revision, func(credentialType CredentialType, plaintext []byte) error {
		if credentialType != CredentialBearer {
			t.Fatalf("credential type = %q", credentialType)
		}
		credentialCopy = append([]byte(nil), plaintext...)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if string(credentialCopy) != "new-draft-secret" {
		t.Fatalf("updated draft credential = %q", credentialCopy)
	}

	clock.Advance(time.Second)
	cleared, err := updater.UpdateDisabledDraft(ctx, updated.ID, updated.Revision, UpdateBackendInput{
		Name:               updated.Name,
		BaseURL:            updated.BaseURL,
		ConfiguredProvider: updated.ConfiguredProvider,
		EffectiveProvider:  updated.EffectiveProvider,
		ProviderConfidence: updated.ProviderConfidence,
	}, RemoveCredential())
	if err != nil {
		t.Fatal(err)
	}
	if cleared.Revision != updated.Revision+1 || cleared.Credential.Configured {
		t.Fatalf("cleared draft = %+v", cleared)
	}
}

func TestUpdateDisabledDraftHookFailureRollsBackAllTables(t *testing.T) {
	repository, database, clock, _ := newTestRepository(t)
	ctx := context.Background()
	draft, err := repository.Create(ctx, CreateBackendInput{
		Name: "rollback-draft", BaseURL: "http://localhost:8000",
		ConfiguredProvider: ProviderAuto,
		Credential:         BearerCredential([]byte("before-draft-secret")),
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
	beforeBackend, err := repository.Get(ctx, draft.ID)
	if err != nil {
		t.Fatal(err)
	}
	beforeEnvelope := readCredentialEnvelope(t, database, draft.ID)
	beforeHealth := readHealthRow(t, database.DB(), draft.ID)
	beforeEvents := healthEventCount(t, database.DB(), draft.ID)

	hookFailure := errors.New("draft audit failed")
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
	_, err = failing.UpdateDisabledDraft(ctx, draft.ID, draft.Revision, UpdateBackendInput{
		Name: "must-rollback", BaseURL: "http://localhost:8001",
		ConfiguredProvider: ProviderLlamaCPP,
	}, ReplaceCredential([]byte("after-draft-secret")))
	if !errors.Is(err, hookFailure) {
		t.Fatalf("draft update error = %v, want hook failure", err)
	}
	afterBackend, err := repository.Get(ctx, draft.ID)
	if err != nil {
		t.Fatal(err)
	}
	afterEnvelope := readCredentialEnvelope(t, database, draft.ID)
	afterHealth := readHealthRow(t, database.DB(), draft.ID)
	afterEvents := healthEventCount(t, database.DB(), draft.ID)
	if !reflect.DeepEqual(afterBackend, beforeBackend) ||
		!reflect.DeepEqual(afterEnvelope, beforeEnvelope) || afterHealth != beforeHealth || afterEvents != beforeEvents {
		t.Fatalf("draft hook failure left partial state\nbackend before/after: %+v / %+v\nhealth before/after: %+v / %+v\nevents: %d / %d",
			beforeBackend, afterBackend, beforeHealth, afterHealth, beforeEvents, afterEvents)
	}
}

func TestUpdateToDisabledAtomicallyChangesEnabledBackend(t *testing.T) {
	repository, database, _, _ := newTestRepository(t)
	ctx := context.Background()
	backend := createTestBackend(t, repository, "enabled", "http://localhost:8000", BearerCredential([]byte("stable-secret")))
	updated, err := repository.UpdateToDisabled(ctx, backend.ID, backend.Revision, UpdateBackendInput{
		Name:               "disabled-and-changed",
		BaseURL:            "http://localhost:8001",
		ConfiguredProvider: ProviderVLLM,
		EffectiveProvider:  ProviderVLLM,
		ProviderConfidence: ConfidenceHigh,
	}, ReplaceCredential([]byte("replacement-secret")))
	if err != nil {
		t.Fatal(err)
	}
	if updated.Enabled || updated.Revision != backend.Revision+1 ||
		updated.Name != "disabled-and-changed" || updated.BaseURL != "http://localhost:8001" {
		t.Fatalf("atomic disabled update = %+v", updated)
	}
	assertHealthState(t, database, backend.ID, HealthDisabled, CircuitClosed, updated.Revision)
	var copied []byte
	if err := repository.WithCredentialAtRevision(ctx, updated.ID, updated.Revision, func(_ CredentialType, plaintext []byte) error {
		copied = append([]byte(nil), plaintext...)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if string(copied) != "replacement-secret" {
		t.Fatalf("replacement credential = %q", copied)
	}
}

func TestStoredCredentialCannotMoveThroughCatalogUpdatePaths(t *testing.T) {
	repo, _, clock, _ := newTestRepository(t)
	ctx := context.Background()
	draft, err := repo.Create(ctx, CreateBackendInput{
		Name: "destination", BaseURL: "http://first.example.test", ConfiguredProvider: ProviderAuto,
		Credential: BearerCredential([]byte("fixture")),
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, destination := range []string{"https://first.example.test", "http://second.example.test", "http://first.example.test:8080"} {
		fields := UpdateBackendInput{Name: draft.Name, BaseURL: destination, ConfiguredProvider: ProviderAuto}
		if _, err := repo.Update(ctx, draft.ID, draft.Revision, fields); !errors.Is(err, ErrCredentialDestinationChanged) {
			t.Fatalf("preserving update: %v", err)
		}
		if _, err := repo.UpdateToDisabled(ctx, draft.ID, draft.Revision, fields, CredentialUpdate{}); !errors.Is(err, ErrCredentialDestinationChanged) {
			t.Fatalf("disabled draft: %v", err)
		}
		_, err := repo.UpdateFromVerifiedProbe(ctx, draft.ID, draft.Revision, UpdateVerifiedBackendInput{
			Name: fields.Name, BaseURL: fields.BaseURL, ConfiguredProvider: fields.ConfiguredProvider,
			Probe: verifiedSnapshot(clock.Now(), nil), Credential: PreserveCredential(),
		})
		if !errors.Is(err, ErrCredentialDestinationChanged) {
			t.Fatalf("verified update: %v", err)
		}
	}
	fields := UpdateBackendInput{Name: draft.Name, BaseURL: "https://second.example.test", ConfiguredProvider: ProviderAuto}
	cleared, err := repo.UpdateToDisabled(ctx, draft.ID, draft.Revision, fields, RemoveCredential())
	if err != nil || cleared.Credential.Configured || cleared.Revision != draft.Revision+1 {
		t.Fatalf("explicit clear: revision=%d err=%v", cleared.Revision, err)
	}
	fields.BaseURL = "https://third.example.test"
	if _, err := repo.Update(ctx, cleared.ID, cleared.Revision, fields); err != nil {
		t.Fatalf("moving a destination without a stored credential: %v", err)
	}
}

func containsAll(values []string, expected ...string) bool {
	set := make(map[string]struct{}, len(values))
	for _, value := range values {
		set[value] = struct{}{}
	}
	for _, value := range expected {
		if _, ok := set[value]; !ok {
			return false
		}
	}
	return true
}
