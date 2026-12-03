package catalog

import (
	"context"
	"fmt"
	"strings"
)

func (repository *Repository) ListHealthEvents(
	ctx context.Context,
	backendID string,
	limit int,
	beforeID int64,
) (HealthEventPage, error) {
	if strings.TrimSpace(backendID) == "" || limit < 1 || limit > 200 || beforeID < 0 {
		return HealthEventPage{}, fmt.Errorf("%w: invalid health event page", ErrInvalidInput)
	}
	if _, err := repository.Get(ctx, backendID); err != nil {
		return HealthEventPage{}, err
	}
	query := `
SELECT id, backend_id, previous_health_state, health_state,
       previous_circuit_state, circuit_state, reason_code,
       observed_at, backend_revision
FROM backend_health_events
WHERE backend_id = ? AND alert_mode<=0`
	arguments := []any{backendID}
	if beforeID > 0 {
		query += ` AND id < ?`
		arguments = append(arguments, beforeID)
	}
	query += ` ORDER BY id DESC LIMIT ?`
	arguments = append(arguments, limit+1)
	rows, err := repository.db.QueryContext(ctx, query, arguments...)
	if err != nil {
		return HealthEventPage{}, fmt.Errorf("list Backend health events: %w", err)
	}
	defer rows.Close()
	items := make([]HealthEvent, 0, limit+1)
	for rows.Next() {
		var event HealthEvent
		if err := rows.Scan(
			&event.ID, &event.BackendID, &event.PreviousHealthState, &event.HealthState,
			&event.PreviousCircuitState, &event.CircuitState, &event.ReasonCode,
			&event.ObservedAt, &event.BackendRevision,
		); err != nil {
			return HealthEventPage{}, fmt.Errorf("scan Backend health event: %w", err)
		}
		items = append(items, event)
	}
	if err := rows.Err(); err != nil {
		return HealthEventPage{}, fmt.Errorf("iterate Backend health events: %w", err)
	}
	page := HealthEventPage{Items: items}
	if len(items) > limit {
		next := items[limit-1].ID
		page.Items = items[:limit]
		page.NextBeforeID = &next
	}
	return page, nil
}
