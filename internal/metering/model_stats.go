package metering

import (
	"context"
	"database/sql"
	"time"
)

type ModelStats struct {
	Requests              int64  `json:"requests"`
	SpeedSamples          int64  `json:"speed_samples"`
	AverageTTFTUS         *int64 `json:"average_ttft_us"`
	AverageOutputTPSMilli *int64 `json:"average_output_tps_milli"`
}

func (r *Repository) ModelStats(ctx context.Context, key, model string) (ModelStats, error) {
	var stats ModelStats
	if !validID(key) || !validID(model) {
		return stats, ErrInvalidInput
	}
	var ttft, tps sql.NullFloat64
	now := r.now()
	err := r.db.QueryRowContext(ctx, `WITH recent AS (
 SELECT CASE WHEN timing_accuracy='exact' THEN ttft_us END AS ttft,
 CASE WHEN timing_accuracy='exact' AND usage_accuracy='exact' THEN output_tps_milli END AS tps
 FROM logical_requests WHERE api_key_id=? AND logical_model_id=? AND protocol='openai' AND status='succeeded'
 AND accepted_at BETWEEN ? AND ? ORDER BY accepted_at DESC,id LIMIT 32)
 SELECT count(*),count(tps),avg(ttft),avg(tps) FROM recent`, key, model, now.Add(-time.Hour).UnixMilli(), now.UnixMilli()).Scan(&stats.Requests, &stats.SpeedSamples, &ttft, &tps)
	stats.AverageTTFTUS = roundedNullable(ttft)
	stats.AverageOutputTPSMilli = roundedNullable(tps)
	return stats, err
}
