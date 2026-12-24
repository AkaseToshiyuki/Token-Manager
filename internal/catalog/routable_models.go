package catalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path"
	"strings"
)

// ListRoutableLogicalModels returns only granted LogicalModels with at least
// one target that is safe to route right now. The entire eligibility decision
// is evaluated in one SQLite read snapshot.
func (repository *Repository) ListRoutableLogicalModels(
	ctx context.Context,
	logicalModelIDs []string,
) ([]RoutableLogicalModel, error) {
	if len(logicalModelIDs) == 0 {
		return []RoutableLogicalModel{}, nil
	}
	if len(logicalModelIDs) > maximumLogicalModels {
		return nil, fmt.Errorf("%w: too many LogicalModel grants", ErrInvalidInput)
	}
	seen := make(map[string]struct{}, len(logicalModelIDs))
	arguments := make([]any, len(logicalModelIDs))
	for index, logicalModelID := range logicalModelIDs {
		if strings.TrimSpace(logicalModelID) == "" || len(logicalModelID) > 128 {
			return nil, fmt.Errorf("%w: LogicalModel grant id is invalid", ErrInvalidInput)
		}
		if _, duplicate := seen[logicalModelID]; duplicate {
			return nil, fmt.Errorf("%w: duplicate LogicalModel grant", ErrInvalidInput)
		}
		seen[logicalModelID] = struct{}{}
		arguments[index] = logicalModelID
	}

	tx, err := repository.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("begin routable LogicalModel list: %w", err)
	}
	defer tx.Rollback()
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(arguments)), ",")
	// MIN ignores NULLs. Map every unusable or legacy capacity to zero so a
	// single unknown target suppresses the advertised limit for the group.
	query := `
SELECT lm.id, lm.name, lm.created_at,
       MIN(CASE WHEN NOT json_valid(p.metadata_json) THEN 0
                WHEN json_type(p.metadata_json, '$.runtime_context_window.value') = 'integer'
                 AND json_extract(p.metadata_json, '$.runtime_context_window.value') BETWEEN 1 AND 2147483647
                 AND json_extract(p.metadata_json, '$.runtime_context_window.confidence') = 'high'
                 AND ((b.effective_provider IN ('vllm','sglang') AND json_extract(p.metadata_json, '$.runtime_context_window.source') = 'models_max_model_len')
                   OR (b.effective_provider = 'ollama' AND json_extract(p.metadata_json, '$.runtime_context_window.source') = 'ollama_loaded_context')
                   OR (b.effective_provider = 'lmstudio' AND json_extract(p.metadata_json, '$.runtime_context_window.source') = 'lmstudio_loaded_context')
                   OR (b.effective_provider = 'llama_cpp' AND json_extract(p.metadata_json, '$.runtime_context_window.source') = 'llama_props_slot_n_ctx'))
                THEN json_extract(p.metadata_json, '$.runtime_context_window.value')
                ELSE 0 END),
        ` + allTargetsSupport("vision") + `,
        ` + allTargetsSupport("video") + `,
        json_group_array(CASE WHEN b.effective_provider = 'vllm' THEN p.upstream_model_id ELSE '' END)
FROM logical_models AS lm
JOIN route_targets AS rt ON rt.logical_model_id = lm.id
JOIN physical_models AS p ON p.id = rt.physical_model_id
JOIN backends AS b ON b.id = p.backend_id
JOIN backend_health AS h ON h.backend_id = b.id
WHERE lm.id IN (` + placeholders + `)
  AND lm.archived_at IS NULL
  AND lm.enabled = 1
  AND rt.enabled = 1
  AND p.availability = 'available'
  AND b.archived_at IS NULL
  AND b.enabled = 1
  AND b.verified_revision = b.revision
  AND h.backend_revision = b.revision
  AND h.health_state IN ('healthy', 'degraded')
  AND h.circuit_state = 'closed'
GROUP BY lm.id
ORDER BY lm.name COLLATE BINARY
LIMIT ?`
	arguments = append(arguments, maximumLogicalModels+1)
	rows, err := tx.QueryContext(ctx, query, arguments...)
	if err != nil {
		return nil, fmt.Errorf("list routable LogicalModels: %w", err)
	}
	defer rows.Close()
	models := make([]RoutableLogicalModel, 0)
	for rows.Next() {
		var model RoutableLogicalModel
		var targetIDs []byte
		if err := rows.Scan(&model.ID, &model.Name, &model.CreatedAt, &model.ContextLength, &model.SupportsVision, &model.SupportsVideo, &targetIDs); err != nil {
			return nil, fmt.Errorf("scan routable LogicalModel: %w", err)
		}
		// Keep physical names inside this snapshot. A non-vLLM target
		// contributes an empty name and suppresses the full level list.
		var ids []string
		if err := json.Unmarshal(targetIDs, &ids); err != nil {
			return nil, fmt.Errorf("read effort capabilities: %w", err)
		}
		model.FullReasoningEffort = len(ids) > 0
		for _, id := range ids {
			if !IsDeepSeek41Flash(id) {
				model.FullReasoningEffort = false
				break
			}
		}
		models = append(models, model)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate routable LogicalModels: %w", err)
	}
	if len(models) > maximumLogicalModels {
		return nil, fmt.Errorf("%w: routable LogicalModel limit exceeded", ErrLogicalModelConflict)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit routable LogicalModel list: %w", err)
	}
	return models, nil
}

// Only literal capability names from the discovery query are used here.
func allTargetsSupport(capability string) string {
	return fmt.Sprintf(`MIN(CASE WHEN NOT json_valid(rt.policy) THEN 0
                WHEN json_type(rt.policy, '$.capabilities.%[1]s') IS NOT NULL
                  THEN json_type(rt.policy, '$.capabilities.%[1]s') = 'true'
                WHEN json_valid(p.metadata_json)
                  THEN COALESCE(json_extract(p.metadata_json, '$.capabilities.%[1]s.state') = 'supported', 0)
                ELSE 0 END)`, capability)
}

// IsDeepSeek41Flash matches the physical family used for discovery and dispatch.
func IsDeepSeek41Flash(modelID string) bool {
	name := strings.ToLower(path.Base(modelID))
	const family = "deepseek-v4.1-flash"
	return name == family || strings.HasPrefix(name, family+"-")
}
