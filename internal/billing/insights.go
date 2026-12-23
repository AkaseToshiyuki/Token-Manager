package billing

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// BillingHour is split at rolling window boundaries and by ledger currency.
// An empty currency means usage without a ledger entry, not a zero rate.
type BillingHour struct {
	Hour         int64  `json:"hour"`
	WindowDays   int    `json:"window_days"`
	Currency     string `json:"currency"`
	Requests     int64  `json:"requests"`
	Input        int64  `json:"input_tokens"`
	Output       int64  `json:"output_tokens"`
	Cached       int64  `json:"cached_input_tokens"`
	CachedAmount int64  `json:"cached_input_micros,string"`
	InputAmount  int64  `json:"input_micros,string"`
	OutputAmount int64  `json:"output_micros,string"`
}

type Insights struct {
	From      int64         `json:"from"`
	To        int64         `json:"to"`
	Requests  int64         `json:"requests_24h"`
	Succeeded int64         `json:"succeeded_24h"`
	Metered   int64         `json:"metered_24h"`
	Hours     []BillingHour `json:"hours"`
}

func (r *Repository) Insights(ctx context.Context, key string) (Insights, error) {
	if !validID(key) {
		return Insights{}, ErrInvalidInput
	}
	now := r.now().In(time.FixedZone("UTC+8", 8*3600))
	monday := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).AddDate(0, 0, -(int(now.Weekday())+6)%7)
	since := now.Add(-24 * time.Hour).UnixMilli()
	report := Insights{From: monday.AddDate(0, 0, -15*7).UnixMilli(), To: now.UnixMilli(), Hours: []BillingHour{}}
	// Preserve the existing request counts by admission time. Money and tokens
	// instead share the completion timestamp written by metering.Finalize.
	err := r.db.QueryRowContext(ctx, `
 SELECT count(q.id),count(CASE WHEN q.status='succeeded' THEN 1 END),count(q.total_tokens)
 FROM api_keys k LEFT JOIN logical_requests q ON q.api_key_id=k.id AND q.accepted_at>=? AND q.accepted_at<?
 WHERE k.id=? GROUP BY k.id`, since, report.To, key).Scan(&report.Requests, &report.Succeeded, &report.Metered)
	if errors.Is(err, sql.ErrNoRows) {
		return Insights{}, ErrNotFound
	}
	if err != nil {
		return Insights{}, err
	}
	rows, err := r.db.QueryContext(ctx, `
 SELECT u.recorded_at/3600000*3600000,
 CASE WHEN u.recorded_at>=?1 THEN 1 WHEN u.recorded_at>=?2 THEN 30 ELSE 112 END,
 coalesce(b.currency,''),count(*),sum(u.input_tokens),sum(u.output_tokens),sum(u.cached_input_tokens),
 coalesce(sum(b.cached_input_amount),0),coalesce(sum(b.input_amount),0),coalesce(sum(b.output_amount),0)
 FROM usage_records u LEFT JOIN billing_ledger b ON b.request_id=u.request_id AND b.api_key_id=u.api_key_id
 WHERE u.api_key_id=?3 AND u.recorded_at>=?4 AND u.recorded_at<?5
 GROUP BY 1,2,3 ORDER BY 1,2,3`, since, now.Add(-30*24*time.Hour).UnixMilli(), key, report.From, report.To)
	if err != nil {
		return Insights{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var hour BillingHour
		if err := rows.Scan(&hour.Hour, &hour.WindowDays, &hour.Currency, &hour.Requests, &hour.Input, &hour.Output, &hour.Cached, &hour.CachedAmount, &hour.InputAmount, &hour.OutputAmount); err != nil {
			return Insights{}, err
		}
		report.Hours = append(report.Hours, hour)
	}
	return report, rows.Err()
}
