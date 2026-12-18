package catalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

const maximumModelsPerSnapshot = 10_000

// ReconcileModels applies only a complete, successfully parsed model
// snapshot. An incomplete result is rejected before a transaction starts, so
// timeout, cancellation, oversized, duplicate, and malformed results cannot
// alter the last successful availability state.
func (repository *Repository) ReconcileModels(
	ctx context.Context,
	backendID string,
	backendRevision int64,
	observedAt time.Time,
	result ModelDiscoveryResult,
) error {
	if !result.Complete {
		return ErrIncompleteModelSnapshot
	}
	if strings.TrimSpace(backendID) == "" || backendRevision < 1 || observedAt.IsZero() {
		return fmt.Errorf("%w: Backend id, revision, and observation time are required", ErrInvalidInput)
	}
	observedMillis := observedAt.UTC().UnixMilli()
	if observedMillis < 0 {
		return fmt.Errorf("%w: observation time must not precede the Unix epoch", ErrInvalidInput)
	}
	models, err := validateModelSnapshot(result.Models)
	if err != nil {
		return err
	}
	tx, err := repository.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin model reconciliation: %w", err)
	}
	defer tx.Rollback()
	backend, err := backendByID(ctx, tx, backendID, false)
	if err != nil {
		return err
	}
	if backend.Revision != backendRevision {
		return ErrStaleProbeResult
	}
	if !backend.Enabled || backend.VerifiedRevision != backend.Revision {
		return ErrBackendNotEnabled
	}
	if err := rejectStaleDiscovery(ctx, tx, backendID, observedMillis, false); err != nil {
		return err
	}
	if err := applyModelSnapshot(ctx, tx, repository, backendID, observedMillis, models); err != nil {
		return err
	}
	update, err := tx.ExecContext(ctx, `
UPDATE backend_health SET last_discovery_at = ?, updated_at = ?
WHERE backend_id = ? AND backend_revision = ?`,
		observedMillis, repository.now().UTC().UnixMilli(), backendID, backendRevision)
	if err != nil {
		return fmt.Errorf("advance Backend discovery watermark: %w", err)
	}
	if err := requireOneRow(update); err != nil {
		return ErrStaleProbeResult
	}
	if err := repository.runHook(ctx, tx, Mutation{
		Kind: MutationReconcileModels, BackendID: backendID, Revision: backendRevision, ChangedFields: []string{"models"},
	}); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit model reconciliation: %w", err)
	}
	return nil
}

func applyModelSnapshot(
	ctx context.Context,
	tx *sql.Tx,
	repository *Repository,
	backendID string,
	observedMillis int64,
	models []DiscoveredModel,
) error {
	if _, err := tx.ExecContext(ctx, `
UPDATE physical_models SET
    availability = 'unavailable',
    unavailable_since = CASE
        WHEN availability = 'available' THEN ?
        ELSE unavailable_since
    END
WHERE backend_id = ? AND availability = 'available'`, observedMillis, backendID); err != nil {
		return fmt.Errorf("mark missing physical models unavailable: %w", err)
	}
	for _, model := range models {
		modelID, err := repository.newID()
		if err != nil {
			return fmt.Errorf("generate PhysicalModel id: %w", err)
		}
		if strings.TrimSpace(modelID) == "" {
			return fmt.Errorf("%w: generated PhysicalModel id is empty", ErrInvalidInput)
		}
		_, err = tx.ExecContext(ctx, `
INSERT INTO physical_models (
    id, backend_id, upstream_model_id, owned_by, availability,
    first_seen_at, last_seen_at, unavailable_since, metadata_json
) VALUES (?, ?, ?, ?, 'available', ?, ?, NULL, ?)
ON CONFLICT(backend_id, upstream_model_id) DO UPDATE SET
    owned_by = excluded.owned_by,
    availability = 'available',
    last_seen_at = excluded.last_seen_at,
    unavailable_since = NULL,
    metadata_json = excluded.metadata_json`,
			modelID, backendID, model.UpstreamModelID, model.OwnedBy,
			observedMillis, observedMillis, model.MetadataJSON)
		if err != nil {
			return fmt.Errorf("reconcile PhysicalModel: %w", err)
		}
	}
	// Only the rows not refreshed by the complete snapshot remain marked.
	if _, err := tx.ExecContext(ctx, `DELETE FROM physical_models WHERE backend_id = ? AND availability = 'unavailable'`, backendID); err != nil {
		return fmt.Errorf("remove retired physical models: %w", err)
	}
	return nil
}

