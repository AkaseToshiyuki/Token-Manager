package metering

import (
	"context"
	"fmt"
	"time"
)

// Overview contains aggregate values only; no resource identities or secrets.
type Overview struct {
	GeneratedAt         int64        `json:"generated_at"`
	From                int64        `json:"from"`
	To                  int64        `json:"to"`
	Backends            int64        `json:"backends"`
	HealthyBackends     int64        `json:"healthy_backends"`
	LogicalModels       int64        `json:"logical_models"`
	ActiveKeys          int64        `json:"active_keys"`
	UnresolvedIncidents int64        `json:"unresolved_incidents"`
	Usage               UsageMetrics `json:"usage"`
}

func (repository *Repository) QueryOverview(ctx context.Context) (Overview, error) {
	if repository == nil || repository.db == nil || repository.now == nil || ctx == nil {
		return Overview{}, ErrInvalidInput
	}
	now := repository.now().UTC()
	from := now.Add(-24 * time.Hour)
	result := Overview{GeneratedAt: now.UnixMilli(), From: from.UnixMilli(), To: now.UnixMilli()}
	err := repository.db.QueryRowContext(ctx, `SELECT
	 (SELECT COUNT(*) FROM backends WHERE archived_at IS NULL),
	 (SELECT COUNT(*) FROM backends b JOIN backend_health h ON h.backend_id = b.id
	  WHERE b.archived_at IS NULL AND b.enabled = 1 AND h.health_state = 'healthy'
	    AND h.circuit_state = 'closed' AND h.backend_revision = b.revision),
	 (SELECT COUNT(*) FROM logical_models WHERE archived_at IS NULL),
	 (SELECT COUNT(*) FROM api_keys WHERE status = 'active' AND paused=0 AND (expires_at IS NULL OR expires_at > ?)),
	 (SELECT COUNT(*) FROM alert_incidents WHERE status IN ('open', 'acknowledged'))`, now.UnixMilli()).Scan(
		&result.Backends, &result.HealthyBackends, &result.LogicalModels, &result.ActiveKeys, &result.UnresolvedIncidents,
	)
	if err != nil {
		return Overview{}, fmt.Errorf("query overview counts: %w", err)
	}
	result.Usage, err = queryLogicalUsageMetrics(ctx, repository.db,
		" FROM logical_requests lr WHERE lr.accepted_at >= ? AND lr.accepted_at < ?", result.From, result.To)
	if err != nil {
		return Overview{}, err
	}
	return result, nil
}
