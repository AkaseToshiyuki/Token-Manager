package metering

import (
	"context"
	"fmt"
	"time"
)

// UsageTotals returns the persistent admission baseline for one API Key and
// accepted-at UTC half-open window. Requests without trusted usage count as
// requests and retain their persisted admission budget after dispatch.
func (repository *Repository) UsageTotals(
	ctx context.Context,
	apiKeyID string,
	from, to time.Time,
) (int64, int64, error) {
	if repository == nil || repository.db == nil || ctx == nil || !validID(apiKeyID) ||
		from.IsZero() || to.IsZero() || from.UnixMilli() < 0 || !from.Before(to) {
		return 0, 0, ErrInvalidInput
	}
	var requests, tokens int64
	if err := repository.db.QueryRowContext(ctx, `
SELECT COUNT(*), COALESCE(SUM(COALESCE(quota_charge_tokens, total_tokens, quota_reserved_tokens)), 0)
FROM logical_requests
WHERE api_key_id = ? AND accepted_at >= ? AND accepted_at < ?`,
		apiKeyID, from.UTC().UnixMilli(), to.UTC().UnixMilli(),
	).Scan(&requests, &tokens); err != nil {
		return 0, 0, fmt.Errorf("read API Key usage baseline: %w", err)
	}
	if requests < 0 || tokens < 0 {
		return 0, 0, ErrInvalidInput
	}
	return requests, tokens, nil
}
