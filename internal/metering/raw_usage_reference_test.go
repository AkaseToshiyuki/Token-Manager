package metering

// The original raw SQL provides an independent reference for the materialized statistics.
import (
	"context"
	"database/sql"
	"fmt"
)

const logicalUsageWhere = `
FROM logical_requests lr
WHERE lr.accepted_at >= ? AND lr.accepted_at < ?
  AND (? = '' OR lr.api_key_id = ?)
  AND (? = '' OR lr.logical_model_id = ?)
  AND (? = '' OR EXISTS (
      SELECT 1 FROM backend_attempts filter_attempt
      WHERE filter_attempt.request_id = lr.id AND filter_attempt.backend_id = ?
  ))`

func usageQueryArguments(query UsageQuery) []any {
	return []any{
		query.From.UTC().UnixMilli(), query.To.UTC().UnixMilli(),
		query.APIKeyID, query.APIKeyID, query.LogicalModelID, query.LogicalModelID,
		query.BackendID, query.BackendID,
	}
}

const logicalMetricSelect = `
SELECT COUNT(*),
       COALESCE(SUM(lr.status = 'succeeded'), 0),
       COALESCE(SUM(lr.status = 'failed'), 0),
       COALESCE(SUM(lr.status = 'canceled'), 0),
       COALESCE(SUM(lr.input_tokens IS NOT NULL), 0),
       COALESCE(SUM(lr.input_tokens), 0),
       COALESCE(SUM(lr.output_tokens), 0),
       COALESCE(SUM(lr.total_tokens), 0),
       COALESCE(SUM(CASE WHEN lr.usage_accuracy = 'exact' THEN lr.total_tokens ELSE 0 END), 0),
       COALESCE(SUM(CASE WHEN lr.usage_accuracy = 'estimated' THEN lr.total_tokens ELSE 0 END), 0),
       AVG(lr.queue_duration_us), AVG(CASE WHEN lr.timing_accuracy='exact' THEN lr.ttft_us END), AVG(CASE WHEN lr.timing_accuracy='exact' THEN lr.output_tps_milli END)
`

func queryLogicalUsageMetrics(ctx context.Context, db *sql.DB, where string, arguments ...any) (UsageMetrics, error) {
	metrics, err := scanUsageMetrics(db.QueryRowContext(ctx, logicalMetricSelect+where, arguments...))
	if err != nil {
		return UsageMetrics{}, fmt.Errorf("query usage summary: %w", err)
	}
	return metrics, nil
}

type usageMetricScanner interface{ Scan(...any) error }

func scanUsageMetrics(scanner usageMetricScanner) (UsageMetrics, error) {
	var value UsageMetrics
	var queue, ttft, tps sql.NullFloat64
	err := scanner.Scan(
		&value.Requests, &value.Succeeded, &value.Failed, &value.Canceled, &value.MeteredRequests,
		&value.InputTokens, &value.OutputTokens, &value.TotalTokens, &value.ExactTokens, &value.EstimatedTokens,
		&queue, &ttft, &tps,
	)
	if err != nil {
		return UsageMetrics{}, err
	}
	value.AverageQueueUS = roundedNullable(queue)
	value.AverageTTFTUS = roundedNullable(ttft)
	value.AverageOutputTPSM = roundedNullable(tps)
	return value, nil
}

