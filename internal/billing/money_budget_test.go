package billing

import (
	"errors"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/metering"
)

func TestMonthlyBudgetUsesEffectiveCacheRate(t *testing.T) {
	cache, zero, higher := int64(100), int64(0), int64(200)
	for _, tc := range []struct {
		name          string
		override      *int64
		limit, amount int64
	}{
		{"inherited zero budget", nil, 0, 100},
		{"inherited exact budget", nil, 100, 100},
		{"model surcharge", &higher, 200, 200},
		{"explicit free", &zero, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBillingFixture(t)
			p, err := f.repository.CreatePlan(f.ctx, CreatePlanInput{Name: "Cache", Currency: "CNY", Version: VersionInput{
				DefaultInputRate: 800, DefaultOutputRate: 2800, DefaultCachedInputRate: &cache,
				ModelRates: []ModelRate{{LogicalModelID: "logical-1", CachedInputRate: tc.override}},
			}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = f.repository.SetAssignment(f.ctx, "key-1", "", p.Versions[0].ID); err != nil {
				t.Fatal(err)
			}
			if _, err = f.repository.SaveMoneyBudget(f.ctx, MoneyBudget{APIKeyID: "key-1", Currency: "CNY", Limit: &tc.limit}); err != nil {
				t.Fatal(err)
			}
			meter, err := metering.NewRepository(f.database.DB(), metering.WithClock(func() time.Time { return *f.now }))
			if err != nil {
				t.Fatal(err)
			}
			input := metering.BeginRequestInput{APIKeyID: "key-1", APIKeyRevision: 1, Protocol: metering.ProtocolOpenAI, Endpoint: metering.EndpointChatCompletions, LogicalModelID: "logical-1", QuotaReservedTokens: 1000}
			check := func(spent, held int64) {
				t.Helper()
				b, err := f.repository.MoneyBudget(f.ctx, "key-1", "CNY")
				if err != nil || b.Spent != spent || b.Held != held {
					t.Fatalf("spent=%d held=%d want=%d/%d err=%v", b.Spent, b.Held, spent, held, err)
				}
			}
			reject := func() {
				t.Helper()
				if _, err := meter.BeginRequest(f.ctx, input); !errors.Is(err, metering.ErrMoneyBudget) {
					t.Fatalf("expected exhausted budget, got %v", err)
				}
			}
			if tc.amount > tc.limit {
				reject()
				check(0, 0)
				return
			}
			req, err := meter.BeginRequest(f.ctx, input)
			if err != nil {
				t.Fatal(err)
			}
			check(0, tc.amount)
			if tc.amount > 0 {
				reject()
			}
			attempt, err := meter.BeginAttempt(f.ctx, metering.BeginAttemptInput{RequestID: req.ID, BackendID: "backend-1", BackendRevision: 1, PhysicalModelID: "physical-1"})
			if err != nil {
				t.Fatal(err)
			}
			err = meter.Finalize(f.ctx, metering.FinalizeInput{
				RequestID: req.ID, AttemptID: attempt.ID, Status: metering.StatusSucceeded, HTTPStatus: 200, TimingAccuracy: metering.TimingUnknown,
				Usage: &metering.Usage{InputTokens: 1000, CachedInputTokens: 1000, Source: metering.UsageUpstream, Accuracy: metering.UsageExact},
			})
			if err != nil {
				t.Fatal(err)
			}
			check(tc.amount, 0)
			if tc.amount > 0 {
				reject()
			}
		})
	}
}
