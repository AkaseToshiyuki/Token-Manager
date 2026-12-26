package metering

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	maximumIDBytes        = 128
	maximumErrorCodeBytes = 64
	maximumLifecycleAge   = 24 * time.Hour
)

// MaximumMeteredTokens bounds each input/output count at the persistence boundary.
const MaximumMeteredTokens = int64(1_000_000_000)

var allowedErrorCodes = map[string]struct{}{
	"client_canceled": {}, "credential_unavailable": {}, "internal_error": {},
	"logical_model_not_found": {}, "model_unavailable": {}, "process_interrupted": {},
	"concurrency_limit_exceeded": {}, "queue_access_changed": {}, "queue_full": {}, "queue_timeout": {}, "request_timeout": {}, "response_write_failed": {},
	"upstream_canceled": {}, "upstream_error": {}, "upstream_overloaded": {},
	"request_too_large": {}, "unsupported_media_type": {}, "context_length_exceeded": {},
	"image_limit_exceeded": {}, "video_limit_exceeded": {}, "invalid_output_token_limit": {},
	"vision_unavailable": {}, "video_unavailable": {},
	"invalid_request_parameter": {}, "invalid_media_input": {}, "invalid_sampling_parameter": {},
	"upstream_rejected_request": {}, "upstream_timeout": {},
}

type Option func(*Repository) error

func WithClock(clock func() time.Time) Option {
	return func(repository *Repository) error {
		if clock == nil {
			return ErrInvalidInput
		}
		repository.now = clock
		return nil
	}
}

func WithIDGenerator(generator func(string) (string, error)) Option {
	return func(repository *Repository) error {
		if generator == nil {
			return ErrInvalidInput
		}
		repository.newID = generator
		return nil
	}
}

type Repository struct {
	db    *sql.DB
	now   func() time.Time
	newID func(string) (string, error)
}

func NewRepository(db *sql.DB, options ...Option) (*Repository, error) {
	if db == nil {
		return nil, ErrInvalidInput
	}
	repository := &Repository{db: db, now: time.Now, newID: randomID}
	for _, option := range options {
		if option == nil {
			return nil, ErrInvalidInput
		}
		if err := option(repository); err != nil {
			return nil, err
		}
	}
	return repository, nil
}

func (repository *Repository) BeginRequest(ctx context.Context, input BeginRequestInput) (Request, error) {
	if repository == nil || repository.db == nil || repository.now == nil || repository.newID == nil ||
		!validID(input.APIKeyID) || !validID(input.LogicalModelID) || input.APIKeyRevision < 1 ||
		input.Priority < 0 || input.Priority > 10 || input.QuotaReservedTokens < 0 || input.QuotaReservedTokens > 9_007_199_254_740_991 || !validProtocolEndpoint(input.Protocol, input.Endpoint) {
		return Request{}, ErrInvalidInput
	}
	now := repository.now().UTC()
	accepted := input.AcceptedAt.UTC()
	if input.AcceptedAt.IsZero() {
		accepted = now
	}
	if accepted.UnixMilli() < 0 || accepted.After(now) || now.Sub(accepted) > maximumLifecycleAge {
		return Request{}, ErrInvalidInput
	}
	id, err := repository.newID("lr")
	if err != nil || !validID(id) {
		return Request{}, fmt.Errorf("%w: request id", ErrInvalidInput)
	}
	tx, err := repository.db.BeginTx(ctx, nil)
	if err != nil {
		return Request{}, err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `
INSERT INTO logical_requests(
    id, api_key_id, api_key_revision, protocol, endpoint, logical_model_id,
    priority, status, accepted_at, queued_at, quota_reserved_tokens
) VALUES (?, ?, ?, ?, ?, ?, ?, 'queued', ?, ?, ?)`,
		id, input.APIKeyID, input.APIKeyRevision, input.Protocol, input.Endpoint,
		input.LogicalModelID, input.Priority, accepted.UnixMilli(), now.UnixMilli(), input.QuotaReservedTokens,
	)
	if err != nil {
		return Request{}, fmt.Errorf("begin logical request: %w", err)
	}
	if err = reserveMoney(ctx, tx, input, id, accepted); err != nil {
		return Request{}, err
	}
	if err = tx.Commit(); err != nil {
		return Request{}, err
	}
	return Request{ID: id, QueuedAt: now}, nil
}

