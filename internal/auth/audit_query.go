package auth

import (
	"context"
	"errors"
)

type AuditEntry struct {
	ID           int64  `json:"id"`
	Event        string `json:"event"`
	Outcome      string `json:"outcome"`
	Actor        string `json:"actor"`
	ResourceType string `json:"resource_type"`
	ResourceID   string `json:"resource_id"`
	CreatedAt    int64  `json:"created_at"`
}
type AuditPage struct {
	Items []AuditEntry `json:"items"`
	Next  int64        `json:"next_before,omitempty"`
}

func (service *Service) ListAudit(ctx context.Context, before int64, outcome string) (AuditPage, error) {
	if before < 0 || (outcome != "" && outcome != "success" && outcome != "failure" && outcome != "denied") {
		return AuditPage{}, errors.New("invalid audit filter")
	}
	query := `SELECT l.id,l.event_type,l.outcome,COALESCE(a.username,''),l.resource_type,l.resource_id,l.created_at
	FROM audit_logs l LEFT JOIN admin_users a ON a.id=l.actor_admin_id WHERE 1=1`
	var args []any
	if before > 0 {
		query += " AND l.id < ?"
		args = append(args, before)
	}
	if outcome != "" {
		query += " AND l.outcome = ?"
		args = append(args, outcome)
	}
	rows, err := service.db.QueryContext(ctx, query+" ORDER BY l.id DESC LIMIT 51", args...)
	if err != nil {
		return AuditPage{}, err
	}
	defer rows.Close()
	page := AuditPage{Items: make([]AuditEntry, 0, 50)}
	for rows.Next() {
		if len(page.Items) == 50 {
			page.Next = page.Items[49].ID
			break
		}
		var e AuditEntry
		if err := rows.Scan(&e.ID, &e.Event, &e.Outcome, &e.Actor, &e.ResourceType, &e.ResourceID, &e.CreatedAt); err != nil {
			return AuditPage{}, err
		}
		page.Items = append(page.Items, e)
	}
	return page, rows.Err()
}