func queryUsageSeries(
	ctx context.Context,
	db *sql.DB,
	query UsageQuery,
	bucketMS int64,
	arguments []any,
) ([]UsageTimeBucket, error) {
	rows, err := db.QueryContext(ctx, `
SELECT (lr.accepted_at / ?) * ? AS bucket_start,
       COUNT(*),
       COALESCE(SUM(lr.status = 'succeeded'), 0),
       COALESCE(SUM(lr.status = 'failed'), 0),
       COALESCE(SUM(lr.status = 'canceled'), 0),
       COALESCE(SUM(lr.input_tokens IS NOT NULL), 0),
       COALESCE(SUM(lr.input_tokens), 0),
       COALESCE(SUM(lr.output_tokens), 0),
       COALESCE(SUM(lr.total_tokens), 0),
       COALESCE(SUM(CASE WHEN lr.usage_accuracy = 'exact' THEN lr.total_tokens ELSE 0 END), 0),
       COALESCE(SUM(CASE WHEN lr.usage_accuracy = 'estimated' THEN lr.total_tokens ELSE 0 END), 0),
       AVG(lr.queue_duration_us), AVG(CASE WHEN lr.timing_accuracy='exact' THEN lr.ttft_us END), AVG(CASE WHEN lr.timing_accuracy='exact' THEN lr.output_tps_milli END)
`+logicalUsageWhere+`
GROUP BY bucket_start ORDER BY bucket_start`, append([]any{bucketMS, bucketMS}, arguments...)...)
	if err != nil {
		return nil, fmt.Errorf("query usage series: %w", err)
	}
	defer rows.Close()
	observed := make(map[int64]UsageMetrics)
	for rows.Next() {
		var start int64
		metrics, err := scanUsageMetricsWithPrefix(rows, &start)
		if err != nil {
			return nil, fmt.Errorf("scan usage series: %w", err)
		}
		observed[start] = metrics
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate usage series: %w", err)
	}
	start := query.From.UTC().UnixMilli() / bucketMS * bucketMS
	result := make([]UsageTimeBucket, 0, usageBucketCount(query.From.UTC().UnixMilli(), query.To.UTC().UnixMilli(), bucketMS))
	for current := start; current < query.To.UTC().UnixMilli(); current += bucketMS {
		result = append(result, UsageTimeBucket{StartAt: current, UsageMetrics: observed[current]})
	}
	return result, nil
}

func scanUsageMetricsWithPrefix(scanner usageMetricScanner, prefix *int64) (UsageMetrics, error) {
	var value UsageMetrics
	var queue, ttft, tps sql.NullFloat64
	err := scanner.Scan(
		prefix, &value.Requests, &value.Succeeded, &value.Failed, &value.Canceled, &value.MeteredRequests,
		&value.InputTokens, &value.OutputTokens, &value.TotalTokens, &value.ExactTokens, &value.EstimatedTokens,
		&queue, &ttft, &tps,
	)
	if err != nil {
		return UsageMetrics{}, err
	}
	value.AverageQueueUS = roundedNullable(queue)
	value.AverageTTFTUS = roundedNullable(ttft)
	value.AverageOutputTPSM = roundedNullable(tps)
	return value, nil
}