func validRetryFailure(prev *RetryAttempt) bool {
	return validID(prev.ID) && !prev.CompletedAt.IsZero() &&
		(prev.UpstreamStatus == nil || *prev.UpstreamStatus >= 100 && *prev.UpstreamStatus <= 599) &&
		(prev.ErrorCode == "upstream_error" || prev.ErrorCode == "upstream_overloaded" || prev.ErrorCode == "upstream_timeout")
}

func (repository *Repository) BeginAttempt(ctx context.Context, input BeginAttemptInput) (Attempt, error) {
	if repository == nil || repository.db == nil || !validID(input.RequestID) || !validID(input.BackendID) ||
		!validID(input.PhysicalModelID) || input.BackendRevision < 1 {
		return Attempt{}, ErrInvalidInput
	}
	id, err := repository.newID("ba")
	if err != nil || !validID(id) {
		return Attempt{}, fmt.Errorf("%w: attempt id", ErrInvalidInput)
	}
	started := repository.now().UTC()
	if started.UnixMilli() < 0 {
		return Attempt{}, ErrInvalidInput
	}
	tx, err := repository.db.BeginTx(ctx, nil)
	if err != nil {
		return Attempt{}, fmt.Errorf("begin attempt transaction: %w", err)
	}
	defer tx.Rollback()
	var status string
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT status, attempt_count FROM logical_requests WHERE id = ?`, input.RequestID).Scan(&status, &count); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Attempt{}, ErrNotFound
		}
		return Attempt{}, fmt.Errorf("read logical request: %w", err)
	}
	if prev := input.Previous; prev != nil {
		if count != 1 || status != "dispatched" || !validRetryFailure(prev) || prev.CompletedAt.After(started) {
			return Attempt{}, ErrInvalidTransition
		}
		res, err := tx.ExecContext(ctx, `UPDATE backend_attempts SET status='failed',completed_at=?,upstream_status=?,error_code=? WHERE request_id=? AND id=? AND attempt_index=1 AND status='started' AND backend_id<>? AND first_token_at IS NULL`, prev.CompletedAt.UnixMilli(), prev.UpstreamStatus, prev.ErrorCode, input.RequestID, prev.ID, input.BackendID)
		if err != nil {
			return Attempt{}, err
		}
		changed, err := res.RowsAffected()
		if err != nil {
			return Attempt{}, err
		}
		if changed != 1 {
			return Attempt{}, ErrInvalidTransition
		}
	} else if status != "queued" || count != 0 {
		return Attempt{}, ErrInvalidTransition
	}
	var physicalBackend string
	if err := tx.QueryRowContext(ctx, `SELECT backend_id FROM physical_models WHERE id = ?`, input.PhysicalModelID).Scan(&physicalBackend); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Attempt{}, ErrNotFound
		}
		return Attempt{}, fmt.Errorf("read physical model: %w", err)
	}
	if physicalBackend != input.BackendID {
		return Attempt{}, ErrInvalidInput
	}
	index := count + 1
	if _, err := tx.ExecContext(ctx, `
INSERT INTO backend_attempts(
    id, request_id, attempt_index, backend_id, backend_revision,
    physical_model_id, status, started_at
) VALUES (?, ?, ?, ?, ?, ?, 'started', ?)`,
		id, input.RequestID, index, input.BackendID, input.BackendRevision,
		input.PhysicalModelID, started.UnixMilli(),
	); err != nil {
		return Attempt{}, fmt.Errorf("insert backend attempt: %w", err)
	}
	result, err := tx.ExecContext(ctx, `
UPDATE logical_requests
SET status = 'dispatched', dispatched_at = COALESCE(dispatched_at,?), attempt_count = ?
WHERE id = ? AND status = ?`, started.UnixMilli(), index, input.RequestID, status)
	if err != nil {
		return Attempt{}, fmt.Errorf("dispatch logical request: %w", err)
	}
	if changed, _ := result.RowsAffected(); changed != 1 {
		return Attempt{}, ErrInvalidTransition
	}
	if err := tx.Commit(); err != nil {
		return Attempt{}, fmt.Errorf("commit backend attempt: %w", err)
	}
	return Attempt{ID: id, AttemptIndex: index, StartedAt: started}, nil
}

func (repository *Repository) MarkFirstToken(ctx context.Context, requestID, attemptID string, at time.Time) error {
	if repository == nil || repository.db == nil || !validID(requestID) || !validID(attemptID) || at.IsZero() || at.UnixMilli() < 0 {
		return ErrInvalidInput
	}
	timestamp := at.UTC().UnixMilli()
	tx, err := repository.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin first token transaction: %w", err)
	}
	defer tx.Rollback()
	var requestStatus, attemptStatus string
	var requestFirst, attemptFirst sql.NullInt64
	var started int64
	if err := tx.QueryRowContext(ctx, `
SELECT lr.status, lr.first_token_at, ba.status, ba.first_token_at, ba.started_at
FROM logical_requests lr JOIN backend_attempts ba ON ba.request_id = lr.id
WHERE lr.id = ? AND ba.id = ?`, requestID, attemptID).Scan(
		&requestStatus, &requestFirst, &attemptStatus, &attemptFirst, &started,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return fmt.Errorf("read first token state: %w", err)
	}
	if requestStatus == "streaming" && attemptStatus == "streaming" {
		if requestFirst.Int64 == timestamp && attemptFirst.Int64 == timestamp {
			return nil
		}
		return ErrInvalidTransition
	}
	if requestStatus != "dispatched" || attemptStatus != "started" || timestamp < started {
		return ErrInvalidTransition
	}
	if _, err := tx.ExecContext(ctx, `UPDATE backend_attempts SET status = 'streaming', first_token_at = ? WHERE id = ?`, timestamp, attemptID); err != nil {
		return fmt.Errorf("mark attempt streaming: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE logical_requests SET status = 'streaming', first_token_at = ? WHERE id = ?`, timestamp, requestID); err != nil {
		return fmt.Errorf("mark request streaming: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit first token: %w", err)
	}
	return nil
}

