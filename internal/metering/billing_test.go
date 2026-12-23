package metering

import (
	"context"
	"math/big"
	"testing"
	"time"
)

func TestFinalizeCreatesImmutableLedgerWithModelRateAndHalfUpRounding(t *testing.T) {
	fixture := newMeteringFixture(t)
	seedBillingPrice(t, fixture, false)
	ctx := context.Background()
	accepted := fixture.clock.Add(-10 * time.Millisecond)
	request, attempt := beginPricedAttempt(t, fixture, accepted)
	*fixture.clock = fixture.clock.Add(40 * time.Millisecond)
	if err := fixture.repository.Finalize(ctx, FinalizeInput{
		RequestID: request.ID, AttemptID: attempt.ID, Status: StatusSucceeded, HTTPStatus: 200,
		CompletedAt:    *fixture.clock,
		Usage:          &Usage{InputTokens: 3, OutputTokens: 2, Source: UsageUpstream, Accuracy: UsageExact},
		TimingAccuracy: TimingUnknown,
	}); err != nil {
		t.Fatal(err)
	}
	var versionID, assignmentID, currency, accuracy string
	var inputTokens, outputTokens, inputRate, outputRate, inputAmount, outputAmount, totalAmount int64
	if err := fixture.database.DB().QueryRow(`
SELECT pricing_version_id, price_assignment_id, currency, usage_accuracy,
       input_tokens, output_tokens, input_rate, output_rate,
       input_amount, output_amount, total_amount
FROM billing_ledger WHERE request_id = ?`, request.ID).Scan(
		&versionID, &assignmentID, &currency, &accuracy, &inputTokens, &outputTokens,
		&inputRate, &outputRate, &inputAmount, &outputAmount, &totalAmount,
	); err != nil {
		t.Fatal(err)
	}
	if versionID != "price-version-1" || assignmentID != "assignment-1" || currency != "CNY" ||
		accuracy != "exact" || inputTokens != 3 || outputTokens != 2 ||
		inputRate != 500 || outputRate != 250 || inputAmount != 2 || outputAmount != 1 || totalAmount != 3 {
		t.Fatalf("ledger=%s/%s/%s/%s %d/%d %d/%d %d/%d/%d", versionID, assignmentID, currency, accuracy, inputTokens, outputTokens, inputRate, outputRate, inputAmount, outputAmount, totalAmount)
	}
	if _, err := fixture.database.DB().Exec(`UPDATE billing_ledger SET total_amount = 4 WHERE request_id = ?`, request.ID); err == nil {
		t.Fatal("immutable billing ledger was updated")
	}
}

func TestFinalizeSkipsUnassignedOrDisallowedEstimatedUsage(t *testing.T) {
	t.Run("unassigned", func(t *testing.T) {
		fixture := newMeteringFixture(t)
		request, attempt := beginPricedAttempt(t, fixture, fixture.clock.Add(-time.Millisecond))
		if err := fixture.repository.Finalize(context.Background(), FinalizeInput{
			RequestID: request.ID, AttemptID: attempt.ID, Status: StatusSucceeded, HTTPStatus: 200,
			CompletedAt:    fixture.clock.Add(time.Millisecond),
			Usage:          &Usage{InputTokens: 1, OutputTokens: 1, Source: UsageUpstream, Accuracy: UsageExact},
			TimingAccuracy: TimingUnknown,
		}); err != nil {
			t.Fatal(err)
		}
		assertLedgerCount(t, fixture, 0)
	})

	t.Run("estimated not allowed", func(t *testing.T) {
		fixture := newMeteringFixture(t)
		seedBillingPrice(t, fixture, false)
		request, attempt := beginPricedAttempt(t, fixture, fixture.clock.Add(-time.Millisecond))
		if err := fixture.repository.Finalize(context.Background(), FinalizeInput{
			RequestID: request.ID, AttemptID: attempt.ID, Status: StatusSucceeded, HTTPStatus: 200,
			CompletedAt:    fixture.clock.Add(time.Millisecond),
			Usage:          &Usage{InputTokens: 1, OutputTokens: 1, Source: UsageObservedEstimate, Accuracy: UsageEstimated},
			TimingAccuracy: TimingUnknown,
		}); err != nil {
			t.Fatal(err)
		}
		assertLedgerCount(t, fixture, 0)
	})

	t.Run("estimated explicitly allowed", func(t *testing.T) {
		fixture := newMeteringFixture(t)
		seedBillingPrice(t, fixture, true)
		request, attempt := beginPricedAttempt(t, fixture, fixture.clock.Add(-time.Millisecond))
		if err := fixture.repository.Finalize(context.Background(), FinalizeInput{
			RequestID: request.ID, AttemptID: attempt.ID, Status: StatusSucceeded, HTTPStatus: 200,
			CompletedAt:    fixture.clock.Add(time.Millisecond),
			Usage:          &Usage{InputTokens: 1, OutputTokens: 1, Source: UsageObservedEstimate, Accuracy: UsageEstimated},
			TimingAccuracy: TimingUnknown,
		}); err != nil {
			t.Fatal(err)
		}
		assertLedgerCount(t, fixture, 1)
	})
}

