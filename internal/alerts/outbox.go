package alerts

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

const maximumDeliveryList = 500

func enqueueIncidentNotification(
	ctx context.Context,
	tx *sql.Tx,
	incidentID, eventType, backendID, backendName, reason string,
	observedAt int64,
) error {
	var enabled int
	var versionID string
	err := tx.QueryRowContext(ctx, `
SELECT enabled, current_version_id
FROM notification_channels
WHERE id = 'smtp' AND current_version_id IS NOT NULL`).Scan(&enabled, &versionID)
	if errors.Is(err, sql.ErrNoRows) || enabled == 0 {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read notification channel for incident: %w", err)
	}
	label := "故障"
	status := "open"
	if eventType == "incident_resolved" {
		label = "恢复"
		status = "resolved"
	}
	id := "notification-" + incidentID + "-" + status
	subject := safeHeaderText("[TokenManager] Backend " + label + ": " + backendName)
	body := fmt.Sprintf(
		"TokenManager backend incident notification\r\n\r\nIncident: %s\r\nBackend ID: %s\r\nBackend: %s\r\nStatus: %s\r\nReason: %s\r\nObserved at: %s\r\n",
		incidentID, backendID, safeBodyText(backendName), status, reason,
		time.UnixMilli(observedAt).UTC().Format(time.RFC3339Nano),
	)
	return insertOutbox(ctx, tx, id, &incidentID, eventType, versionID, subject, body, observedAt)
}

func insertOutbox(
	ctx context.Context,
	tx *sql.Tx,
	id string,
	incidentID *string,
	eventType, versionID, subject, body string,
	createdAt int64,
) error {
	messageID := "<" + id + "@tokenmanager.invalid>"
	if _, err := tx.ExecContext(ctx, `
INSERT INTO notification_outbox(
    id, incident_id, event_type, channel_version_id, message_id,
    subject, body, status, attempt_count, next_attempt_at, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, 'pending', 0, ?, ?)
ON CONFLICT DO NOTHING`,
		id, incidentID, eventType, versionID, messageID, subject, body, createdAt, createdAt); err != nil {
		return fmt.Errorf("enqueue notification: %w", err)
	}
	return nil
}

func (repository *Repository) ListDeliveries(ctx context.Context) ([]Delivery, error) {
	if repository == nil || repository.db == nil {
		return nil, ErrInvalidInput
	}
	rows, err := repository.db.QueryContext(ctx, deliverySelect+`
ORDER BY created_at DESC, id
LIMIT ?`, maximumDeliveryList)
	if err != nil {
		return nil, fmt.Errorf("list notification deliveries: %w", err)
	}
	defer rows.Close()
	result := make([]Delivery, 0)
	for rows.Next() {
		delivery, scanErr := scanDelivery(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan notification delivery: %w", scanErr)
		}
		result = append(result, delivery)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate notification deliveries: %w", err)
	}
	return result, nil
}

func (repository *Repository) getDelivery(ctx context.Context, id string) (Delivery, error) {
	delivery, err := scanDelivery(repository.db.QueryRowContext(ctx, deliverySelect+` WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Delivery{}, ErrNotFound
	}
	if err != nil {
		return Delivery{}, fmt.Errorf("read notification delivery: %w", err)
	}
	return delivery, nil
}

const deliverySelect = `
SELECT id, incident_id, event_type, status, attempt_count, next_attempt_at,
       last_error_code, created_at, sent_at
FROM notification_outbox`

func scanDelivery(row scanner) (Delivery, error) {
	var delivery Delivery
	var incidentID, errorCode sql.NullString
	var sentAt sql.NullInt64
	if err := row.Scan(
		&delivery.ID, &incidentID, &delivery.EventType, &delivery.Status,
		&delivery.AttemptCount, &delivery.NextAttemptAt, &errorCode,
		&delivery.CreatedAt, &sentAt,
	); err != nil {
		return Delivery{}, err
	}
	if incidentID.Valid {
		delivery.IncidentID = &incidentID.String
	}
	if errorCode.Valid {
		delivery.LastErrorCode = &errorCode.String
	}
	if sentAt.Valid {
		delivery.SentAt = &sentAt.Int64
	}
	return delivery, nil
}

func safeHeaderText(value string) string {
	value = strings.Map(func(character rune) rune {
		if character == '\r' || character == '\n' || character == 0 {
			return ' '
		}
		return character
	}, value)
	return value
}

func safeBodyText(value string) string {
	return strings.Map(func(character rune) rune {
		if character == '\r' || character == '\n' || character == 0 {
			return ' '
		}
		return character
	}, value)
}