type requestState struct {
	status         string
	acceptedAt     int64
	queuedAt       int64
	dispatchedAt   sql.NullInt64
	firstTokenAt   sql.NullInt64
	apiKeyID       string
	logicalModelID string
	finalDigest    []byte
}

type attemptState struct {
	index           int
	status          string
	startedAt       int64
	firstTokenAt    sql.NullInt64
	backendID       string
	physicalModelID string
}

type normalizedFinal struct {
	Previous             *RetryAttempt  `json:"previous,omitempty"`
	Status               FinalStatus    `json:"status"`
	HTTPStatus           int            `json:"http_status"`
	UpstreamStatus       *int           `json:"upstream_status"`
	ErrorCode            string         `json:"error_code"`
	FirstTokenAt         *int64         `json:"first_token_at"`
	CompletedAt          int64          `json:"completed_at"`
	Usage                *Usage         `json:"usage"`
	TimingAccuracy       TimingAccuracy `json:"timing_accuracy"`
	QueueDurationUS      int64          `json:"queue_duration_us"`
	TTFTUS               *int64         `json:"ttft_us"`
	TotalDurationUS      int64          `json:"total_duration_us"`
	GenerationDurationUS *int64         `json:"generation_duration_us"`
	OutputTPSMilli       *int64         `json:"output_tps_milli"`
}