func TestLedgerUsesAssignmentEffectiveWhenRequestWasAccepted(t *testing.T) {
	fixture := newMeteringFixture(t)
	seedBillingPrice(t, fixture, false)
	accepted := fixture.clock.Add(-10 * time.Millisecond)
	request, attempt := beginPricedAttempt(t, fixture, accepted)
	changeAt := accepted.Add(5 * time.Millisecond).UnixMilli()
	statements := []struct {
		query string
		args  []any
	}{
		{`INSERT INTO pricing_versions(id, plan_id, version, allow_estimated, default_input_rate, default_output_rate, created_at)
          VALUES ('price-version-2', 'price-plan-1', 2, 0, 900000, 900000, ?)`, []any{changeAt}},
		{`UPDATE price_assignments SET valid_until = ? WHERE id = 'assignment-1'`, []any{changeAt}},
		{`INSERT INTO price_assignments(id, api_key_id, pricing_version_id, valid_from, created_at)
          VALUES ('assignment-2', 'key-1', 'price-version-2', ?, ?)`, []any{changeAt, changeAt}},
	}
	for _, statement := range statements {
		if _, err := fixture.database.DB().Exec(statement.query, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	if err := fixture.repository.Finalize(context.Background(), FinalizeInput{
		RequestID: request.ID, AttemptID: attempt.ID, Status: StatusSucceeded, HTTPStatus: 200,
		CompletedAt:    fixture.clock.Add(time.Millisecond),
		Usage:          &Usage{InputTokens: 2, OutputTokens: 2, Source: UsageUpstream, Accuracy: UsageExact},
		TimingAccuracy: TimingUnknown,
	}); err != nil {
		t.Fatal(err)
	}
	var versionID string
	if err := fixture.database.DB().QueryRow(`SELECT pricing_version_id FROM billing_ledger WHERE request_id = ?`, request.ID).Scan(&versionID); err != nil {
		t.Fatal(err)
	}
	if versionID != "price-version-1" {
		t.Fatalf("ledger used %s, want accepted-time price-version-1", versionID)
	}
}

func TestApplicableLedgerFailureRollsBackUsageAndFinalization(t *testing.T) {
	fixture := newMeteringFixture(t)
	seedBillingPrice(t, fixture, false)
	request, attempt := beginPricedAttempt(t, fixture, fixture.clock.Add(-time.Millisecond))
	if _, err := fixture.database.DB().Exec(`
CREATE TRIGGER reject_test_ledger BEFORE INSERT ON billing_ledger
BEGIN SELECT RAISE(ABORT, 'reject ledger'); END;`); err != nil {
		t.Fatal(err)
	}
	err := fixture.repository.Finalize(context.Background(), FinalizeInput{
		RequestID: request.ID, AttemptID: attempt.ID, Status: StatusSucceeded, HTTPStatus: 200,
		CompletedAt:    fixture.clock.Add(time.Millisecond),
		Usage:          &Usage{InputTokens: 1, OutputTokens: 1, Source: UsageUpstream, Accuracy: UsageExact},
		TimingAccuracy: TimingUnknown,
	})
	if err == nil {
		t.Fatal("applicable ledger failure did not fail finalization")
	}
	var status string
	var usageCount int
	if err := fixture.database.DB().QueryRow(`SELECT status FROM logical_requests WHERE id = ?`, request.ID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if err := fixture.database.DB().QueryRow(`SELECT COUNT(*) FROM usage_records WHERE request_id = ?`, request.ID).Scan(&usageCount); err != nil {
		t.Fatal(err)
	}
	if status != "dispatched" || usageCount != 0 {
		t.Fatalf("partial finalization status/usage=%s/%d", status, usageCount)
	}
}

func TestRoundedTokenAmountUsesIntegerHalfUpWithoutOverflow(t *testing.T) {
	// 费率单位为纳单位/Token：800 = 0.8 元/每百万 Token。
	tests := []struct {
		tokens int64
		rate   int64
		want   int64
	}{
		{30000, 800, 24000},
		{1, 999, 1},
		{1, 1000, 1},
		{1_000_000_000, 9_000_000_000, 9_000_000_000_000_000},
	}
	for _, test := range tests {
		got, err := roundedTokenAmount(test.tokens, test.rate)
		if err != nil || got != test.want {
			t.Fatalf("roundedTokenAmount(%d,%d)=%d,%v want %d", test.tokens, test.rate, got, err, test.want)
		}
	}
	if got, err := roundedTokenAmount(1, 499); err != nil || got != 0 {
		t.Fatalf("roundedTokenAmount(1,499)=%d,%v want 0", got, err)
	}
	if _, err := roundedTokenAmount(1_000_000_000, 9_000_001_000); err == nil {
		t.Fatal("overflowing amount did not fail")
	}
	if _, err := roundedTokenAmount(1, 1_000_000_000_001); err == nil {
		t.Fatal("rate beyond maximum did not fail")
	}
}

func TestRoundedAmountHalfUpBoundaries(t *testing.T) {
	tests := []struct {
		numerator int64
		want      int64
	}{{0, 0}, {499, 0}, {500, 1}, {999, 1}, {1000, 1}, {1499, 1}, {1500, 2}}
	for _, test := range tests {
		got, err := roundedAmount(big.NewInt(test.numerator))
		if err != nil || got != test.want {
			t.Fatalf("roundedAmount(%d)=%d,%v want %d", test.numerator, got, err, test.want)
		}
	}
	if _, err := roundedAmount(new(big.Int).Lsh(big.NewInt(1), 80)); err == nil {
		t.Fatal("overflowing numerator did not fail")
	}
}

func beginPricedAttempt(t *testing.T, fixture meteringFixture, accepted time.Time) (Request, Attempt) {
	t.Helper()
	request, err := fixture.repository.BeginRequest(context.Background(), BeginRequestInput{
		APIKeyID: "key-1", APIKeyRevision: 1, Protocol: ProtocolOpenAI,
		Endpoint: EndpointChatCompletions, LogicalModelID: "logical-1", Priority: 3,
		AcceptedAt: accepted,
	})
	if err != nil {
		t.Fatal(err)
	}
	attempt, err := fixture.repository.BeginAttempt(context.Background(), BeginAttemptInput{
		RequestID: request.ID, BackendID: "backend-1", BackendRevision: 1, PhysicalModelID: "physical-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	return request, attempt
}

func seedBillingPrice(t *testing.T, fixture meteringFixture, allowEstimated bool) {
	t.Helper()
	allow := 0
	if allowEstimated {
		allow = 1
	}
	statements := []struct {
		query string
		args  []any
	}{
		{`INSERT INTO pricing_plans(id, name, currency, status, revision, created_at, updated_at)
          VALUES ('price-plan-1', 'Standard', 'CNY', 'active', 1, 1, 1)`, nil},
		{`INSERT INTO pricing_versions(id, plan_id, version, allow_estimated, default_input_rate, default_output_rate, created_at)
          VALUES ('price-version-1', 'price-plan-1', 1, ?, 100000, 200000, 1)`, []any{allow}},
		{`INSERT INTO pricing_model_rates(pricing_version_id, logical_model_id, input_rate, output_rate)
          VALUES ('price-version-1', 'logical-1', 500, 250)`, nil},
		{`INSERT INTO price_assignments(id, api_key_id, pricing_version_id, valid_from, created_at)
          VALUES ('assignment-1', 'key-1', 'price-version-1', 1, 1)`, nil},
	}
	for _, statement := range statements {
		if _, err := fixture.database.DB().Exec(statement.query, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
}

func assertLedgerCount(t *testing.T, fixture meteringFixture, want int) {
	t.Helper()
	var count int
	if err := fixture.database.DB().QueryRow(`SELECT COUNT(*) FROM billing_ledger`).Scan(&count); err != nil || count != want {
		t.Fatalf("ledger count=%d err=%v want=%d", count, err, want)
	}
}

func TestFinalizePricesCachedInputSeparately(t *testing.T) {
	seed := func(t *testing.T, fixture meteringFixture, cachedModelRate *int64, versionCachedRate *int64) {
		t.Helper()
		statements := []struct {
			query string
			args  []any
		}{
			{`INSERT INTO pricing_plans(id, name, currency, status, revision, created_at, updated_at)
              VALUES ('price-plan-1', 'Standard', 'CNY', 'active', 1, 1, 1)`, nil},
			{`INSERT INTO pricing_versions(id, plan_id, version, allow_estimated, default_input_rate, default_output_rate, default_cached_input_rate, created_at)
              VALUES ('price-version-1', 'price-plan-1', 1, 0, 800, 2800, ?, 1)`, []any{versionCachedRate}},
			{`INSERT INTO pricing_model_rates(pricing_version_id, logical_model_id, input_rate, output_rate, cached_input_rate)
              VALUES ('price-version-1', 'logical-1', 800, 2800, ?)`, []any{cachedModelRate}},
			{`INSERT INTO price_assignments(id, api_key_id, pricing_version_id, valid_from, created_at)
              VALUES ('assignment-1', 'key-1', 'price-version-1', 1, 1)`, nil},
		}
		for _, statement := range statements {
			if _, err := fixture.database.DB().Exec(statement.query, statement.args...); err != nil {
				t.Fatal(err)
			}
		}
	}
	finalize := func(t *testing.T, fixture meteringFixture, input, cached, output int64) {
		t.Helper()
		ctx := context.Background()
		request, attempt := beginPricedAttempt(t, fixture, fixture.clock.Add(-time.Millisecond))
		if err := fixture.repository.Finalize(ctx, FinalizeInput{
			RequestID: request.ID, AttemptID: attempt.ID, Status: StatusSucceeded, HTTPStatus: 200,
			CompletedAt: *fixture.clock, TimingAccuracy: TimingUnknown,
			Usage: &Usage{InputTokens: input, OutputTokens: output, CachedInputTokens: cached,
				Source: UsageUpstream, Accuracy: UsageExact},
		}); err != nil {
			t.Fatal(err)
		}
	}
	readLedger := func(t *testing.T, fixture meteringFixture) (inputAmount, outputAmount, totalAmount, cachedTokens, cachedRate, cachedAmount int64) {
		t.Helper()
		if err := fixture.database.DB().QueryRow(`
SELECT input_amount, output_amount, total_amount, cached_input_tokens,
       COALESCE(cached_input_rate, -1), cached_input_amount
FROM billing_ledger`).Scan(
			&inputAmount, &outputAmount, &totalAmount, &cachedTokens, &cachedRate, &cachedAmount,
		); err != nil {
			t.Fatal(err)
		}
		return
	}

	t.Run("blended single rounding", func(t *testing.T) {
		fixture := newMeteringFixture(t)
		cachedRate := int64(80)
		seed(t, fixture, &cachedRate, nil)
		// input=10000 cached=8000: round((2000*800 + 8000*80)/1000) = 2240;
		// output=1000*2800/1000 = 2800; cached 单列参考值 = round(8000*80/1000) = 640。
		finalize(t, fixture, 10000, 8000, 1000)
		inputAmount, outputAmount, totalAmount, cachedTokens, rate, cachedAmount := readLedger(t, fixture)
		if inputAmount != 2240 || outputAmount != 2800 || totalAmount != 5040 ||
			cachedTokens != 8000 || rate != 80 || cachedAmount != 640 {
			t.Fatalf("ledger amounts=%d/%d/%d cached=%d/%d/%d", inputAmount, outputAmount, totalAmount, cachedTokens, rate, cachedAmount)
		}
	})

	t.Run("cached beyond input is clamped", func(t *testing.T) {
		fixture := newMeteringFixture(t)
		cachedRate := int64(80)
		seed(t, fixture, &cachedRate, nil)
		finalize(t, fixture, 10000, 12000, 0)
		inputAmount, _, _, cachedTokens, _, cachedAmount := readLedger(t, fixture)
		if inputAmount != 800 || cachedTokens != 10000 || cachedAmount != 800 {
			t.Fatalf("clamped amounts=%d cached=%d/%d want 800/10000/800", inputAmount, cachedTokens, cachedAmount)
		}
	})

	t.Run("null cached rate falls back to input rate", func(t *testing.T) {
		fixture := newMeteringFixture(t)
		seed(t, fixture, nil, nil)
		// 全部按输入价：round((2000*800 + 8000*800)/1000) = 8000。
		finalize(t, fixture, 10000, 8000, 0)
		inputAmount, _, _, _, rate, cachedAmount := readLedger(t, fixture)
		if inputAmount != 8000 || rate != 800 || cachedAmount != 6400 {
			t.Fatalf("fallback amounts=%d cached rate/amount=%d/%d want 8000/800/6400", inputAmount, rate, cachedAmount)
		}
	})

	t.Run("model rate overrides version default zero", func(t *testing.T) {
		fixture := newMeteringFixture(t)
		modelCached := int64(80)
		versionCached := int64(0)
		seed(t, fixture, &modelCached, &versionCached)
		finalize(t, fixture, 10000, 8000, 0)
		inputAmount, _, _, _, rate, _ := readLedger(t, fixture)
		if inputAmount != 2240 || rate != 80 {
			t.Fatalf("model override amounts=%d rate=%d want 2240/80", inputAmount, rate)
		}
	})

	t.Run("version default zero makes hits free", func(t *testing.T) {
		fixture := newMeteringFixture(t)
		versionCached := int64(0)
		seed(t, fixture, nil, &versionCached)
		finalize(t, fixture, 10000, 8000, 0)
		inputAmount, _, _, _, rate, cachedAmount := readLedger(t, fixture)
		// 命中免费：round(2000*800/1000) = 1600。
		if inputAmount != 1600 || rate != 0 || cachedAmount != 0 {
			t.Fatalf("free cache amounts=%d rate/amount=%d/%d want 1600/0/0", inputAmount, rate, cachedAmount)
		}
	})
}

func TestUsageRecordStoresClampedCachedInputTokens(t *testing.T) {
	fixture := newMeteringFixture(t)
	seedBillingPrice(t, fixture, false)
	ctx := context.Background()
	accepted := fixture.clock.Add(-time.Millisecond)
	request, attempt := beginPricedAttempt(t, fixture, accepted)
	if err := fixture.repository.Finalize(ctx, FinalizeInput{
		RequestID: request.ID, AttemptID: attempt.ID, Status: StatusSucceeded, HTTPStatus: 200,
		CompletedAt: *fixture.clock, TimingAccuracy: TimingUnknown,
		Usage: &Usage{InputTokens: 10, OutputTokens: 2, CachedInputTokens: 15,
			Source: UsageUpstream, Accuracy: UsageExact},
	}); err != nil {
		t.Fatal(err)
	}
	var cached int64
	if err := fixture.database.DB().QueryRow(
		`SELECT cached_input_tokens FROM usage_records WHERE request_id = ?`, request.ID,
	).Scan(&cached); err != nil || cached != 10 {
		t.Fatalf("usage record cached=%d err=%v want 10 (clamped to input)", cached, err)
	}
	for _, from := range []time.Time{accepted, accepted.Truncate(time.Minute)} {
		for _, backend := range []string{"", "backend-1"} {
			report, err := fixture.repository.QueryUsage(ctx, UsageQuery{From: from, To: accepted.Truncate(time.Minute).Add(time.Minute), Bucket: BucketMinute, APIKeyID: "key-1", LogicalModelID: "logical-1", BackendID: backend})
			if err != nil || report.Summary.CachedInputTokens != 10 || report.Series[0].CachedInputTokens != 10 || report.ByBackend[0].CachedInputTokens != 10 || report.ByAPIKey[0].CachedInputTokens != 10 {
				t.Fatalf("usage from %s backend %s: %+v err=%v", from, backend, report, err)
			}
		}
	}

}

func TestMoneyHoldUsesNanoRateDenominator(t *testing.T) {
	f := newMeteringFixture(t)
	seedBillingPrice(t, f, false)
	ctx := context.Background()
	if _, err := f.database.DB().Exec(`INSERT INTO money_budgets VALUES('key-1','CNY',100,1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.repository.BeginRequest(ctx, BeginRequestInput{
		APIKeyID: "key-1", APIKeyRevision: 1, Protocol: ProtocolOpenAI,
		Endpoint: EndpointChatCompletions, LogicalModelID: "logical-1", QuotaReservedTokens: 10,
	}); err != nil {
		t.Fatal(err)
	}
	var amount int64
	if err := f.database.DB().QueryRow(`SELECT amount FROM money_holds`).Scan(&amount); err != nil || amount != 5 {
		t.Fatalf("hold amount=%d err=%v want 5 (10 tokens x 500 nanounits / 1000)", amount, err)
	}
}

func TestMonetaryBudgetConcurrentAdmissionAndRecovery(t *testing.T) {
	f := newMeteringFixture(t)
	seedBillingPrice(t, f, false)
	ctx := context.Background()
	if _, err := f.database.DB().Exec(`INSERT INTO money_budgets VALUES('key-1','CNY',5,1)`); err != nil {
		t.Fatal(err)
	}
	admit := func() (Request, error) {
		return f.repository.BeginRequest(ctx, BeginRequestInput{APIKeyID: "key-1", APIKeyRevision: 1, Protocol: ProtocolOpenAI, Endpoint: EndpointChatCompletions, LogicalModelID: "logical-1", QuotaReservedTokens: 10})
	}
	results := make(chan error, 8)
	for range 8 {
		go func() { _, err := admit(); results <- err }()
	}
	accepted := 0
	for range 8 {
		err := <-results
		if err == nil {
			accepted++
		} else if err != ErrMoneyBudget {
			t.Fatal(err)
		}
	}
	if accepted != 1 {
		t.Fatalf("admitted %d", accepted)
	}
	if err := f.repository.RecoverInterrupted(ctx); err != nil {
		t.Fatal(err)
	}
	req, err := admit()
	if err != nil {
		t.Fatal(err)
	}
	a, err := f.repository.BeginAttempt(ctx, BeginAttemptInput{RequestID: req.ID, BackendID: "backend-1", BackendRevision: 1, PhysicalModelID: "physical-1"})
	if err != nil {
		t.Fatal(err)
	}
	err = f.repository.Finalize(ctx, FinalizeInput{RequestID: req.ID, AttemptID: a.ID, Status: StatusSucceeded, HTTPStatus: 200, Usage: &Usage{InputTokens: 10, OutputTokens: 0, Source: UsageUpstream, Accuracy: UsageExact}, TimingAccuracy: TimingUnknown, CompletedAt: *f.clock})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admit(); err != ErrMoneyBudget {
		t.Fatalf("settled balance: %v", err)
	}
	var held, spent int64
	if err := f.database.DB().QueryRow(`SELECT (SELECT count(*) FROM money_holds),spent FROM money_month_usage WHERE currency='CNY'`).Scan(&held, &spent); err != nil || held != 0 || spent != 5 {
		t.Fatal(held, spent, err)
	}
}
