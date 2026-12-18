package metering

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/store"
)

type meteringFixture struct {
	repository *Repository
	database   *store.Store
	clock      *time.Time
}

func newMeteringFixture(t testing.TB) meteringFixture {
	t.Helper()
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "metering.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	seedMeteringParents(t, database.DB())
	now := time.UnixMilli(1_700_000_000_010).UTC()
	var mu sync.Mutex
	counters := map[string]int{}
	repository, err := NewRepository(database.DB(), WithClock(func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}), WithIDGenerator(func(prefix string) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		counters[prefix]++
		return fmt.Sprintf("%s-test-%d", prefix, counters[prefix]), nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	return meteringFixture{repository: repository, database: database, clock: &now}
}

func seedMeteringParents(t testing.TB, database *sql.DB) {
	t.Helper()
	ctx := context.Background()
	statements := []string{
		`INSERT INTO backends(id, name, base_url, configured_provider, enabled, revision, created_at, updated_at)
         VALUES ('backend-1', 'Backend One', 'http://127.0.0.1:8000', 'auto', 0, 1, 1, 1)`,
		`INSERT INTO backends(id, name, base_url, configured_provider, enabled, revision, created_at, updated_at)
         VALUES ('backend-2', 'Backend Two', 'http://127.0.0.1:8001', 'auto', 0, 1, 1, 1)`,
		`INSERT INTO physical_models(id, backend_id, upstream_model_id, availability, first_seen_at, last_seen_at)
         VALUES ('physical-1', 'backend-1', 'model-1', 'available', 1, 1)`,
		`INSERT INTO logical_models(id, name, enabled, revision, created_at, updated_at)
         VALUES ('logical-1', 'logical/chat', 1, 1, 1, 1)`,
		`INSERT INTO api_keys(id, name, public_id, priority, status, revision, created_at, updated_at)
         VALUES ('key-1', 'Metered Key', 'AbCdEfGhIjKlMnOp', 3, 'active', 1, 1, 1)`,
	}
	for _, statement := range statements {
		if _, err := database.ExecContext(ctx, statement); err != nil {
			t.Fatalf("seed metering parent: %v", err)
		}
	}
}

func TestRepositoryPersistsRequestAttemptTimingAndExactUsageAtomically(t *testing.T) {
	fixture := newMeteringFixture(t)
	ctx := context.Background()
	accepted := fixture.clock.Add(-10 * time.Millisecond)
	request, err := fixture.repository.BeginRequest(ctx, BeginRequestInput{
		APIKeyID: "key-1", APIKeyRevision: 1, Protocol: ProtocolOpenAI,
		Endpoint: EndpointChatCompletions, LogicalModelID: "logical-1", Priority: 3,
		AcceptedAt: accepted,
	})
	if err != nil || request.ID != "lr-test-1" {
		t.Fatalf("request=%+v err=%v", request, err)
	}
	*fixture.clock = fixture.clock.Add(10 * time.Millisecond)
	attempt, err := fixture.repository.BeginAttempt(ctx, BeginAttemptInput{
		RequestID: request.ID, BackendID: "backend-1", BackendRevision: 1, PhysicalModelID: "physical-1",
	})
	if err != nil || attempt.ID != "ba-test-1" || attempt.AttemptIndex != 1 {
		t.Fatalf("attempt=%+v err=%v", attempt, err)
	}
	// A complete catalog refresh may retire the model while generation is active.
	if _, err := fixture.database.DB().Exec("DELETE FROM physical_models WHERE id='physical-1'"); err != nil {
		t.Fatal(err)
	}
	first := fixture.clock.Add(10 * time.Millisecond)
	if err := fixture.repository.MarkFirstToken(ctx, request.ID, attempt.ID, first); err != nil {
		t.Fatal(err)
	}
	*fixture.clock = fixture.clock.Add(60 * time.Millisecond)
	completed := *fixture.clock
	final := FinalizeInput{
		RequestID: request.ID, AttemptID: attempt.ID, Status: StatusSucceeded,
		HTTPStatus: 200, FirstTokenAt: &first, CompletedAt: completed,
		Usage:          &Usage{InputTokens: 5, OutputTokens: 2, Source: UsageUpstream, Accuracy: UsageExact},
		TimingAccuracy: TimingExact,
	}
	if err := fixture.repository.Finalize(ctx, final); err != nil {
		t.Fatal(err)
	}
	if err := fixture.repository.Finalize(ctx, final); err != nil {
		t.Fatalf("identical finalization was not idempotent: %v", err)
	}
	conflict := final
	conflict.Usage = &Usage{InputTokens: 5, OutputTokens: 3, Source: UsageUpstream, Accuracy: UsageExact}
	if err := fixture.repository.Finalize(ctx, conflict); !errors.Is(err, ErrFinalizationConflict) {
		t.Fatalf("conflicting finalization error = %v", err)
	}

	var status, source, accuracy, timing string
	var input, output, total, queueUS, ttftUS, durationUS, generationUS, tps int64
	var attempts int
	err = fixture.database.DB().QueryRowContext(ctx, `
SELECT status, attempt_count, input_tokens, output_tokens, total_tokens,
       usage_source, usage_accuracy, timing_accuracy, queue_duration_us,
       ttft_us, total_duration_us, generation_duration_us, output_tps_milli
FROM logical_requests WHERE id = ?`, request.ID).Scan(
		&status, &attempts, &input, &output, &total, &source, &accuracy, &timing,
		&queueUS, &ttftUS, &durationUS, &generationUS, &tps,
	)
	if err != nil {
		t.Fatal(err)
	}
	if status != "succeeded" || attempts != 1 || input != 5 || output != 2 || total != 7 ||
		source != "upstream" || accuracy != "exact" || timing != "exact" ||
		queueUS != 10_000 || ttftUS != 30_000 || durationUS != 80_000 || generationUS != 50_000 || tps != 40_000 {
		t.Fatalf("request metrics=%s/%d %d/%d/%d %s/%s/%s %d/%d/%d/%d/%d", status, attempts, input, output, total, source, accuracy, timing, queueUS, ttftUS, durationUS, generationUS, tps)
	}
	var usageCount int
	if err := fixture.database.DB().QueryRowContext(ctx, `SELECT count(*) FROM usage_records WHERE request_id = ?`, request.ID).Scan(&usageCount); err != nil || usageCount != 1 {
		t.Fatalf("usage count=%d err=%v", usageCount, err)
	}
	if _, err := fixture.database.DB().ExecContext(ctx, `UPDATE usage_records SET output_tokens = 9 WHERE request_id = ?`, request.ID); err == nil {
		t.Fatal("immutable usage record was updated")
	}
	if _, err := fixture.database.DB().ExecContext(ctx, `DELETE FROM logical_requests WHERE id = ?`, request.ID); err == nil {
		t.Fatal("retained logical request was deleted")
	}
}

func TestRepositoryFinalizesQueueFailureWithoutAttemptOrUsage(t *testing.T) {
	fixture := newMeteringFixture(t)
	ctx := context.Background()
	request, err := fixture.repository.BeginRequest(ctx, BeginRequestInput{
		APIKeyID: "key-1", APIKeyRevision: 1, Protocol: ProtocolClaude,
		Endpoint: EndpointMessages, LogicalModelID: "logical-1", Priority: 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	*fixture.clock = fixture.clock.Add(25 * time.Millisecond)
	final := FinalizeInput{
		RequestID: request.ID, Status: StatusFailed, HTTPStatus: 429,
		ErrorCode: "queue_full", CompletedAt: *fixture.clock, TimingAccuracy: TimingUnknown,
	}
	if err := fixture.repository.Finalize(ctx, final); err != nil {
		t.Fatal(err)
	}
	var status, source string
	var tokens any
	var queueUS int64
	if err := fixture.database.DB().QueryRowContext(ctx, `
SELECT status, usage_source, input_tokens, queue_duration_us FROM logical_requests WHERE id = ?`, request.ID).Scan(
		&status, &source, &tokens, &queueUS,
	); err != nil {
		t.Fatal(err)
	}
	if status != "failed" || source != "none" || tokens != nil || queueUS != 25_000 {
		t.Fatalf("queue failure=%s/%s/%v/%d", status, source, tokens, queueUS)
	}
}

func TestRepositoryRejectsInvalidTransitionsAndRollsBack(t *testing.T) {
	fixture := newMeteringFixture(t)
	ctx := context.Background()
	request, err := fixture.repository.BeginRequest(ctx, BeginRequestInput{
		APIKeyID: "key-1", APIKeyRevision: 1, Protocol: ProtocolOpenAI,
		Endpoint: EndpointChatCompletions, LogicalModelID: "logical-1", Priority: 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.repository.BeginAttempt(ctx, BeginAttemptInput{
		RequestID: request.ID, BackendID: "backend-2", BackendRevision: 1, PhysicalModelID: "physical-1",
	}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("mismatched backend error = %v", err)
	}
	var attempts int
	var status string
	if err := fixture.database.DB().QueryRowContext(ctx, `SELECT status, attempt_count FROM logical_requests WHERE id = ?`, request.ID).Scan(&status, &attempts); err != nil || status != "queued" || attempts != 0 {
		t.Fatalf("failed attempt transaction changed request=%s/%d err=%v", status, attempts, err)
	}
	if err := fixture.repository.Finalize(ctx, FinalizeInput{
		RequestID: request.ID, Status: StatusSucceeded, HTTPStatus: 200,
		ErrorCode: "", Usage: &Usage{InputTokens: 1, OutputTokens: 1, Source: UsageUpstream, Accuracy: UsageExact},
		TimingAccuracy: TimingUnknown,
	}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("usage without attempt error = %v", err)
	}
	if err := fixture.repository.Finalize(ctx, FinalizeInput{
		RequestID: request.ID, Status: StatusFailed, HTTPStatus: 500,
		ErrorCode: "attacker_controlled", TimingAccuracy: TimingUnknown,
	}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("unbounded error code error = %v", err)
	}
}

func TestRepositoryRejectsInvalidInputsBeforeWrites(t *testing.T) {
	fixture := newMeteringFixture(t)
	tests := []BeginRequestInput{
		{},
		{APIKeyID: "key-1", APIKeyRevision: 1, Protocol: ProtocolClaude, Endpoint: EndpointChatCompletions, LogicalModelID: "logical-1", Priority: 3},
		{APIKeyID: "key-1", APIKeyRevision: 1, Protocol: ProtocolOpenAI, Endpoint: EndpointChatCompletions, LogicalModelID: "logical-1", Priority: 11},
		{APIKeyID: " key-1", APIKeyRevision: 1, Protocol: ProtocolOpenAI, Endpoint: EndpointChatCompletions, LogicalModelID: "logical-1", Priority: 3},
	}
	for _, input := range tests {
		if _, err := fixture.repository.BeginRequest(context.Background(), input); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("input=%+v error=%v", input, err)
		}
	}
}

func TestRepositoryUsageTotalsCountsRequestsAndSettledTokensInAcceptedWindow(t *testing.T) {
	fixture := newMeteringFixture(t)
	ctx := context.Background()
	accepted := *fixture.clock
	request, err := fixture.repository.BeginRequest(ctx, BeginRequestInput{
		APIKeyID: "key-1", APIKeyRevision: 1, Protocol: ProtocolOpenAI,
		Endpoint: EndpointChatCompletions, LogicalModelID: "logical-1", Priority: 3,
		AcceptedAt: accepted,
	})
	if err != nil {
		t.Fatal(err)
	}
	attempt, err := fixture.repository.BeginAttempt(ctx, BeginAttemptInput{
		RequestID: request.ID, BackendID: "backend-1", BackendRevision: 1, PhysicalModelID: "physical-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	*fixture.clock = fixture.clock.Add(time.Millisecond)
	if err := fixture.repository.Finalize(ctx, FinalizeInput{
		RequestID: request.ID, AttemptID: attempt.ID, Status: StatusSucceeded, HTTPStatus: http.StatusOK,
		CompletedAt: *fixture.clock, TimingAccuracy: TimingUnknown,
		Usage: &Usage{InputTokens: 5, OutputTokens: 2, Source: UsageUpstream, Accuracy: UsageExact},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.repository.BeginRequest(ctx, BeginRequestInput{
		APIKeyID: "key-1", APIKeyRevision: 1, Protocol: ProtocolClaude,
		Endpoint: EndpointMessages, LogicalModelID: "logical-1", Priority: 3,
		AcceptedAt: accepted.Add(time.Millisecond),
	}); err != nil {
		t.Fatal(err)
	}
	requests, tokens, err := fixture.repository.UsageTotals(ctx, "key-1", accepted.Add(-time.Second), accepted.Add(time.Second))
	if err != nil || requests != 2 || tokens != 7 {
		t.Fatalf("usage totals=%d/%d err=%v", requests, tokens, err)
	}
	requests, tokens, err = fixture.repository.UsageTotals(ctx, "key-1", accepted.Add(time.Hour), accepted.Add(2*time.Hour))
	if err != nil || requests != 0 || tokens != 0 {
		t.Fatalf("empty usage totals=%d/%d err=%v", requests, tokens, err)
	}
	if _, _, err := fixture.repository.UsageTotals(ctx, " key-1", accepted, accepted.Add(time.Second)); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("invalid usage totals error=%v", err)
	}
}
