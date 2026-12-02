package catalog

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// CreateFromVerifiedProbe atomically persists an enabled Backend and every
// state derived from a complete probe that callers performed before entering
// this method.  This package performs no network I/O.
func (repository *Repository) CreateFromVerifiedProbe(
	ctx context.Context,
	input CreateVerifiedBackendInput,
) (Backend, error) {
	models, evidence, observedAt, err := validateVerifiedProbe(input.ConfiguredProvider, input.Probe)
	if err != nil {
		return Backend{}, err
	}
	if err := validateBackendFields(
		input.Name,
		input.BaseURL,
		input.ConfiguredProvider,
		input.Probe.EffectiveProvider,
		input.Probe.ProviderConfidence,
		true,
	); err != nil {
		return Backend{}, err
	}
	if input.Credential.Type == "" {
		input.Credential.Type = CredentialNone
	}
	if err := validateCredential(input.Credential); err != nil {
		return Backend{}, err
	}

	backendID, err := repository.newID()
	if err != nil {
		return Backend{}, fmt.Errorf("generate Backend id: %w", err)
	}
	if strings.TrimSpace(backendID) == "" {
		return Backend{}, fmt.Errorf("%w: generated Backend id is empty", ErrInvalidInput)
	}

	var envelope *credentialEnvelope
	if input.Credential.Type == CredentialBearer {
		secret := append([]byte(nil), input.Credential.Secret...)
		defer clearBytes(secret)
		sealed, err := repository.cipher.encrypt(backendID, CredentialBearer, secret)
		if err != nil {
			return Backend{}, fmt.Errorf("encrypt Backend credential: %w", err)
		}
		envelope = &sealed
	}

	now := repository.now().UTC().UnixMilli()
	tx, err := repository.db.BeginTx(ctx, nil)
	if err != nil {
		return Backend{}, fmt.Errorf("begin verified Backend creation: %w", err)
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `
INSERT INTO backends (
    id, name, base_url, configured_provider, effective_provider,
    provider_confidence, enabled, revision, created_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, 0, 1, ?, ?)`,
		backendID, input.Name, input.BaseURL, input.ConfiguredProvider,
		input.Probe.EffectiveProvider, input.Probe.ProviderConfidence, now, now)
	if err != nil {
		return Backend{}, mapCatalogWriteError("create verified Backend", err)
	}
	if envelope != nil {
		if err := insertCredential(ctx, tx, backendID, *envelope, now); err != nil {
			return Backend{}, err
		}
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO backend_health (
    backend_id, health_state, circuit_state, consecutive_failures,
    consecutive_successes, last_reason_code, backend_revision, updated_at
) VALUES (?, 'unknown', 'closed', 0, 0, '', 1, ?)`, backendID, now); err != nil {
		return Backend{}, fmt.Errorf("create verified Backend health state: %w", err)
	}
	if err := enterProbeVerificationMode(ctx, tx, backendID, 1); err != nil {
		return Backend{}, err
	}
	if err := applyModelSnapshot(ctx, tx, repository, backendID, observedAt, models); err != nil {
		return Backend{}, err
	}
	previous := healthTransitionState{health: HealthUnknown, circuit: CircuitClosed}
	if err := writeVerifiedHealth(ctx, tx, backendID, 1, input.Probe, observedAt, previous, true); err != nil {
		return Backend{}, err
	}
	if err := insertProviderEvidence(ctx, tx, backendID, 1, evidence); err != nil {
		return Backend{}, err
	}
	if err := armAndEnableVerifiedBackend(ctx, tx, backendID, 1, "probe"); err != nil {
		return Backend{}, err
	}
	changed := []string{
		"name", "base_url", "configured_provider", "effective_provider",
		"provider_confidence", "enabled", "credential", "models", "health", "provider_evidence",
	}
	if err := repository.runHook(ctx, tx, Mutation{
		Kind: MutationCreateVerified, BackendID: backendID, Revision: 1,
		ChangedFields: changed, ReasonCode: input.Probe.ReasonCode,
	}); err != nil {
		return Backend{}, err
	}
	return commitAndRead(ctx, tx, backendID, false, "verified Backend creation")
}

// UpdateFromVerifiedProbe commits a probe snapshot together with any proposed
// configuration and credential change.  expectedRevision binds the snapshot
// to the configuration that existed when its network work started.
func (repository *Repository) UpdateFromVerifiedProbe(
	ctx context.Context,
	backendID string,
	expectedRevision int64,
	input UpdateVerifiedBackendInput,
) (Backend, error) {
	models, evidence, observedAt, err := validateVerifiedProbe(input.ConfiguredProvider, input.Probe)
	if err != nil {
		return Backend{}, err
	}
	if err := validateBackendFields(
		input.Name,
		input.BaseURL,
		input.ConfiguredProvider,
		input.Probe.EffectiveProvider,
		input.Probe.ProviderConfidence,
		true,
	); err != nil {
		return Backend{}, err
	}
	credentialMode, envelope, err := repository.prepareCredentialUpdate(backendID, input.Credential)
	if err != nil {
		return Backend{}, err
	}

	tx, current, err := repository.beginMutation(ctx, backendID, expectedRevision)
	if err != nil {
		return Backend{}, err
	}
	defer tx.Rollback()

	if err := current.CheckCredentialDestination(input.BaseURL, credentialMode); err != nil {
		return Backend{}, err
	}
	fields := UpdateBackendInput{
		Name:               input.Name,
		BaseURL:            input.BaseURL,
		ConfiguredProvider: input.ConfiguredProvider,
		EffectiveProvider:  input.Probe.EffectiveProvider,
		ProviderConfidence: input.Probe.ProviderConfidence,
	}
	changed := changedBackendFields(current, fields)
	if !current.Enabled {
		changed = append(changed, "enabled")
	}
	credentialChanged := credentialMode == CredentialReplace ||
		(credentialMode == CredentialClear && current.Credential.Configured)
	if credentialChanged {
		changed = append(changed, "credential")
	}
	if len(changed) == 0 {
		return Backend{}, ErrNoChanges
	}
	probeBoundaryChanged := current.BaseURL != fields.BaseURL ||
		current.ConfiguredProvider != fields.ConfiguredProvider ||
		current.EffectiveProvider != fields.EffectiveProvider || credentialChanged || !current.Enabled
	// A connection/auth/provider change creates a new probe boundary.  Its
	// first snapshot may share a millisecond with the final old-origin
	// snapshot, but it still may not precede that durable watermark.
	if err := rejectStaleDiscovery(ctx, tx, backendID, observedAt, probeBoundaryChanged); err != nil {
		return Backend{}, err
	}

	newRevision := current.Revision + 1
	now := repository.now().UTC().UnixMilli()
	if err := stageBackendRevision(ctx, tx, backendID, expectedRevision, newRevision, fields, now, "probe"); err != nil {
		return Backend{}, err
	}
	if credentialChanged {
		switch credentialMode {
		case CredentialReplace:
			if err := upsertCredential(ctx, tx, backendID, *envelope, now); err != nil {
				return Backend{}, err
			}
		case CredentialClear:
			if _, err := tx.ExecContext(ctx, "DELETE FROM backend_credentials WHERE backend_id = ?", backendID); err != nil {
				return Backend{}, fmt.Errorf("clear Backend credential: %w", err)
			}
		}
	}
	if err := applyModelSnapshot(ctx, tx, repository, backendID, observedAt, models); err != nil {
		return Backend{}, err
	}
	previous, err := readHealthTransitionState(ctx, tx, backendID)
	if err != nil {
		return Backend{}, err
	}
	if err := writeVerifiedHealth(ctx, tx, backendID, newRevision, input.Probe, observedAt, previous, probeBoundaryChanged); err != nil {
		return Backend{}, err
	}
	if err := insertProviderEvidence(ctx, tx, backendID, newRevision, evidence); err != nil {
		return Backend{}, err
	}
	if err := armAndEnableVerifiedBackend(ctx, tx, backendID, newRevision, "probe"); err != nil {
		return Backend{}, err
	}
	changed = append(changed, "models", "health")
	if len(evidence) != 0 {
		changed = append(changed, "provider_evidence")
	}
	if err := repository.runHook(ctx, tx, Mutation{
		Kind: MutationUpdateVerified, BackendID: backendID, Revision: newRevision,
		ChangedFields: changed, ReasonCode: input.Probe.ReasonCode,
	}); err != nil {
		return Backend{}, err
	}
	return commitAndRead(ctx, tx, backendID, false, "verified Backend update")
}

func validateVerifiedProbe(configured Provider, snapshot VerifiedProbeSnapshot) ([]DiscoveredModel, []ProviderEvidence, int64, error) {
	if snapshot.ObservedAt.IsZero() || snapshot.ObservedAt.UTC().UnixMilli() < 0 {
		return nil, nil, 0, fmt.Errorf("%w: verified probe observation time is required", ErrInvalidInput)
	}
	if !validEffectiveProvider(snapshot.EffectiveProvider) || !validConfidence(snapshot.ProviderConfidence) {
		return nil, nil, 0, fmt.Errorf("%w: verified probe provider and confidence are required", ErrInvalidInput)
	}
	if configured != ProviderAuto && snapshot.EffectiveProvider != configured {
		return nil, nil, 0, fmt.Errorf("%w: explicit configured provider must remain effective", ErrInvalidInput)
	}
	if snapshot.HealthState != HealthHealthy && snapshot.HealthState != HealthDegraded {
		return nil, nil, 0, fmt.Errorf("%w: verified probe health must be healthy or degraded", ErrInvalidInput)
	}
	if snapshot.LatencyMillis < 0 || snapshot.LatencyMillis > maximumProbeLatencyMillis {
		return nil, nil, 0, fmt.Errorf("%w: verified probe latency is outside the supported range", ErrInvalidInput)
	}
	if (snapshot.HealthState == HealthHealthy && snapshot.ReasonCode != ReasonProbeOK) ||
		(snapshot.HealthState == HealthDegraded && snapshot.ReasonCode != ReasonOverloaded) {
		return nil, nil, 0, fmt.Errorf("%w: verified probe health and reason are inconsistent", ErrInvalidInput)
	}
	if !snapshot.Models.Complete {
		return nil, nil, 0, ErrIncompleteModelSnapshot
	}
	models, err := validateModelSnapshot(snapshot.Models.Models)
	if err != nil {
		return nil, nil, 0, err
	}
	evidence, err := validateProviderEvidence(configured, snapshot)
	if err != nil {
		return nil, nil, 0, err
	}
	return models, evidence, snapshot.ObservedAt.UTC().UnixMilli(), nil
}

func (repository *Repository) prepareCredentialUpdate(
	backendID string,
	input CredentialUpdate,
) (CredentialUpdateMode, *credentialEnvelope, error) {
	mode := input.Mode
	if mode == "" {
		mode = CredentialPreserve
	}
	switch mode {
	case CredentialPreserve, CredentialClear:
		if len(input.Secret) != 0 {
			return "", nil, fmt.Errorf("%w: credential preserve/clear must not contain a secret", ErrInvalidInput)
		}
		return mode, nil, nil
	case CredentialReplace:
		credential := BearerCredential(input.Secret)
		if err := validateCredential(credential); err != nil {
			return "", nil, err
		}
		secret := append([]byte(nil), input.Secret...)
		defer clearBytes(secret)
		envelope, err := repository.cipher.encrypt(backendID, CredentialBearer, secret)
		if err != nil {
			return "", nil, fmt.Errorf("encrypt Backend credential: %w", err)
		}
		return mode, &envelope, nil
	default:
		return "", nil, fmt.Errorf("%w: unsupported credential update mode", ErrInvalidInput)
	}
}

func writeVerifiedHealth(
	ctx context.Context,
	tx *sql.Tx,
	backendID string,
	revision int64,
	snapshot VerifiedProbeSnapshot,
	observedAt int64,
	previous healthTransitionState,
	resetLastSuccess bool,
) error {
	next := healthTransitionState{health: snapshot.HealthState, circuit: CircuitClosed}
	result, err := tx.ExecContext(ctx, `
UPDATE backend_health SET
    health_state = ?, circuit_state = 'closed', consecutive_failures = 0,
    consecutive_successes = 0, last_probe_at = ?,
    last_success_at = CASE
        WHEN ? = 'healthy' THEN ?
        WHEN ? THEN NULL
        ELSE last_success_at
    END,
    last_latency_ms = ?, last_reason_code = ?, circuit_open_until = NULL,
    backend_revision = ?, state_version = state_version + 1,
    updated_at = MAX(updated_at, ?), last_discovery_at = ?
WHERE backend_id = ?`,
		next.health, observedAt, next.health, observedAt, resetLastSuccess,
		snapshot.LatencyMillis, snapshot.ReasonCode,
		revision, observedAt, observedAt, backendID)
	if err != nil {
		return fmt.Errorf("write verified Backend health: %w", err)
	}
	if err := requireOneRow(result); err != nil {
		return fmt.Errorf("write verified Backend health: %w", err)
	}
	return appendHealthTransitionIfChanged(
		ctx, tx, backendID, previous, next, snapshot.ReasonCode, observedAt, revision,
	)
}

func rejectStaleDiscovery(
	ctx context.Context,
	tx *sql.Tx,
	backendID string,
	observedAt int64,
	allowEqualAtNewProbeBoundary bool,
) error {
	var watermark sql.NullInt64
	if err := tx.QueryRowContext(ctx, `
SELECT last_discovery_at FROM backend_health WHERE backend_id = ?`, backendID).Scan(&watermark); err != nil {
		return fmt.Errorf("read Backend discovery watermark: %w", err)
	}
	if watermark.Valid && (observedAt < watermark.Int64 ||
		(observedAt == watermark.Int64 && !allowEqualAtNewProbeBoundary)) {
		return ErrStaleProbeResult
	}
	return nil
}
