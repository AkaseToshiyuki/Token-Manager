package catalog

import (
	"context"
	"time"
)

// PerformanceResource is the public identity and current routing state for the owner dashboard.
type PerformanceResource struct {
	CachedInput  int64  `json:"cached_input_tokens"`
	Slots        int    `json:"slots"`
	Kind         string `json:"kind"`
	ID           string `json:"id"`
	Name         string `json:"name"`
	State        string `json:"state"`
	RPM          int64  `json:"rpm"`
	InputTokens  int64  `json:"input_tokens"`
	OutputTokens int64  `json:"output_tokens"`
}

// PerformanceResources includes idle and disabled resources. Indexed time ranges keep the
// last-minute arrival counts independent of the size of historical request data.
func (repository *Repository) PerformanceResources(ctx context.Context, now time.Time) ([]PerformanceResource, error) {
	rows, err := repository.db.QueryContext(ctx, `
 WITH routes AS (
 SELECT rt.logical_model_id, COUNT(*) total,
 SUM(CASE WHEN rt.enabled=1 AND p.availability='available' AND b.enabled=1
 AND b.archived_at IS NULL AND b.verified_revision=b.revision AND h.backend_revision=b.revision
 AND h.health_state IN ('healthy','degraded') AND h.circuit_state='closed' THEN 1 ELSE 0 END) ready,
 SUM(CASE WHEN h.health_state='healthy' AND rt.enabled=1 THEN 1 ELSE 0 END) healthy
 FROM route_targets rt JOIN physical_models p ON p.id=rt.physical_model_id
 JOIN backends b ON b.id=p.backend_id LEFT JOIN backend_health h ON h.backend_id=b.id
 WHERE rt.enabled=1 GROUP BY rt.logical_model_id),
 capacity AS (
 SELECT p.backend_id,p.id,MAX(
 MAX(CASE WHEN rt.auto_concurrency=1 THEN `+effectiveConcurrencySQL+` ELSE 0 END),
 SUM(CASE WHEN rt.auto_concurrency=0 THEN rt.max_concurrency ELSE 0 END)) slots
 FROM route_targets rt JOIN logical_models l ON l.id=rt.logical_model_id
 JOIN physical_models p ON p.id=rt.physical_model_id JOIN backends b ON b.id=p.backend_id
 WHERE rt.enabled=1 AND l.enabled=1 AND l.archived_at IS NULL AND b.enabled=1 AND p.availability='available'
 GROUP BY p.backend_id,p.id),
 traffic AS MATERIALIZED (
 SELECT logical_model_id,backend_id,SUM(input_tokens) input,SUM(output_tokens) output,SUM(cached_input_tokens) cached
 FROM usage_records WHERE recorded_at>?1 AND recorded_at<=?2 GROUP BY logical_model_id,backend_id),
 by_route AS (SELECT logical_model_id,SUM(input) input,SUM(output) output,SUM(cached) cached FROM traffic GROUP BY logical_model_id),
 by_backend AS (SELECT backend_id,SUM(input) input,SUM(output) output,SUM(cached) cached FROM traffic GROUP BY backend_id)
 SELECT 'route' kind,l.id,l.name,CASE WHEN l.enabled=0 THEN 'disabled'
 WHEN coalesce(r.ready,0)=0 THEN 'unavailable' WHEN r.ready<r.total OR r.healthy<r.ready THEN 'degraded' ELSE 'healthy' END,
 (SELECT count(*) FROM logical_requests q WHERE q.logical_model_id=l.id AND q.accepted_at>?1 AND q.accepted_at<=?2),coalesce(u.input,0),coalesce(u.output,0),coalesce(u.cached,0),0
 FROM logical_models l LEFT JOIN by_route u ON u.logical_model_id=l.id LEFT JOIN routes r ON r.logical_model_id=l.id WHERE l.archived_at IS NULL
 UNION ALL
 SELECT 'backend',b.id,b.name,CASE WHEN b.enabled=0 THEN 'disabled'
 WHEN h.backend_revision IS NULL OR h.backend_revision<>b.revision THEN 'unknown'
 WHEN h.circuit_state<>'closed' THEN 'unavailable' ELSE h.health_state END,
 (SELECT count(*) FROM backend_attempts a WHERE a.backend_id=b.id AND a.started_at>?1 AND a.started_at<=?2),coalesce(u.input,0),coalesce(u.output,0),coalesce(u.cached,0),coalesce(c.slots,0)
 FROM backends b LEFT JOIN (SELECT backend_id,SUM(slots) slots FROM capacity GROUP BY backend_id) c ON c.backend_id=b.id LEFT JOIN by_backend u ON u.backend_id=b.id LEFT JOIN backend_health h ON h.backend_id=b.id WHERE b.archived_at IS NULL
 ORDER BY kind DESC,3 COLLATE NOCASE,2`, now.Add(-time.Minute).UnixMilli(), now.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []PerformanceResource{}
	for rows.Next() {
		var v PerformanceResource
		if err := rows.Scan(&v.Kind, &v.ID, &v.Name, &v.State, &v.RPM, &v.InputTokens, &v.OutputTokens, &v.CachedInput, &v.Slots); err != nil {
			return nil, err
		}
		list = append(list, v)
	}
	return list, rows.Err()
}