func (repository *Repository) ListModels(ctx context.Context, backendID string) ([]PhysicalModel, error) {
	if strings.TrimSpace(backendID) == "" {
		return nil, fmt.Errorf("%w: Backend id must not be empty", ErrInvalidInput)
	}
	if _, err := repository.Get(ctx, backendID); err != nil {
		return nil, err
	}
	rows, err := repository.db.QueryContext(ctx, `
SELECT
    p.id, p.backend_id, p.upstream_model_id, p.owned_by, p.availability,
    p.first_seen_at, p.last_seen_at, p.unavailable_since, p.metadata_json, `+detectedConcurrencySQL+`
FROM physical_models AS p
JOIN backends AS b ON b.id = p.backend_id
WHERE p.backend_id = ? AND b.archived_at IS NULL
ORDER BY p.upstream_model_id COLLATE BINARY`, backendID)
	if err != nil {
		return nil, fmt.Errorf("list PhysicalModels: %w", err)
	}
	defer rows.Close()
	models := make([]PhysicalModel, 0)
	for rows.Next() {
		model, err := scanPhysicalModel(rows)
		if err != nil {
			return nil, fmt.Errorf("scan PhysicalModel: %w", err)
		}
		models = append(models, model)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate PhysicalModels: %w", err)
	}
	return models, nil
}

func (repository *Repository) ListModelsPage(
	ctx context.Context,
	backendID string,
	limit int,
	after *ModelCursor,
) (ModelPage, error) {
	if strings.TrimSpace(backendID) == "" || limit < 1 || limit > 200 {
		return ModelPage{}, fmt.Errorf("%w: invalid model page", ErrInvalidInput)
	}
	if after != nil && (len(after.UpstreamModelID) == 0 || len(after.UpstreamModelID) > 512 ||
		len(after.ID) == 0 || len(after.ID) > 128) {
		return ModelPage{}, fmt.Errorf("%w: invalid model cursor", ErrInvalidInput)
	}
	if _, err := repository.Get(ctx, backendID); err != nil {
		return ModelPage{}, err
	}
	query := `
SELECT
    p.id, p.backend_id, p.upstream_model_id, p.owned_by, p.availability,
    p.first_seen_at, p.last_seen_at, p.unavailable_since, p.metadata_json, ` + detectedConcurrencySQL + `
FROM physical_models AS p
JOIN backends AS b ON b.id = p.backend_id
WHERE p.backend_id = ? AND b.archived_at IS NULL`
	arguments := []any{backendID}
	if after != nil {
		query += ` AND (
    p.upstream_model_id COLLATE BINARY > ? OR
    (p.upstream_model_id = ? COLLATE BINARY AND p.id > ? COLLATE BINARY)
)`
		arguments = append(arguments, after.UpstreamModelID, after.UpstreamModelID, after.ID)
	}
	query += ` ORDER BY p.upstream_model_id COLLATE BINARY, p.id COLLATE BINARY LIMIT ?`
	arguments = append(arguments, limit+1)
	rows, err := repository.db.QueryContext(ctx, query, arguments...)
	if err != nil {
		return ModelPage{}, fmt.Errorf("list PhysicalModel page: %w", err)
	}
	defer rows.Close()
	items := make([]PhysicalModel, 0, limit+1)
	for rows.Next() {
		model, err := scanPhysicalModel(rows)
		if err != nil {
			return ModelPage{}, fmt.Errorf("scan PhysicalModel page: %w", err)
		}
		items = append(items, model)
	}
	if err := rows.Err(); err != nil {
		return ModelPage{}, fmt.Errorf("iterate PhysicalModel page: %w", err)
	}
	page := ModelPage{Items: items}
	if len(items) > limit {
		last := items[limit-1]
		page.Items = items[:limit]
		page.NextCursor = &ModelCursor{UpstreamModelID: last.UpstreamModelID, ID: last.ID}
	}
	return page, nil
}

