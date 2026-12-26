package metering

import (
	"context"
	"time"
)

// RecoverInterrupted runs under the serving lock before listeners start.
// Close the result cursor before Finalize, including on single-connection stores.
func (repository *Repository) RecoverInterrupted(ctx context.Context) error {
	var after string
	for {
		rows, err := repository.db.QueryContext(ctx, `
SELECT lr.id,COALESCE(ba.id,''),MAX(lr.queued_at,COALESCE(lr.dispatched_at,0),COALESCE(lr.first_token_at,0),COALESCE(ba.started_at,0))
FROM logical_requests lr
LEFT JOIN backend_attempts ba ON ba.request_id=lr.id AND ba.attempt_index=lr.attempt_count
WHERE lr.status IN ('queued','dispatched','streaming') AND lr.id>?
ORDER BY lr.id LIMIT 128`, after)
		if err != nil {
			return err
		}
		var batch []FinalizeInput
		for rows.Next() {
			var item FinalizeInput
			var last int64
			if err := rows.Scan(&item.RequestID, &item.AttemptID, &last); err != nil {
				rows.Close()
				return err
			}
			item.CompletedAt = time.UnixMilli(max(repository.now().UnixMilli(), last))
			item.Status = StatusFailed
			item.HTTPStatus = 503
			item.ErrorCode = "process_interrupted"
			item.TimingAccuracy = TimingUnknown
			batch = append(batch, item)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		if len(batch) == 0 {
			return nil
		}
		for _, item := range batch {
			if err := repository.Finalize(ctx, item); err != nil {
				return err
			}
			after = item.RequestID
		}
	}
}
