package alerts

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

const (
	deliveryLeaseDuration = time.Minute
	maximumAttempts       = int64(8)
)

var retryDelays = [...]time.Duration{
	time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour,
	3 * time.Hour, 6 * time.Hour, 12 * time.Hour,
}

type claimedDelivery struct {
	ID               string
	ChannelVersionID string
	MessageID        string
	Subject          string
	Body             string
	AttemptCount     int64
}

func (repository *Repository) DispatchOne(ctx context.Context, sender MessageSender) (bool, error) {
	if repository == nil || repository.db == nil || repository.cipher == nil || sender == nil {
		return false, ErrInvalidInput
	}
	startedAt := repository.now().UTC().UnixMilli()
	claim, found, err := repository.claimDelivery(ctx, startedAt)
	if err != nil || !found {
		return found, err
	}
	configuration, err := repository.smtpConfigurationVersion(ctx, claim.ChannelVersionID)
	if err == nil {
		message := SMTPMessage{
			Host: configuration.Settings.Host, Port: configuration.Settings.Port,
			TLSMode: configuration.Settings.TLSMode, Username: configuration.Settings.Username,
			Password: configuration.Password, FromAddress: configuration.Settings.FromAddress,
			Recipients: configuration.Settings.Recipients, MessageID: claim.MessageID,
			Subject: claim.Subject, Body: claim.Body,
		}
		err = sender.Send(ctx, message)
		clear(message.Password)
	}
	completedAt := repository.now().UTC().UnixMilli()
	if completedAt < startedAt {
		completedAt = startedAt
	}
	if err == nil {
		return true, repository.finishDelivery(ctx, claim, startedAt, completedAt, "")
	}
	return true, repository.finishDelivery(ctx, claim, startedAt, completedAt, deliveryErrorCode(err))
}

func (repository *Repository) claimDelivery(ctx context.Context, now int64) (claimedDelivery, bool, error) {
	tx, err := repository.db.BeginTx(ctx, nil)
	if err != nil {
		return claimedDelivery{}, false, fmt.Errorf("begin notification claim: %w", err)
	}
	defer tx.Rollback()
	var claim claimedDelivery
	err = tx.QueryRowContext(ctx, `
SELECT id, channel_version_id, message_id, subject, body, attempt_count
FROM notification_outbox
WHERE attempt_count < ? AND (
    (status = 'pending' AND next_attempt_at <= ?) OR
    (status = 'sending' AND lease_until <= ?)
)
ORDER BY next_attempt_at, created_at, id
LIMIT 1`, maximumAttempts, now, now).Scan(
		&claim.ID, &claim.ChannelVersionID, &claim.MessageID, &claim.Subject, &claim.Body, &claim.AttemptCount,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return claimedDelivery{}, false, nil
	}
	if err != nil {
		return claimedDelivery{}, false, fmt.Errorf("select notification claim: %w", err)
	}
	leaseUntil := now + deliveryLeaseDuration.Milliseconds()
	result, err := tx.ExecContext(ctx, `
UPDATE notification_outbox
SET status = 'sending', lease_until = ?
WHERE id = ? AND attempt_count = ? AND (
    (status = 'pending' AND next_attempt_at <= ?) OR
    (status = 'sending' AND lease_until <= ?)
)`, leaseUntil, claim.ID, claim.AttemptCount, now, now)
	if err != nil {
		return claimedDelivery{}, false, fmt.Errorf("lease notification: %w", err)
	}
	if changed, _ := result.RowsAffected(); changed != 1 {
		return claimedDelivery{}, false, nil
	}
	if err := tx.Commit(); err != nil {
		return claimedDelivery{}, false, fmt.Errorf("commit notification claim: %w", err)
	}
	return claim, true, nil
}

func (repository *Repository) smtpConfigurationVersion(ctx context.Context, versionID string) (smtpConfiguration, error) {
	configuration, err := scanSMTPConfiguration(repository.db.QueryRowContext(ctx, `
SELECT ncv.id, nc.enabled, ncv.version, ncv.host, ncv.port, ncv.tls_mode,
       ncv.username, ncv.from_address, ncv.recipients_json,
       ncv.password_key_id, ncv.password_envelope_version, ncv.password_algorithm,
       ncv.password_nonce, ncv.password_ciphertext, ncv.created_at, ncv.created_at
FROM notification_channel_versions ncv
JOIN notification_channels nc ON nc.id = ncv.channel_id
WHERE ncv.id = ?`, versionID))
	if errors.Is(err, sql.ErrNoRows) {
		return smtpConfiguration{}, ErrNotFound
	}
	if err != nil {
		return smtpConfiguration{}, fmt.Errorf("read SMTP version: %w", err)
	}
	if configuration.Envelope != nil {
		if repository.cipher == nil {
			return smtpConfiguration{}, ErrSecretUnavailable
		}
		password, err := repository.cipher.open(versionID, *configuration.Envelope)
		if err != nil {
			return smtpConfiguration{}, err
		}
		configuration.Password = password
	}
	return configuration, nil
}

func (repository *Repository) finishDelivery(
	ctx context.Context,
	claim claimedDelivery,
	startedAt, completedAt int64,
	errorCode string,
) error {
	tx, err := repository.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin notification completion: %w", err)
	}
	defer tx.Rollback()
	attempt := claim.AttemptCount + 1
	status := "sent"
	var attemptError any
	if errorCode != "" {
		status = "failed"
		attemptError = errorCode
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO notification_attempts(
    outbox_id, attempt_number, status, error_code, started_at, completed_at
) VALUES (?, ?, ?, ?, ?, ?)`, claim.ID, attempt, status, attemptError, startedAt, completedAt); err != nil {
		return fmt.Errorf("insert notification attempt: %w", err)
	}
	if errorCode == "" {
		result, err := tx.ExecContext(ctx, `
UPDATE notification_outbox
SET status = 'sent', attempt_count = ?, lease_until = NULL,
    last_error_code = NULL, sent_at = ?
WHERE id = ? AND status = 'sending' AND attempt_count = ?`, attempt, completedAt, claim.ID, claim.AttemptCount)
		if err != nil {
			return fmt.Errorf("mark notification sent: %w", err)
		}
		if changed, _ := result.RowsAffected(); changed != 1 {
			return ErrRevisionConflict
		}
	} else {
		nextStatus := "pending"
		nextAttemptAt := completedAt
		if attempt >= maximumAttempts {
			nextStatus = "failed"
		} else {
			nextAttemptAt += retryDelays[attempt-1].Milliseconds()
		}
		result, err := tx.ExecContext(ctx, `
UPDATE notification_outbox
SET status = ?, attempt_count = ?, next_attempt_at = ?, lease_until = NULL,
    last_error_code = ?, sent_at = NULL
WHERE id = ? AND status = 'sending' AND attempt_count = ?`,
			nextStatus, attempt, nextAttemptAt, errorCode, claim.ID, claim.AttemptCount)
		if err != nil {
			return fmt.Errorf("mark notification failed: %w", err)
		}
		if changed, _ := result.RowsAffected(); changed != 1 {
			return ErrRevisionConflict
		}
	}
	return tx.Commit()
}
