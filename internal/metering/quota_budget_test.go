package metering

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
	"github.com/AkaseToshiyuki/TokenManager/internal/quota"
	"github.com/AkaseToshiyuki/TokenManager/internal/store"
)

func TestQuotaBudgetSurvivesUnknownUsageAndStorageRestartWithoutBilling(t *testing.T) {
	fixture := newMeteringFixture(t)
	seedBillingPrice(t, fixture, false)
	ctx := context.Background()
	accepted := *fixture.clock
	request, err := fixture.repository.BeginRequest(ctx, BeginRequestInput{APIKeyID: "key-1", APIKeyRevision: 1, Protocol: ProtocolOpenAI, Endpoint: EndpointChatCompletions, LogicalModelID: "logical-1", Priority: 3, AcceptedAt: accepted, QuotaReservedTokens: 80})
	if err != nil {
		t.Fatal(err)
	}
	attempt, err := fixture.repository.BeginAttempt(ctx, BeginAttemptInput{RequestID: request.ID, BackendID: "backend-1", BackendRevision: 1, PhysicalModelID: "physical-1"})
	if err != nil {
		t.Fatal(err)
	}
	final := FinalizeInput{RequestID: request.ID, AttemptID: attempt.ID, Status: StatusCanceled, HTTPStatus: 499, ErrorCode: "client_canceled", CompletedAt: accepted.Add(time.Millisecond), TimingAccuracy: TimingUnknown}
	if err := fixture.repository.Finalize(ctx, final); err != nil {
		t.Fatal(err)
	}
	if err := fixture.repository.Finalize(ctx, final); err != nil {
		t.Fatal(err)
	}
	assertLedgerCount(t, fixture, 0)
	var charge int64
	var usageCount int
	if err := fixture.database.DB().QueryRow(`SELECT quota_charge_tokens FROM logical_requests WHERE id=?`, request.ID).Scan(&charge); err != nil || charge != 80 {
		t.Fatalf("charge=%d err=%v", charge, err)
	}
	if err := fixture.database.DB().QueryRow(`SELECT COUNT(*) FROM usage_records`).Scan(&usageCount); err != nil || usageCount != 0 {
		t.Fatal("budget fabricated usage")
	}
	if _, err := fixture.database.DB().Exec(`UPDATE logical_requests SET quota_reserved_tokens=0 WHERE id=?`, request.ID); err == nil {
		t.Fatal("mutated immutable reservation")
	}
	path := fixture.database.Path()
	if err := fixture.database.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := store.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	repository, err := NewRepository(reopened.DB())
	if err != nil {
		t.Fatal(err)
	}
	requests, tokens, err := repository.UsageTotals(ctx, "key-1", accepted.Add(-time.Second), accepted.Add(time.Second))
	if err != nil || requests != 1 || tokens != 80 {
		t.Fatalf("restart baseline=%d/%d err=%v", requests, tokens, err)
	}
	limit := int64(80)
	_, err = quota.NewLimiter(repository).Admit(ctx, "key-1", apikey.Limits{DailyTokenLimit: &limit}, 1, accepted)
	var exceeded *quota.ExceededError
	if !errors.As(err, &exceeded) || exceeded.Kind != quota.KindDaily {
		t.Fatalf("restart bypassed budget: %v", err)
	}
}

func TestQuotaBudgetReconcilesKnownUsageAndUndispatchedFinals(t *testing.T) {
	for _, tc := range []struct {
		name     string
		dispatch bool
		usage    *Usage
		want     int64
	}{
		{"exact", true, &Usage{InputTokens: 5, OutputTokens: 2, Source: UsageUpstream, Accuracy: UsageExact}, 7},
		{"exact zero", true, &Usage{Source: UsageUpstream, Accuracy: UsageExact}, 0},
		{"unknown", true, nil, 80},
		{"queued cancel", false, nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newMeteringFixture(t)
			ctx := context.Background()
			accepted := *fixture.clock
			request, err := fixture.repository.BeginRequest(ctx, BeginRequestInput{APIKeyID: "key-1", APIKeyRevision: 1, Protocol: ProtocolOpenAI, Endpoint: EndpointChatCompletions, LogicalModelID: "logical-1", AcceptedAt: accepted, QuotaReservedTokens: 80})
			if err != nil {
				t.Fatal(err)
			}
			_, tokens, err := fixture.repository.UsageTotals(ctx, "key-1", accepted.Add(-time.Second), accepted.Add(time.Second))
			if err != nil || tokens != 80 {
				t.Fatalf("inflight budget=%d err=%v", tokens, err)
			}
			var attemptID string
			if tc.dispatch {
				attempt, err := fixture.repository.BeginAttempt(ctx, BeginAttemptInput{RequestID: request.ID, BackendID: "backend-1", BackendRevision: 1, PhysicalModelID: "physical-1"})
				if err != nil {
					t.Fatal(err)
				}
				attemptID = attempt.ID
			}
			if err := fixture.repository.Finalize(ctx, FinalizeInput{RequestID: request.ID, AttemptID: attemptID, Status: StatusCanceled, HTTPStatus: 499, ErrorCode: "client_canceled", CompletedAt: accepted.Add(time.Millisecond), Usage: tc.usage, TimingAccuracy: TimingUnknown}); err != nil {
				t.Fatal(err)
			}
			requests, tokens, err := fixture.repository.UsageTotals(ctx, "key-1", accepted.Add(-time.Second), accepted.Add(time.Second))
			if err != nil || requests != 1 || tokens != tc.want {
				t.Fatalf("final baseline=%d/%d err=%v want=%d", requests, tokens, err, tc.want)
			}
		})
	}
}
