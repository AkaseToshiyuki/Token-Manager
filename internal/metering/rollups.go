package metering

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

var ErrArchivedGranularity = errors.New("archived timing requires whole-minute boundaries")

const factColumns = "scope, api_key_id, logical_model_id, backend_id, requests, succeeded, failed, canceled, metered, input_tokens, output_tokens, total_tokens, exact_tokens, estimated_tokens, queue_sum, queue_n, ttft_sum, ttft_n, tps_sum, tps_n"
const sumMetrics = `COALESCE(SUM(requests),0) AS n, COALESCE(SUM(succeeded),0),COALESCE(SUM(failed),0),COALESCE(SUM(canceled),0),
 COALESCE(SUM(metered),0),COALESCE(SUM(input_tokens),0),COALESCE(SUM(cached_input_tokens),0),COALESCE(SUM(output_tokens),0),COALESCE(SUM(total_tokens),0) AS tokens,
 COALESCE(SUM(exact_tokens),0),COALESCE(SUM(estimated_tokens),0),
 TOTAL(queue_sum)/NULLIF(SUM(queue_n),0),TOTAL(ttft_sum)/NULLIF(SUM(ttft_n),0),TOTAL(tps_sum)/NULLIF(SUM(tps_n),0)`

type rollupRange struct{ from, to, width int64 }

// Partition into disjoint ranges using the coarsest stored bucket that fits each range.
func usageRanges(from, to, width int64) []rollupRange {
	var spans []rollupRange
	var split func(int64, int64, int64)
	split = func(lo, hi, w int64) {
		if hi <= lo {
			return
		}
		if w == 1 {
			spans = append(spans, rollupRange{lo, hi, 0})
			return
		}
		next := int64(1)
		switch w {
		case 86400000:
			next = 3600000
		case 3600000:
			next = 60000
		}
		first := (lo + w - 1) / w * w
		last := hi / w * w
		if first >= last {
			split(lo, hi, next)
			return
		}
		split(lo, first, next)
		spans = append(spans, rollupRange{first, last, w})
		split(last, hi, next)
	}
	split(from, to, width)
	return spans
}

func (r *Repository) readUsageRollups(ctx context.Context, q UsageQuery, report UsageReport, dimensions bool) (UsageReport, error) {
	var selects []string
	var args []any
	spans := usageRanges(report.From, report.To, report.BucketMS)
	// All unions and all dimensions use one SQLite statement and one read snapshot.
	filter := ` AND (scope='attempt' AND (?='' OR backend_id=?) OR scope='request' AND backend_id=?)`
	if !dimensions {
		filter = " AND scope='request' AND backend_id=''"
	}
	if q.APIKeyID != "" {
		filter += " AND api_key_id=?"
	}
	if q.LogicalModelID != "" {
		filter += " AND logical_model_id=?"
	}
	const rawTime = `accepted_at AS at, CASE WHEN input_tokens>0 THEN COALESCE((
 SELECT u.cached_input_tokens FROM usage_records u WHERE u.request_id=usage_facts.request_id
 AND (scope='request' OR u.backend_id=usage_facts.backend_id)),0) ELSE 0 END AS cached_input_tokens`
	const rollupTime = "start_at AS at, COALESCE(cached_input_tokens,0) AS cached_input_tokens"
	add := func(source, where string, values ...any) {
		selects = append(selects, "SELECT "+source+", "+factColumns+" FROM "+where+filter)
		args = append(args, values...)
		if dimensions {
			args = append(args, q.BackendID, q.BackendID, q.BackendID)
		}
		if q.APIKeyID != "" {
			args = append(args, q.APIKeyID)
		}
		if q.LogicalModelID != "" {
			args = append(args, q.LogicalModelID)
		}
	}
	for _, s := range spans {
		if s.width == 0 {
			add(rawTime, "usage_facts WHERE accepted_at>=? AND accepted_at<? AND request_status IN ('succeeded','failed','canceled')", s.from, s.to)
		} else {
			add(rollupTime, "usage_rollups LEFT JOIN usage_cache_rollups USING(width,start_at,scope,api_key_id,logical_model_id,backend_id) WHERE width=? AND start_at>=? AND start_at<?", s.width, s.from, s.to)
		}
	}
	add(rawTime, "usage_facts WHERE accepted_at>=? AND accepted_at<? AND request_status IN ('queued','dispatched','streaming')", report.From, report.To)
	query := "WITH facts AS MATERIALIZED (" + strings.Join(selects, " UNION ALL ") + ") " +
		`SELECT 'summary' category,'' id,'' name,0 bucket,` + sumMetrics + ` FROM facts WHERE scope='request'`
	if dimensions {
		query += `
 UNION ALL SELECT 'series','','',(at/?)*? AS bucket,` + sumMetrics + ` FROM facts WHERE scope='request' GROUP BY bucket
 UNION ALL SELECT 'key',k.id,k.name,0,` + sumMetrics + ` FROM facts JOIN api_keys k ON k.id=api_key_id WHERE scope='request' GROUP BY k.id
 UNION ALL SELECT 'model',m.id,m.name,0,` + sumMetrics + ` FROM facts JOIN logical_models m ON m.id=logical_model_id WHERE scope='request' GROUP BY m.id
 UNION ALL SELECT 'backend',b.id,b.name,0,` + sumMetrics + ` FROM facts JOIN backends b ON b.id=backend_id WHERE scope='attempt' GROUP BY b.id
 ORDER BY category,tokens DESC,n DESC,name COLLATE BINARY,id`
		args = append(args, report.BucketMS, report.BucketMS)
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return report, err
	}
	defer tx.Rollback()
	for _, s := range spans {
		if s.width == 0 {
			var archived bool
			err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM retired_timing_minutes WHERE start_at BETWEEN ? AND ?)`, s.from/60000*60000, (s.to-1)/60000*60000).Scan(&archived)
			if err != nil {
				return report, err
			}
			if archived {
				return report, ErrArchivedGranularity
			}
		}
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return report, err
	}
	defer rows.Close()
	report.ByAPIKey = []UsageDimension{}
	report.ByModel = []UsageDimension{}
	report.ByBackend = []UsageDimension{}
	first := report.From / report.BucketMS * report.BucketMS
	for at := first; at < report.To; at += report.BucketMS {
		report.Series = append(report.Series, UsageTimeBucket{StartAt: at})
	}
	for rows.Next() {
		var group string
		var at int64
		var item UsageDimension
		var queue, ttft, tps sql.NullFloat64
		if err = rows.Scan(&group, &item.ID, &item.Name, &at, &item.Requests, &item.Succeeded, &item.Failed, &item.Canceled, &item.MeteredRequests, &item.InputTokens, &item.CachedInputTokens, &item.OutputTokens, &item.TotalTokens, &item.ExactTokens, &item.EstimatedTokens, &queue, &ttft, &tps); err != nil {
			return report, err
		}
		item.AverageQueueUS = roundedNullable(queue)
		item.AverageTTFTUS = roundedNullable(ttft)
		item.AverageOutputTPSM = roundedNullable(tps)
		switch group {
		case "summary":
			report.Summary = item.UsageMetrics
		case "series":
			report.Series[(at-first)/report.BucketMS].UsageMetrics = item.UsageMetrics
		case "key":
			report.ByAPIKey = append(report.ByAPIKey, item)
		case "model":
			report.ByModel = append(report.ByModel, item)
		case "backend":
			report.ByBackend = append(report.ByBackend, item)
		}
	}
	if err = rows.Err(); err != nil {
		return report, err
	}
	return report, tx.Commit()
}