func (repository *Repository) GetModelSummary(ctx context.Context, backendID string) (ModelSummary, error) {
	if strings.TrimSpace(backendID) == "" {
		return ModelSummary{}, fmt.Errorf("%w: Backend id must not be empty", ErrInvalidInput)
	}
	if _, err := repository.Get(ctx, backendID); err != nil {
		return ModelSummary{}, err
	}
	var summary ModelSummary
	if err := repository.db.QueryRowContext(ctx, `
SELECT
    COALESCE(SUM(CASE WHEN availability = 'available' THEN 1 ELSE 0 END), 0),
    COALESCE(SUM(CASE WHEN availability = 'unavailable' THEN 1 ELSE 0 END), 0)
FROM physical_models WHERE backend_id = ?`, backendID).Scan(
		&summary.Available, &summary.Unavailable,
	); err != nil {
		return ModelSummary{}, fmt.Errorf("summarize PhysicalModels: %w", err)
	}
	return summary, nil
}

func validateModelSnapshot(input []DiscoveredModel) ([]DiscoveredModel, error) {
	if len(input) > maximumModelsPerSnapshot {
		return nil, fmt.Errorf("%w: model snapshot exceeds %d entries", ErrInvalidInput, maximumModelsPerSnapshot)
	}
	models := make([]DiscoveredModel, len(input))
	seen := make(map[string]struct{}, len(input))
	for index, model := range input {
		if len(model.UpstreamModelID) == 0 || len(model.UpstreamModelID) > 512 {
			return nil, fmt.Errorf("%w: upstream model id must contain 1-512 bytes", ErrInvalidInput)
		}
		if _, duplicate := seen[model.UpstreamModelID]; duplicate {
			return nil, fmt.Errorf("%w: duplicate upstream model id", ErrInvalidInput)
		}
		seen[model.UpstreamModelID] = struct{}{}
		if len(model.OwnedBy) > 256 {
			return nil, fmt.Errorf("%w: owned_by exceeds 256 bytes", ErrInvalidInput)
		}
		if model.MetadataJSON == "" {
			model.MetadataJSON = "{}"
		}
		if len(model.MetadataJSON) > 4096 || !json.Valid([]byte(model.MetadataJSON)) {
			return nil, fmt.Errorf("%w: metadata_json must be valid JSON no larger than 4096 bytes", ErrInvalidInput)
		}
		var metadata map[string]any
		if err := json.Unmarshal([]byte(model.MetadataJSON), &metadata); err != nil || metadata == nil {
			return nil, fmt.Errorf("%w: metadata_json must be a JSON object", ErrInvalidInput)
		}
		models[index] = model
	}
	return models, nil
}

type modelRowScanner interface {
	Scan(...any) error
}

func scanPhysicalModel(scanner modelRowScanner) (PhysicalModel, error) {
	var model PhysicalModel
	var unavailableSince sql.NullInt64
	if err := scanner.Scan(
		&model.ID, &model.BackendID, &model.UpstreamModelID, &model.OwnedBy,
		&model.Availability, &model.FirstSeenAt, &model.LastSeenAt,
		&unavailableSince, &model.MetadataJSON, &model.DetectedConcurrency,
	); err != nil {
		return PhysicalModel{}, err
	}
	if unavailableSince.Valid {
		model.UnavailableSince = &unavailableSince.Int64
	}
	return model, nil
}
