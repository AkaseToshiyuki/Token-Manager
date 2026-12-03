package metering

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"time"
)

type UsageBucket string

const (
	BucketMinute UsageBucket = "minute"
	BucketHour   UsageBucket = "hour"
	BucketDay    UsageBucket = "day"
)

const (
	minuteMilliseconds  = int64(time.Minute / time.Millisecond)
	maximumUsageBuckets = int64(1000)
)

type UsageQuery struct {
	From           time.Time
	To             time.Time
	Bucket         UsageBucket
	APIKeyID       string
	LogicalModelID string
	BackendID      string
}

type UsageMetrics struct {
	Requests          int64  `json:"requests"`
	Succeeded         int64  `json:"succeeded"`
	Failed            int64  `json:"failed"`
	Canceled          int64  `json:"canceled"`
	MeteredRequests   int64  `json:"metered_requests"`
	InputTokens       int64  `json:"input_tokens"`
	OutputTokens      int64  `json:"output_tokens"`
	TotalTokens       int64  `json:"total_tokens"`
	ExactTokens       int64  `json:"exact_tokens"`
	EstimatedTokens   int64  `json:"estimated_tokens"`
	AverageQueueUS    *int64 `json:"average_queue_us"`
	AverageTTFTUS     *int64 `json:"average_ttft_us"`
	AverageOutputTPSM *int64 `json:"average_output_tps_milli"`
}

type UsageTimeBucket struct {
	StartAt int64 `json:"start_at"`
	UsageMetrics
}

type UsageDimension struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	UsageMetrics
}

type UsageFilters struct {
	APIKeyID       string `json:"api_key_id,omitempty"`
	LogicalModelID string `json:"logical_model_id,omitempty"`
	BackendID      string `json:"backend_id,omitempty"`
}

type UsageReport struct {
	GeneratedAt int64             `json:"generated_at"`
	From        int64             `json:"from"`
	To          int64             `json:"to"`
	Bucket      UsageBucket       `json:"bucket"`
	BucketMS    int64             `json:"bucket_ms"`
	Filters     UsageFilters      `json:"filters"`
	Summary     UsageMetrics      `json:"summary"`
	Series      []UsageTimeBucket `json:"series"`
	ByAPIKey    []UsageDimension  `json:"by_api_key"`
	ByModel     []UsageDimension  `json:"by_logical_model"`
	ByBackend   []UsageDimension  `json:"by_backend"`
}

func (repository *Repository) QueryUsage(ctx context.Context, query UsageQuery) (UsageReport, error) {
	if repository == nil || repository.db == nil || repository.now == nil {
		return UsageReport{}, ErrInvalidInput
	}
	bucketMS := usageBucketMilliseconds(query.Bucket)
	now := repository.now().UTC()
	from, to := query.From.UTC(), query.To.UTC()
	if bucketMS == 0 || query.From.IsZero() || query.To.IsZero() || from.UnixMilli() < 0 || !from.Before(to) ||
		to.After(now.Add(5*time.Minute)) || usageBucketCount(from.UnixMilli(), to.UnixMilli(), bucketMS) > maximumUsageBuckets ||
		query.APIKeyID != "" && !validID(query.APIKeyID) || query.LogicalModelID != "" && !validID(query.LogicalModelID) ||
		query.BackendID != "" && !validID(query.BackendID) {
		return UsageReport{}, ErrInvalidInput
	}
	if err := repository.validateUsageFilters(ctx, query); err != nil {
		return UsageReport{}, err
	}
	arguments := usageQueryArguments(query)
	report := UsageReport{
		GeneratedAt: now.UnixMilli(), From: from.UnixMilli(), To: to.UnixMilli(),
		Bucket: query.Bucket, BucketMS: bucketMS,
		Filters: UsageFilters{APIKeyID: query.APIKeyID, LogicalModelID: query.LogicalModelID, BackendID: query.BackendID},
	}
	var err error
	report.Summary, err = queryLogicalUsageMetrics(ctx, repository.db, logicalUsageWhere, arguments...)
	if err != nil {
		return UsageReport{}, err
	}
	report.Series, err = queryUsageSeries(ctx, repository.db, query, bucketMS, arguments)
	if err != nil {
		return UsageReport{}, err
	}
	report.ByAPIKey, err = queryLogicalDimensions(ctx, repository.db, "api_keys", "api_key_id", logicalUsageWhere, arguments)
	if err != nil {
		return UsageReport{}, err
	}
	report.ByModel, err = queryLogicalDimensions(ctx, repository.db, "logical_models", "logical_model_id", logicalUsageWhere, arguments)
	if err != nil {
		return UsageReport{}, err
	}
	report.ByBackend, err = queryBackendDimensions(ctx, repository.db, query)
	if err != nil {
		return UsageReport{}, err
	}
	return report, nil
}

func usageBucketMilliseconds(bucket UsageBucket) int64 {
	switch bucket {
	case BucketMinute:
		return minuteMilliseconds
	case BucketHour:
		return 60 * minuteMilliseconds
	case BucketDay:
		return 24 * 60 * minuteMilliseconds
	default:
		return 0
	}
}

func usageBucketCount(from, to, bucket int64) int64 {
	start := from / bucket * bucket
	return (to - start + bucket - 1) / bucket
}

func (repository *Repository) validateUsageFilters(ctx context.Context, query UsageQuery) error {
	checks := []struct {
		table string
		id    string
	}{{"api_keys", query.APIKeyID}, {"logical_models", query.LogicalModelID}, {"backends", query.BackendID}}
	for _, check := range checks {
		if check.id == "" {
			continue
		}
		var exists int
		if err := repository.db.QueryRowContext(ctx, "SELECT 1 FROM "+check.table+" WHERE id = ?", check.id).Scan(&exists); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("validate usage filter: %w", err)
		}
	}
	return nil
}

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

func roundedNullable(value sql.NullFloat64) *int64 {
	if !value.Valid {
		return nil
	}
	rounded := int64(math.Round(value.Float64))
	return &rounded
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