func queryLogicalDimensions(
	ctx context.Context,
	db *sql.DB,
	table string,
	foreignKey string,
	where string,
	arguments []any,
) ([]UsageDimension, error) {
	statement := `
WITH filtered AS (
    SELECT lr.*
` + where + `
)
SELECT dimension.id, dimension.name,
	   COUNT(*) AS requests,
       COALESCE(SUM(lr.status = 'succeeded'), 0),
       COALESCE(SUM(lr.status = 'failed'), 0),
       COALESCE(SUM(lr.status = 'canceled'), 0),
       COALESCE(SUM(lr.input_tokens IS NOT NULL), 0),
       COALESCE(SUM(lr.input_tokens), 0),
       COALESCE(SUM(lr.output_tokens), 0),
	   COALESCE(SUM(lr.total_tokens), 0) AS total_tokens,
       COALESCE(SUM(CASE WHEN lr.usage_accuracy = 'exact' THEN lr.total_tokens ELSE 0 END), 0),
       COALESCE(SUM(CASE WHEN lr.usage_accuracy = 'estimated' THEN lr.total_tokens ELSE 0 END), 0),
       AVG(lr.queue_duration_us), AVG(CASE WHEN lr.timing_accuracy='exact' THEN lr.ttft_us END), AVG(CASE WHEN lr.timing_accuracy='exact' THEN lr.output_tps_milli END)
FROM filtered lr
JOIN ` + table + ` dimension ON dimension.id = lr.` + foreignKey + `
GROUP BY dimension.id, dimension.name
ORDER BY total_tokens DESC, requests DESC, dimension.name COLLATE BINARY`
	rows, err := db.QueryContext(ctx, statement, arguments...)
	if err != nil {
		return nil, fmt.Errorf("query usage dimensions: %w", err)
	}
	defer rows.Close()
	result := make([]UsageDimension, 0)
	for rows.Next() {
		var item UsageDimension
		metrics, err := scanUsageDimension(rows, &item.ID, &item.Name)
		if err != nil {
			return nil, fmt.Errorf("scan usage dimension: %w", err)
		}
		item.UsageMetrics = metrics
		result = append(result, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate usage dimensions: %w", err)
	}
	return result, nil
}

func scanUsageDimension(scanner usageMetricScanner, id, name *string) (UsageMetrics, error) {
	var value UsageMetrics
	var queue, ttft, tps sql.NullFloat64
	err := scanner.Scan(
		id, name, &value.Requests, &value.Succeeded, &value.Failed, &value.Canceled, &value.MeteredRequests,
		&value.InputTokens, &value.OutputTokens, &value.TotalTokens, &value.ExactTokens, &value.EstimatedTokens,
		&queue, &ttft, &tps,
	)
	if err != nil {
		return UsageMetrics{}, err
	}
	value.AverageQueueUS = roundedNullable(queue)
	value.AverageTTFTUS = roundedNullable(ttft)
	value.AverageOutputTPSM = roundedNullable(tps)
	return value, nil
}

func queryBackendDimensions(ctx context.Context, db *sql.DB, query UsageQuery) ([]UsageDimension, error) {
	rows, err := db.QueryContext(ctx, `
SELECT b.id, b.name,
	   COUNT(*) AS requests,
       COALESCE(SUM(ba.status = 'succeeded'), 0),
       COALESCE(SUM(ba.status = 'failed'), 0),
       COALESCE(SUM(ba.status = 'canceled'), 0),
       COALESCE(SUM(ba.input_tokens IS NOT NULL), 0),
       COALESCE(SUM(ba.input_tokens), 0),
       COALESCE(SUM(ba.output_tokens), 0),
	   COALESCE(SUM(ba.total_tokens), 0) AS total_tokens,
       COALESCE(SUM(CASE WHEN ba.usage_accuracy = 'exact' THEN ba.total_tokens ELSE 0 END), 0),
       COALESCE(SUM(CASE WHEN ba.usage_accuracy = 'estimated' THEN ba.total_tokens ELSE 0 END), 0),
       NULL,
       AVG(CASE WHEN lr.timing_accuracy='exact' AND ba.first_token_at IS NOT NULL THEN (ba.first_token_at - ba.started_at) * 1000 END),
       AVG(CASE WHEN lr.timing_accuracy='exact' AND lr.attempt_count=1 THEN lr.output_tps_milli END)
FROM backend_attempts ba
JOIN logical_requests lr ON lr.id = ba.request_id
JOIN backends b ON b.id = ba.backend_id
WHERE lr.accepted_at >= ? AND lr.accepted_at < ?
  AND (? = '' OR lr.api_key_id = ?)
  AND (? = '' OR lr.logical_model_id = ?)
  AND (? = '' OR ba.backend_id = ?)
GROUP BY b.id, b.name
ORDER BY total_tokens DESC, requests DESC, b.name COLLATE BINARY`, usageQueryArguments(query)...)
	if err != nil {
		return nil, fmt.Errorf("query backend usage dimensions: %w", err)
	}
	defer rows.Close()
	result := make([]UsageDimension, 0)
	for rows.Next() {
		var item UsageDimension
		metrics, err := scanUsageDimension(rows, &item.ID, &item.Name)
		if err != nil {
			return nil, fmt.Errorf("scan backend usage dimension: %w", err)
		}
		item.UsageMetrics = metrics
		result = append(result, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate backend usage dimensions: %w", err)
	}
	return result, nil
}