func (repository *Repository) Finalize(ctx context.Context, input FinalizeInput) error {
	if repository == nil || repository.db == nil || !validID(input.RequestID) || input.AttemptID != "" && !validID(input.AttemptID) {
		return ErrInvalidInput
	}
	tx, err := repository.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin metering finalization: %w", err)
	}
	defer tx.Rollback()
	requestState, err := readRequestState(ctx, tx, input.RequestID)
	if err != nil {
		return err
	}
	var attempt *attemptState
	if input.AttemptID != "" {
		value, err := readAttemptState(ctx, tx, input.RequestID, input.AttemptID)
		if err != nil {
			return err
		}
		attempt = &value
	}
	if requestState.status == "queued" && attempt != nil ||
		(requestState.status == "dispatched" || requestState.status == "streaming") && attempt == nil {
		return ErrInvalidTransition
	}
	normalized, err := repository.normalizeFinal(input, requestState, attempt)
	if err != nil {
		return err
	}
	digest, err := finalDigest(normalized)
	if err != nil {
		return err
	}
	if requestState.status == string(StatusSucceeded) || requestState.status == string(StatusFailed) || requestState.status == string(StatusCanceled) {
		if bytes.Equal(requestState.finalDigest, digest[:]) {
			return nil
		}
		return ErrFinalizationConflict
	}
	if attempt != nil {
		if attempt.status != "started" && attempt.status != "streaming" {
			return ErrInvalidTransition
		}
		status, end, upstream, code := normalized.Status, normalized.CompletedAt, normalized.UpstreamStatus, normalized.ErrorCode
		if prev := normalized.Previous; prev != nil {
			status, end, upstream, code = StatusFailed, prev.CompletedAt.UnixMilli(), prev.UpstreamStatus, prev.ErrorCode
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE backend_attempts SET
    status = ?, first_token_at = ?, completed_at = ?, upstream_status = ?, error_code = ?,
    input_tokens = ?, output_tokens = ?, total_tokens = ?, usage_source = ?, usage_accuracy = ?
WHERE id = ?`,
			status, nullableInt(normalized.FirstTokenAt), end,
			upstream, nullableString(code), usageInput(normalized.Usage),
			usageOutput(normalized.Usage), usageTotal(normalized.Usage), usageSource(normalized.Usage),
			usageAccuracy(normalized.Usage), input.AttemptID,
		); err != nil {
			return fmt.Errorf("finalize backend attempt: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE logical_requests SET
    status = ?, first_token_at = ?, completed_at = ?, http_status = ?, error_code = ?,
    input_tokens = ?, output_tokens = ?, total_tokens = ?, usage_source = ?, usage_accuracy = ?,
    timing_accuracy = ?, queue_duration_us = ?, ttft_us = ?, total_duration_us = ?,
    generation_duration_us = ?, output_tps_milli = ?, finalization_digest = ?,
    quota_charge_tokens = COALESCE(?, CASE WHEN attempt_count = 0 THEN 0 ELSE quota_reserved_tokens END)
WHERE id = ?`,
		normalized.Status, nullableInt(normalized.FirstTokenAt), normalized.CompletedAt, normalized.HTTPStatus,
		nullableString(normalized.ErrorCode), usageInput(normalized.Usage), usageOutput(normalized.Usage),
		usageTotal(normalized.Usage), usageSource(normalized.Usage), usageAccuracy(normalized.Usage),
		normalized.TimingAccuracy, normalized.QueueDurationUS, nullableInt(normalized.TTFTUS),
		normalized.TotalDurationUS, nullableInt(normalized.GenerationDurationUS), nullableInt(normalized.OutputTPSMilli),
		digest[:], usageTotal(normalized.Usage), input.RequestID,
	); err != nil {
		return fmt.Errorf("finalize logical request: %w", err)
	}
	if normalized.Usage != nil {
		if attempt == nil {
			return ErrInvalidInput
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO usage_records(
    request_id, api_key_id, logical_model_id, backend_id, physical_model_id,
    input_tokens, output_tokens, total_tokens, cached_input_tokens,
    source, accuracy, recorded_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			input.RequestID, requestState.apiKeyID, requestState.logicalModelID,
			attempt.backendID, attempt.physicalModelID, normalized.Usage.InputTokens,
			normalized.Usage.OutputTokens, normalized.Usage.InputTokens+normalized.Usage.OutputTokens,
			min(normalized.Usage.CachedInputTokens, normalized.Usage.InputTokens),
			normalized.Usage.Source, normalized.Usage.Accuracy, normalized.CompletedAt,
		); err != nil {
			return fmt.Errorf("insert usage record: %w", err)
		}
		if normalized.Status == StatusSucceeded || normalized.FirstTokenAt != nil {
			if err := insertBillingLedger(
				ctx, tx, input.RequestID, requestState, *normalized.Usage, normalized.CompletedAt,
			); err != nil {
				return err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit metering finalization: %w", err)
	}
	return nil
}

func (repository *Repository) normalizeFinal(
	input FinalizeInput,
	request requestState,
	attempt *attemptState,
) (normalizedFinal, error) {
	if input.Status != StatusSucceeded && input.Status != StatusFailed && input.Status != StatusCanceled ||
		input.HTTPStatus < 100 || input.HTTPStatus > 599 || !validErrorCode(input.Status, input.ErrorCode) ||
		input.TimingAccuracy != TimingUnknown && input.TimingAccuracy != TimingExact && input.TimingAccuracy != TimingApproximate ||
		input.UpstreamStatus != nil && (*input.UpstreamStatus < 100 || *input.UpstreamStatus > 599) ||
		input.Usage != nil && !validUsage(*input.Usage) {
		return normalizedFinal{}, ErrInvalidInput
	}
	if input.Status == StatusSucceeded && (input.HTTPStatus < 200 || input.HTTPStatus > 299) {
		return normalizedFinal{}, ErrInvalidInput
	}
	if input.Status == StatusSucceeded && attempt == nil || input.Usage != nil && attempt == nil {
		return normalizedFinal{}, ErrInvalidInput
	}
	completed := input.CompletedAt.UTC()
	if completed.IsZero() {
		completed = repository.now().UTC()
	}
	completedMS := completed.UnixMilli()
	if completedMS < request.acceptedAt || (input.ErrorCode != "process_interrupted" && completed.Sub(time.UnixMilli(request.acceptedAt)) > maximumLifecycleAge) ||
		attempt != nil && completedMS < attempt.startedAt {
		return normalizedFinal{}, ErrInvalidInput
	}
	var first *int64
	if input.FirstTokenAt != nil {
		value := input.FirstTokenAt.UTC().UnixMilli()
		if request.firstTokenAt.Valid && request.firstTokenAt.Int64 != value ||
			attempt != nil && attempt.firstTokenAt.Valid && attempt.firstTokenAt.Int64 != value {
			return normalizedFinal{}, ErrInvalidInput
		}
		first = &value
	} else if request.firstTokenAt.Valid {
		value := request.firstTokenAt.Int64
		first = &value
	}
	if first != nil {
		minimum := request.acceptedAt
		if attempt != nil {
			minimum = attempt.startedAt
		}
		if *first < minimum || *first > completedMS {
			return normalizedFinal{}, ErrInvalidInput
		}
	}
	queueEnd := completedMS
	if request.dispatchedAt.Valid {
		queueEnd = request.dispatchedAt.Int64
	}
	normalized := normalizedFinal{
		Status: input.Status, HTTPStatus: input.HTTPStatus, UpstreamStatus: input.UpstreamStatus,
		ErrorCode: input.ErrorCode, FirstTokenAt: first, CompletedAt: completedMS,
		Usage: input.Usage, TimingAccuracy: input.TimingAccuracy,
		QueueDurationUS: (queueEnd - request.queuedAt) * 1000,
		TotalDurationUS: (completedMS - request.acceptedAt) * 1000,
	}
	if prev := input.Previous; prev != nil {
		if attempt == nil || attempt.index != 1 || prev.ID != input.AttemptID || !validRetryFailure(prev) ||
			input.Status == StatusSucceeded || first != nil || input.Usage != nil ||
			prev.CompletedAt.UnixMilli() < attempt.startedAt || prev.CompletedAt.UnixMilli() > completedMS {
			return normalizedFinal{}, ErrInvalidInput
		}
		failed := *prev
		failed.CompletedAt = time.UnixMilli(prev.CompletedAt.UnixMilli()).UTC()
		normalized.Previous = &failed
		normalized.UpstreamStatus = prev.UpstreamStatus
	}
	if first != nil {
		ttft := (*first - request.acceptedAt) * 1000
		normalized.TTFTUS = &ttft
		if input.ErrorCode == "process_interrupted" && input.LastTokenAt == nil {
			return normalized, nil
		}
		last := completedMS
		if input.LastTokenAt != nil {
			last = input.LastTokenAt.UnixMilli()
			if last < *first || last > completedMS {
				return normalizedFinal{}, ErrInvalidInput
			}
		}
		generation := (last - *first) * 1000
		normalized.GenerationDurationUS = &generation
		if input.Usage != nil && generation > 0 {
			value := (input.Usage.OutputTokens*1_000_000_000 + generation/2) / generation
			normalized.OutputTPSMilli = &value
		}
	}
	return normalized, nil
}

func readRequestState(ctx context.Context, tx *sql.Tx, id string) (requestState, error) {
	var value requestState
	err := tx.QueryRowContext(ctx, `
SELECT status, accepted_at, queued_at, dispatched_at, first_token_at,
       api_key_id, logical_model_id, finalization_digest
FROM logical_requests WHERE id = ?`, id).Scan(
		&value.status, &value.acceptedAt, &value.queuedAt, &value.dispatchedAt,
		&value.firstTokenAt, &value.apiKeyID, &value.logicalModelID, &value.finalDigest,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return requestState{}, ErrNotFound
	}
	if err != nil {
		return requestState{}, fmt.Errorf("read logical request state: %w", err)
	}
	return value, nil
}

func readAttemptState(ctx context.Context, tx *sql.Tx, requestID, attemptID string) (attemptState, error) {
	var value attemptState
	err := tx.QueryRowContext(ctx, `
SELECT attempt_index, status, started_at, first_token_at, backend_id, physical_model_id
FROM backend_attempts WHERE id = ? AND request_id = ?`, attemptID, requestID).Scan(
		&value.index, &value.status, &value.startedAt, &value.firstTokenAt, &value.backendID, &value.physicalModelID,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return attemptState{}, ErrNotFound
	}
	if err != nil {
		return attemptState{}, fmt.Errorf("read backend attempt state: %w", err)
	}
	return value, nil
}

func finalDigest(value normalizedFinal) ([32]byte, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return [32]byte{}, fmt.Errorf("encode finalization: %w", err)
	}
	defer clear(encoded)
	return sha256.Sum256(encoded), nil
}

func validProtocolEndpoint(protocol Protocol, endpoint Endpoint) bool {
	return protocol == ProtocolOpenAI && (endpoint == EndpointChatCompletions || endpoint == EndpointResponses) ||
		protocol == ProtocolClaude && endpoint == EndpointMessages
}

func validID(value string) bool {
	if value == "" || value != strings.TrimSpace(value) || len(value) > maximumIDBytes {
		return false
	}
	for _, character := range []byte(value) {
		if character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' ||
			character >= '0' && character <= '9' || character == '_' || character == '-' ||
			character == '.' || character == ':' {
			continue
		}
		return false
	}
	return true
}

func validErrorCode(status FinalStatus, code string) bool {
	if status == StatusSucceeded {
		return code == ""
	}
	if code == "" || len(code) > maximumErrorCodeBytes {
		return false
	}
	for _, character := range []byte(code) {
		if character < 'a' || character > 'z' {
			if character < '0' || character > '9' {
				if character != '_' {
					return false
				}
			}
		}
	}
	_, allowed := allowedErrorCodes[code]
	return allowed
}

func validUsage(usage Usage) bool {
	if usage.InputTokens < 0 || usage.OutputTokens < 0 || usage.InputTokens > MaximumMeteredTokens ||
		usage.OutputTokens > MaximumMeteredTokens || usage.CachedInputTokens < 0 ||
		usage.CachedInputTokens > MaximumMeteredTokens {
		return false
	}
	return usage.Source == UsageUpstream && usage.Accuracy == UsageExact ||
		usage.Source == UsageTokenizer && usage.Accuracy == UsageExact ||
		usage.Source == UsageObservedEstimate && usage.Accuracy == UsageEstimated
}

func usageInput(usage *Usage) any {
	if usage == nil {
		return nil
	}
	return usage.InputTokens
}
func usageOutput(usage *Usage) any {
	if usage == nil {
		return nil
	}
	return usage.OutputTokens
}
func usageTotal(usage *Usage) any {
	if usage == nil {
		return nil
	}
	return usage.InputTokens + usage.OutputTokens
}
func usageSource(usage *Usage) UsageSource {
	if usage == nil {
		return "none"
	}
	return usage.Source
}
func usageAccuracy(usage *Usage) UsageAccuracy {
	if usage == nil {
		return "unknown"
	}
	return usage.Accuracy
}
func nullableInt(value *int64) any {
	if value == nil {
		return nil
	}
	return *value
}
func nullableString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func randomID(prefix string) (string, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return prefix + "_" + hex.EncodeToString(raw), nil
}
