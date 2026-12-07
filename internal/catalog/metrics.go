package catalog

import (
	"context"
	"encoding/json"
)

// MetricsTargets returns verified exporter endpoints explicitly shared with model grantees.
// Health is intentionally not a filter: operators need to scrape under load too.
func (r *Repository) MetricsTargets(ctx context.Context, grants, shared []string, selected string) ([]DispatchTarget, error) {
	if len(grants) == 0 || len(shared) == 0 {
		return nil, nil
	}
	modelIDs, _ := json.Marshal(grants)
	backendIDs, _ := json.Marshal(shared)
	rows, err := r.db.QueryContext(ctx, `
SELECT DISTINCT b.id,b.revision,b.base_url FROM backends b
JOIN physical_models p ON p.backend_id=b.id
JOIN route_targets rt ON rt.physical_model_id=p.id
JOIN logical_models lm ON lm.id=rt.logical_model_id
WHERE b.id IN (SELECT value FROM json_each(?))
  AND lm.id IN (SELECT value FROM json_each(?))
  AND (?='' OR b.id=?) AND b.enabled=1 AND b.archived_at IS NULL
  AND b.revision=b.verified_revision AND b.effective_provider='vllm'
  AND p.availability='available' AND rt.enabled=1 AND lm.enabled=1 AND lm.archived_at IS NULL
ORDER BY b.id LIMIT 2`, string(backendIDs), string(modelIDs), selected, selected)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var targets []DispatchTarget
	for rows.Next() {
		var t DispatchTarget
		if err := rows.Scan(&t.BackendID, &t.BackendRevision, &t.BaseURL); err != nil {
			return nil, err
		}
		targets = append(targets, t)
	}
	return targets, rows.Err()
}
