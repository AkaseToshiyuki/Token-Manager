package catalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// GetDispatchModel resolves an authorized stable model name and its current
// usable targets in one read transaction. Unauthorized and absent names are
// deliberately indistinguishable.
func (repository *Repository) GetDispatchModel(
	ctx context.Context,
	logicalModelName string,
	logicalModelGrants []string,
) (DispatchModel, error) {
	if err := validateLogicalModelName(logicalModelName); err != nil {
		return DispatchModel{}, ErrLogicalModelNotFound
	}
	if len(logicalModelGrants) == 0 {
		return DispatchModel{}, ErrLogicalModelNotFound
	}
	if len(logicalModelGrants) > maximumLogicalModels {
		return DispatchModel{}, fmt.Errorf("%w: too many LogicalModel grants", ErrInvalidInput)
	}
	seen := make(map[string]struct{}, len(logicalModelGrants))
	arguments := make([]any, 0, len(logicalModelGrants)+1)
	arguments = append(arguments, logicalModelName)
	for _, grant := range logicalModelGrants {
		if strings.TrimSpace(grant) == "" || grant != strings.TrimSpace(grant) || len(grant) > 128 {
			return DispatchModel{}, fmt.Errorf("%w: LogicalModel grant id is invalid", ErrInvalidInput)
		}
		if _, duplicate := seen[grant]; duplicate {
			return DispatchModel{}, fmt.Errorf("%w: duplicate LogicalModel grant", ErrInvalidInput)
		}
		seen[grant] = struct{}{}
		arguments = append(arguments, grant)
	}

	tx, err := repository.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return DispatchModel{}, fmt.Errorf("begin dispatch model read: %w", err)
	}
	defer tx.Rollback()
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(logicalModelGrants)), ",")
	var model DispatchModel
	var rules string
	err = tx.QueryRowContext(ctx, `
SELECT id, name, revision, routing_rules
FROM logical_models
WHERE name = ? AND id IN (`+placeholders+`)
  AND archived_at IS NULL AND enabled = 1`, arguments...).Scan(
		&model.ID, &model.Name, &model.Revision, &rules,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return DispatchModel{}, ErrLogicalModelNotFound
	}
	if err != nil {
		return DispatchModel{}, fmt.Errorf("resolve dispatch LogicalModel: %w", err)
	}

	if rules != "[]" {
		if err := json.Unmarshal([]byte(rules), &model.Rules); err != nil {
			return DispatchModel{}, err
		}
	}
	rows, err := tx.QueryContext(ctx, `
SELECT
    p.id, b.id, b.revision, b.base_url, p.upstream_model_id, COALESCE(b.effective_provider,''),
    CASE WHEN ? THEN rt.policy ELSE '' END, CASE WHEN ? OR b.effective_provider='llama_cpp' THEN p.metadata_json ELSE '' END, rt.weight, rt.auto_concurrency, `+effectiveConcurrencySQL+`
FROM route_targets AS rt
JOIN physical_models AS p ON p.id = rt.physical_model_id
JOIN backends AS b ON b.id = p.backend_id
JOIN backend_health AS h ON h.backend_id = b.id
WHERE rt.logical_model_id = ?
  AND rt.enabled = 1
  AND p.availability = 'available'
  AND b.archived_at IS NULL
  AND b.enabled = 1
  AND b.verified_revision = b.revision
  AND h.backend_revision = b.revision
  AND h.health_state IN ('healthy', 'degraded')
  AND h.circuit_state = 'closed'
ORDER BY p.id COLLATE BINARY`, len(model.Rules) > 0, len(model.Rules) > 0, model.ID)
	if err != nil {
		return DispatchModel{}, fmt.Errorf("list dispatch targets: %w", err)
	}
	defer rows.Close()
	model.Targets = make([]DispatchTarget, 0)
	for rows.Next() {
		var target DispatchTarget
		if err := rows.Scan(
			&target.PhysicalModelID, &target.BackendID, &target.BackendRevision,
			&target.BaseURL, &target.UpstreamModelID, &target.Provider, &target.PolicyJSON, &target.MetadataJSON, &target.Weight, &target.AutoConcurrency, &target.MaxConcurrency,
		); err != nil {
			return DispatchModel{}, fmt.Errorf("scan dispatch target: %w", err)
		}
		model.Targets = append(model.Targets, target)
	}
	if err := rows.Err(); err != nil {
		return DispatchModel{}, fmt.Errorf("iterate dispatch targets: %w", err)
	}
	if len(model.Targets) == 0 {
		return DispatchModel{}, ErrLogicalModelUnavailable
	}
	if err := tx.Commit(); err != nil {
		return DispatchModel{}, fmt.Errorf("commit dispatch model read: %w", err)
	}
	return model, nil
}
