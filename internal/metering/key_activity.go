package metering

import (
	"context"
	"strings"
	"time"
)

type KeyActivity struct {
	ID           string `json:"id"`
	LastActiveAt *int64 `json:"last_active_at"`
	Requests     int64  `json:"requests"`
	Tokens       int64  `json:"tokens"`
}

func (r *Repository) KeyActivity(ctx context.Context) ([]KeyActivity, error) {
	to := r.now().UnixMilli() + 1
	from := to - time.Hour.Milliseconds()*24
	parts := []string{`SELECT api_key_id,1 AS requests,coalesce(total_tokens,0) AS tokens FROM logical_requests WHERE status IN ('queued','dispatched','streaming') AND accepted_at>=? AND accepted_at<?`}
	args := []any{from, to}
	for _, span := range usageRanges(from, to, time.Hour.Milliseconds()) {
		if span.width == 0 {
			parts = append(parts, `SELECT api_key_id,1,coalesce(total_tokens,0) FROM logical_requests WHERE status IN ('succeeded','failed','canceled') AND accepted_at>=? AND accepted_at<?`)
		} else {
			parts = append(parts, `SELECT api_key_id,requests,total_tokens FROM usage_rollups WHERE width=? AND scope='request' AND backend_id='' AND start_at>=? AND start_at<?`)
			args = append(args, span.width)
		}
		args = append(args, span.from, span.to)
	}
	rows, err := r.db.QueryContext(ctx, `WITH facts AS (`+strings.Join(parts, " UNION ALL ")+`), recent AS
 (SELECT api_key_id,sum(requests) requests,sum(tokens) tokens FROM facts GROUP BY api_key_id)
 SELECT k.id,(SELECT accepted_at FROM logical_requests WHERE api_key_id=k.id ORDER BY accepted_at DESC LIMIT 1),
 coalesce(v.requests,0),coalesce(v.tokens,0) FROM api_keys k LEFT JOIN recent v ON v.api_key_id=k.id WHERE k.status='active' ORDER BY k.id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []KeyActivity{}
	for rows.Next() {
		var k KeyActivity
		if err = rows.Scan(&k.ID, &k.LastActiveAt, &k.Requests, &k.Tokens); err != nil {
			return nil, err
		}
		result = append(result, k)
	}
	return result, rows.Err()
}
