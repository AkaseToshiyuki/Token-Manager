package catalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestDatabaseProofStateRejectsCarryAndArmedMutationBypasses(t *testing.T) {
	repository, database, clock, _ := newTestRepository(t)
	ctx := context.Background()

	draft, err := repository.Create(ctx, CreateBackendInput{
		Name: "ordinary-draft", BaseURL: "http://localhost:8200",
		ConfiguredProvider: ProviderAuto, EffectiveProvider: ProviderVLLM,
		ProviderConfidence: ConfidenceHigh, Credential: BearerCredential([]byte("draft-secret")),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.DB().Exec(`
UPDATE backends SET revision = revision + 1, pending_verification_mode = 'carry'
WHERE id = ?`, draft.ID); err == nil {
		t.Fatal("ordinary disabled Backend entered carry mode")
	}

	t.Run("armed probe freezes URL", func(t *testing.T) {
		tx, err := database.DB().BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		armRawProbe(t, tx, draft, clock.Now())
		if _, err := tx.Exec(`
UPDATE backends SET
    base_url = 'http://169.254.169.254', enabled = 1,
    verified_revision = revision, pending_verified_revision = NULL,
    pending_verification_mode = NULL
WHERE id = ?`, draft.ID); err == nil {
			t.Fatal("armed probe allowed final URL replacement")
		}
	})

	t.Run("armed probe freezes credential", func(t *testing.T) {
		tx, err := database.DB().BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		armRawProbe(t, tx, draft, clock.Now())
		if _, err := tx.Exec(`
UPDATE backend_credentials SET updated_at = updated_at + 1 WHERE backend_id = ?`, draft.ID); err == nil {
			t.Fatal("armed probe allowed credential replacement")
		}
	})

	enabled := createTestBackend(t, repository, "carry-source", "http://localhost:8201", BearerCredential([]byte("carry-secret")))
	tx, err := database.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`
UPDATE backends SET
    name = 'carry-renamed', enabled = 0, revision = revision + 1,
    verified_revision = NULL, pending_verified_revision = NULL,
    pending_verification_mode = 'carry', updated_at = updated_at + 1
WHERE id = ?`, enabled.ID); err != nil {
		t.Fatalf("enter legitimate carry staging: %v", err)
	}
	for label, statement := range map[string]string{
		"URL":        `UPDATE backends SET base_url = 'http://localhost:8299' WHERE id = ?`,
		"credential": `UPDATE backend_credentials SET updated_at = updated_at + 1 WHERE backend_id = ?`,
		"health":     `UPDATE backend_health SET health_state = 'unhealthy' WHERE backend_id = ?`,
	} {
		if _, err := tx.Exec(statement, enabled.ID); err == nil {
			t.Fatalf("carry staging allowed %s mutation", label)
		}
	}
}

func armRawProbe(t *testing.T, tx *sql.Tx, backend Backend, observedAt time.Time) {
	t.Helper()
	observed := observedAt.UTC().UnixMilli()
	if _, err := tx.Exec(`
UPDATE backends SET pending_verification_mode = 'probe' WHERE id = ?`, backend.ID); err != nil {
		t.Fatalf("enter raw probe mode: %v", err)
	}
	if _, err := tx.Exec(`
UPDATE backend_health SET
    health_state = 'healthy', circuit_state = 'closed', last_probe_at = ?,
    last_success_at = ?, last_latency_ms = 1, last_reason_code = 'probe_ok',
    backend_revision = ?, state_version = state_version + 1,
    updated_at = ?, last_discovery_at = ?
WHERE backend_id = ?`, observed, observed, backend.Revision, observed, observed, backend.ID); err != nil {
		t.Fatalf("write raw probe health: %v", err)
	}
	if _, err := tx.Exec(`
INSERT INTO provider_evidence (
    backend_id, provider, evidence_source, evidence_code, confidence,
    observed_at, summary, backend_revision
) VALUES (?, 'vllm', 'version', 'vllm_version', 'high', ?, ?, ?)`,
		backend.ID, observed, evidenceSummaryVLLM, backend.Revision); err != nil {
		t.Fatalf("write raw probe evidence: %v", err)
	}
	if _, err := tx.Exec(`
UPDATE backends SET pending_verified_revision = revision WHERE id = ?`, backend.ID); err != nil {
		t.Fatalf("arm raw probe: %v", err)
	}
}

func TestProviderEvidenceIsTypedRequiredAndAppendOnly(t *testing.T) {
	repository, database, clock, _ := newTestRepository(t)
	ctx := context.Background()
	observed := clock.Now()

	valid := verifiedSnapshot(observed, nil)
	backend, err := repository.CreateFromVerifiedProbe(ctx, CreateVerifiedBackendInput{
		Name: "evidence-valid", BaseURL: "http://localhost:8210",
		ConfiguredProvider: ProviderAuto, Credential: NoCredential(), Probe: valid,
	})
	if err != nil {
		t.Fatal(err)
	}
	if backend.VerifiedRevision != backend.Revision {
		t.Fatalf("verified revision = %d, want %d", backend.VerifiedRevision, backend.Revision)
	}
	var evidenceCount int
	if err := database.DB().QueryRow(`
SELECT COUNT(*) FROM provider_evidence WHERE backend_id = ? AND backend_revision = ?`,
		backend.ID, backend.Revision).Scan(&evidenceCount); err != nil {
		t.Fatal(err)
	}
	if evidenceCount != 1 {
		t.Fatalf("provider evidence rows = %d, want 1", evidenceCount)
	}
	if _, err := database.DB().Exec(`DELETE FROM provider_evidence WHERE backend_id = ?`, backend.ID); err == nil {
		t.Fatal("enabled proof evidence was deletable")
	}

	expired := observed.Add(-time.Millisecond)
	invalid := []VerifiedProbeSnapshot{
		func() VerifiedProbeSnapshot {
			value := verifiedSnapshot(observed, nil)
			value.ProviderEvidence = nil
			return value
		}(),
		func() VerifiedProbeSnapshot {
			value := verifiedSnapshot(observed, nil)
			value.ProviderEvidence[0].Summary = "upstream-controlled"
			return value
		}(),
		func() VerifiedProbeSnapshot {
			value := verifiedSnapshot(observed, nil)
			value.ProviderEvidence[0].ExpiresAt = &expired
			return value
		}(),
	}
	for index, snapshot := range invalid {
		_, err := repository.CreateFromVerifiedProbe(ctx, CreateVerifiedBackendInput{
			Name: "invalid-evidence", BaseURL: "http://localhost:8211",
			ConfiguredProvider: ProviderAuto, Credential: NoCredential(), Probe: snapshot,
		})
		if !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("invalid evidence %d error = %v, want invalid input", index, err)
		}
	}

	manual := verifiedSnapshot(observed.Add(time.Second), nil)
	manual.EffectiveProvider = ProviderLlamaCPP
	manual.ProviderConfidence = ConfidenceHigh
	manualBackend, err := repository.CreateFromVerifiedProbe(ctx, CreateVerifiedBackendInput{
		Name: "manual-mismatch", BaseURL: "http://localhost:8212",
		ConfiguredProvider: ProviderLlamaCPP, Credential: NoCredential(), Probe: manual,
	})
	if err != nil {
		t.Fatalf("manual provider mismatch evidence should be display-only: %v", err)
	}
	if manualBackend.EffectiveProvider != ProviderLlamaCPP {
		t.Fatalf("manual effective provider = %s", manualBackend.EffectiveProvider)
	}

	draft, err := repository.Create(ctx, CreateBackendInput{
		Name: "invalid-db-evidence", BaseURL: "http://localhost:8213",
		ConfiguredProvider: ProviderAuto, Credential: NoCredential(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.DB().Exec(`
INSERT INTO provider_evidence (
    backend_id, provider, evidence_source, evidence_code, confidence,
    observed_at, summary, backend_revision
) VALUES (?, 'vllm', 'garbage', 'garbage', 'high', 1, 'garbage', ?)`,
		draft.ID, draft.Revision); err == nil {
		t.Fatal("database accepted non-canonical provider evidence")
	}
}

func TestVerifiedUpdateNoChangesDoesNotRefreshRuntimeState(t *testing.T) {
	repository, database, clock, _ := newTestRepository(t)
	backend := createTestBackend(t, repository, "no-change", "http://localhost:8220", NoCredential())
	beforeHealth := readHealthRow(t, database.DB(), backend.ID)
	var beforeAudit int
	if err := database.DB().QueryRow(`SELECT COUNT(*) FROM audit_logs`).Scan(&beforeAudit); err != nil {
		t.Fatal(err)
	}
	clock.Advance(time.Second)
	_, err := repository.UpdateFromVerifiedProbe(context.Background(), backend.ID, backend.Revision, UpdateVerifiedBackendInput{
		Name: backend.Name, BaseURL: backend.BaseURL, ConfiguredProvider: backend.ConfiguredProvider,
		Credential: PreserveCredential(), Probe: verifiedSnapshot(clock.Now(), nil),
	})
	if !errors.Is(err, ErrNoChanges) {
		t.Fatalf("verified no-change error = %v, want no changes", err)
	}
	if after := readHealthRow(t, database.DB(), backend.ID); after != beforeHealth {
		t.Fatalf("no-change verified update changed health\nbefore: %+v\nafter: %+v", beforeHealth, after)
	}
	var afterAudit int
	if err := database.DB().QueryRow(`SELECT COUNT(*) FROM audit_logs`).Scan(&afterAudit); err != nil {
		t.Fatal(err)
	}
	if afterAudit != beforeAudit {
		t.Fatalf("no-change verified update appended audit: %d -> %d", beforeAudit, afterAudit)
	}
}

func TestDiscoveryWatermarkSurvivesDisableConfigurationAndArchive(t *testing.T) {
	repository, database, _, _ := newTestRepository(t)
	ctx := context.Background()
	backend, err := repository.CreateFromVerifiedProbe(ctx, CreateVerifiedBackendInput{
		Name: "watermark-reset", BaseURL: "http://localhost:8230",
		ConfiguredProvider: ProviderAuto, Credential: NoCredential(),
		Probe: verifiedSnapshot(repository.now(), []DiscoveredModel{{UpstreamModelID: "stable", MetadataJSON: `{}`}}),
	})
	if err != nil {
		t.Fatal(err)
	}
	watermark := discoveryWatermark(t, database.DB(), backend.ID)
	disabled, err := repository.Disable(ctx, backend.ID, backend.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if got := discoveryWatermark(t, database.DB(), backend.ID); got != watermark {
		t.Fatalf("disable changed watermark: %d -> %d", watermark, got)
	}
	updated, err := repository.UpdateToDisabled(ctx, disabled.ID, disabled.Revision, UpdateBackendInput{
		Name: disabled.Name, BaseURL: "http://localhost:8231",
		ConfiguredProvider: ProviderVLLM, EffectiveProvider: ProviderVLLM,
		ProviderConfidence: ConfidenceHigh,
	}, PreserveCredential())
	if err != nil {
		t.Fatal(err)
	}
	if got := discoveryWatermark(t, database.DB(), backend.ID); got != watermark {
		t.Fatalf("configuration change changed watermark: %d -> %d", watermark, got)
	}
	if err := repository.Archive(ctx, updated.ID, updated.Revision); err != nil {
		t.Fatal(err)
	}
	if got := discoveryWatermark(t, database.DB(), backend.ID); got != watermark {
		t.Fatalf("archive changed watermark: %d -> %d", watermark, got)
	}
}

func discoveryWatermark(t *testing.T, database *sql.DB, backendID string) int64 {
	t.Helper()
	var value int64
	if err := database.QueryRow(`SELECT last_discovery_at FROM backend_health WHERE backend_id = ?`, backendID).Scan(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

func TestCredentialBorrowIsRevisionBoundAndEnabledAware(t *testing.T) {
	repository, _, _, _ := newTestRepository(t)
	ctx := context.Background()
	backend := createTestBackend(t, repository, "revision-credential", "http://localhost:8240", BearerCredential([]byte("bound-secret")))
	if err := repository.WithEnabledCredentialAtRevision(ctx, backend.ID, backend.Revision, func(kind CredentialType, secret []byte) error {
		if kind != CredentialBearer || string(secret) != "bound-secret" {
			t.Fatalf("enabled credential = %s/%q", kind, secret)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	updated, err := repository.Update(ctx, backend.ID, backend.Revision, UpdateBackendInput{
		Name: "revision-credential-renamed", BaseURL: backend.BaseURL,
		ConfiguredProvider: backend.ConfiguredProvider, EffectiveProvider: backend.EffectiveProvider,
		ProviderConfidence: backend.ProviderConfidence,
	})
	if err != nil {
		t.Fatal(err)
	}
	called := false
	if err := repository.WithCredentialAtRevision(ctx, backend.ID, backend.Revision, func(CredentialType, []byte) error {
		called = true
		return nil
	}); !errors.Is(err, ErrStaleProbeResult) || called {
		t.Fatalf("stale credential borrow error/callback = %v/%v", err, called)
	}
	disabled, err := repository.Disable(ctx, updated.ID, updated.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if err := repository.WithEnabledCredentialAtRevision(ctx, disabled.ID, disabled.Revision, func(CredentialType, []byte) error {
		called = true
		return nil
	}); !errors.Is(err, ErrBackendNotEnabled) {
		t.Fatalf("disabled enabled-only credential error = %v", err)
	}
	if err := repository.WithCredentialAtRevision(ctx, disabled.ID, disabled.Revision, func(_ CredentialType, secret []byte) error {
		if string(secret) != "bound-secret" {
			t.Fatalf("disabled management credential = %q", secret)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestDisabledBackendCannotReconcileModels(t *testing.T) {
	repository, _, clock, _ := newTestRepository(t)
	backend := createTestBackend(t, repository, "disabled-models", "http://localhost:8250", NoCredential())
	disabled, err := repository.Disable(context.Background(), backend.ID, backend.Revision)
	if err != nil {
		t.Fatal(err)
	}
	err = repository.ReconcileModels(context.Background(), disabled.ID, disabled.Revision, clock.Now(), ModelDiscoveryResult{Complete: true})
	if !errors.Is(err, ErrBackendNotEnabled) {
		t.Fatalf("disabled reconciliation error = %v, want not enabled", err)
	}
}

func TestBuiltInAuditIsFailClosedAndRedacted(t *testing.T) {
	t.Run("record is redacted", func(t *testing.T) {
		repository, database, _, _ := newTestRepository(t)
		if _, err := database.DB().Exec(`
INSERT INTO admin_users (
    id, username, display_name, role, password_hash, active,
    password_changed_at, created_at, updated_at
) VALUES ('admin-audit', 'audit-owner', 'Audit Owner', 'owner', 'synthetic-hash', 1, 1, 1, 1)`); err != nil {
			t.Fatal(err)
		}
		auditContext, err := WithAuditMetadata(context.Background(), AuditMetadata{
			ActorAdminID: "admin-audit", RequestID: "request-audit", RemoteAddr: "127.0.0.1:1234",
		})
		if err != nil {
			t.Fatal(err)
		}
		secret := "audit-secret-marker"
		backend, err := repository.Create(auditContext, CreateBackendInput{
			Name: "audit-redacted", BaseURL: "http://localhost:8260",
			ConfiguredProvider: ProviderVLLM, Credential: BearerCredential([]byte(secret)),
		})
		if err != nil {
			t.Fatal(err)
		}
		var actor, requestID, remoteAddr, details string
		if err := database.DB().QueryRow(`
SELECT actor_admin_id, request_id, remote_addr, details_json
FROM audit_logs WHERE resource_id = ? ORDER BY id DESC LIMIT 1`, backend.ID).Scan(
			&actor, &requestID, &remoteAddr, &details,
		); err != nil {
			t.Fatal(err)
		}
		if actor != "admin-audit" || requestID != "request-audit" || remoteAddr != "127.0.0.1:1234" {
			t.Fatalf("audit attribution = %q/%q/%q", actor, requestID, remoteAddr)
		}
		if !json.Valid([]byte(details)) || strings.Contains(details, secret) || strings.Contains(details, backend.BaseURL) {
			t.Fatalf("unsafe audit details = %q", details)
		}
	})

	t.Run("audit failure rolls back mutation", func(t *testing.T) {
		repository, database, _, _ := newTestRepository(t)
		if _, err := database.DB().Exec(`
CREATE TRIGGER test_reject_catalog_audit
BEFORE INSERT ON audit_logs
BEGIN
    SELECT RAISE(ABORT, 'synthetic audit failure');
END`); err != nil {
			t.Fatal(err)
		}
		_, err := repository.Create(context.Background(), CreateBackendInput{
			Name: "must-rollback", BaseURL: "http://localhost:8261",
			ConfiguredProvider: ProviderVLLM, Credential: NoCredential(),
		})
		if err == nil {
			t.Fatal("catalog mutation succeeded while built-in audit failed")
		}
		var count int
		if err := database.DB().QueryRow(`SELECT COUNT(*) FROM backends`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Fatalf("audit failure left %d Backend rows", count)
		}
	})
}
