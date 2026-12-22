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
	CachedInputTokens int64  `json:"cached_input_tokens"`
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
	report := UsageReport{
		GeneratedAt: now.UnixMilli(), From: from.UnixMilli(), To: to.UnixMilli(),
		Bucket: query.Bucket, BucketMS: bucketMS,
		Filters: UsageFilters{APIKeyID: query.APIKeyID, LogicalModelID: query.LogicalModelID, BackendID: query.BackendID},
	}
	return repository.readUsageRollups(ctx, query, report, true)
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

func roundedNullable(value sql.NullFloat64) *int64 {
	if !value.Valid {
		return nil
	}
	rounded := int64(math.Round(value.Float64))
	return &rounded
}
