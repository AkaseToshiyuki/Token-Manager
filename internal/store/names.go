package store

import (
	"context"
	"database/sql"
	"encoding/json"
)

// LookupNames runs a repository's fixed ID/name projection with one JSON array
// parameter. Empty snapshots require no query, even during frequent polling.
func LookupNames(ctx context.Context, db *sql.DB, query string, ids []string) (map[string]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	encoded, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, query, string(encoded))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	names := make(map[string]string)
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		names[id] = name
	}
	return names, rows.Err()
}
