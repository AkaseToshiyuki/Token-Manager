package metering

import "context"

const timingFieldsPresent = `(queue_duration_us IS NOT NULL OR ttft_us IS NOT NULL OR total_duration_us IS NOT NULL OR generation_duration_us IS NOT NULL OR output_tps_milli IS NOT NULL)`

// PruneTiming removes a bounded batch after its minute is outside the retention period.
// The archive marker and the deletion commit together. Usage and billing records are retained.
func (r *Repository) PruneTiming(ctx context.Context, limit int) (int, error) {
	if limit < 1 || limit > 1024 {
		return 0, ErrInvalidInput
	}
	var days int
	if err := r.db.QueryRowContext(ctx, `SELECT days FROM statistics_retention WHERE singleton=1`).Scan(&days); err != nil || days == 0 {
		return 0, err
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if err = tx.QueryRowContext(ctx, `SELECT days FROM statistics_retention WHERE singleton=1`).Scan(&days); err != nil || days == 0 {
		return 0, err
	}
	cutoff := (r.now().UTC().UnixMilli() - int64(days)*86400000) / 60000 * 60000
	rows, err := tx.QueryContext(ctx, `SELECT id,accepted_at/60000*60000 FROM logical_requests WHERE accepted_at<? AND status IN ('succeeded','failed','canceled') AND `+timingFieldsPresent+` ORDER BY accepted_at,id LIMIT ?`, cutoff, limit)
	if err != nil {
		return 0, err
	}
	type record struct {
		id     string
		minute int64
	}
	var batch []record
	for rows.Next() {
		var item record
		if err = rows.Scan(&item.id, &item.minute); err != nil {
			rows.Close()
			return 0, err
		}
		batch = append(batch, item)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return 0, err
	}
	var last int64 = -1
	for _, item := range batch {
		if item.minute != last {
			_, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO retired_timing_minutes VALUES(?)`, item.minute)
			if err != nil {
				return 0, err
			}
			last = item.minute
		}
		_, err = tx.ExecContext(ctx, `UPDATE logical_requests SET queue_duration_us=NULL,ttft_us=NULL,total_duration_us=NULL,generation_duration_us=NULL,output_tps_milli=NULL WHERE id=?`, item.id)
		if err != nil {
			return 0, err
		}
	}
	return len(batch), tx.Commit()
}
