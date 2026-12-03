package metering

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestQueryUsageAggregatesAndFillsBuckets(t *testing.T) {
	fixture := newMeteringFixture(t)
	ctx := context.Background()

	accepted := fixture.clock.Add(-10 * time.Millisecond)
	request, err := fixture.repository.BeginRequest(ctx, BeginRequestInput{
		APIKeyID: "key-1", APIKeyRevision: 1, Protocol: ProtocolOpenAI,
		Endpoint: EndpointChatCompletions, LogicalModelID: "logical-1", Priority: 3,
		AcceptedAt: accepted,
	})
	if err != nil {
		t.Fatal(err)
	}
	*fixture.clock = fixture.clock.Add(10 * time.Millisecond)
	attempt, err := fixture.repository.BeginAttempt(ctx, BeginAttemptInput{
		RequestID: request.ID, BackendID: "backend-1", BackendRevision: 1, PhysicalModelID: "physical-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	first := fixture.clock.Add(20 * time.Millisecond)
	last := first.Add(10 * time.Millisecond)
	*fixture.clock = fixture.clock.Add(60 * time.Millisecond)
	if err := fixture.repository.Finalize(ctx, FinalizeInput{
		RequestID: request.ID, AttemptID: attempt.ID, Status: StatusSucceeded, HTTPStatus: 200,
		FirstTokenAt: &first, LastTokenAt: &last, CompletedAt: *fixture.clock,
		Usage:          &Usage{InputTokens: 8, OutputTokens: 2, Source: UsageUpstream, Accuracy: UsageExact},
		TimingAccuracy: TimingExact,
	}); err != nil {
		t.Fatal(err)
	}

	*fixture.clock = fixture.clock.Add(70 * time.Second)
	failed, err := fixture.repository.BeginRequest(ctx, BeginRequestInput{
		APIKeyID: "key-1", APIKeyRevision: 1, Protocol: ProtocolClaude,
		Endpoint: EndpointMessages, LogicalModelID: "logical-1", Priority: 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	*fixture.clock = fixture.clock.Add(25 * time.Millisecond)
	if err := fixture.repository.Finalize(ctx, FinalizeInput{
		RequestID: failed.ID, Status: StatusFailed, HTTPStatus: 429,
		ErrorCode: "queue_full", CompletedAt: *fixture.clock, TimingAccuracy: TimingUnknown,
	}); err != nil {
		t.Fatal(err)
	}

	from := time.UnixMilli(accepted.UnixMilli() / minuteMilliseconds * minuteMilliseconds)
	report, err := fixture.repository.QueryUsage(ctx, UsageQuery{
		From: from, To: from.Add(3 * time.Minute), Bucket: BucketMinute,
	})
	if err != nil {
		t.Fatal(err)
	}
	if report.Summary.Requests != 2 || report.Summary.Succeeded != 1 || report.Summary.Failed != 1 ||
		report.Summary.MeteredRequests != 1 || report.Summary.InputTokens != 8 || report.Summary.OutputTokens != 2 ||
		report.Summary.TotalTokens != 10 || report.Summary.ExactTokens != 10 || report.Summary.EstimatedTokens != 0 ||
		report.Summary.AverageQueueUS == nil || *report.Summary.AverageQueueUS != 17_500 {
		t.Fatalf("summary=%+v", report.Summary)
	}
	if len(report.Series) != 3 || report.Series[0].Requests != 1 || report.Series[1].Requests != 1 ||
		report.Series[2].Requests != 0 {
		t.Fatalf("series=%+v", report.Series)
	}
	if len(report.ByAPIKey) != 1 || report.ByAPIKey[0].Name != "Metered Key" ||
		len(report.ByModel) != 1 || report.ByModel[0].Name != "logical/chat" ||
		len(report.ByBackend) != 1 || report.ByBackend[0].Name != "Backend One" ||
		report.ByBackend[0].Requests != 1 || report.ByBackend[0].TotalTokens != 10 {
		t.Fatalf("dimensions=%+v/%+v/%+v", report.ByAPIKey, report.ByModel, report.ByBackend)
	}

	for _, metric := range []*int64{report.Summary.AverageOutputTPSM, report.ByBackend[0].AverageOutputTPSM} {
		if metric == nil || *metric != 200000 {
			t.Fatalf("expected 200 tokens/s over 10ms, got %v", metric)
		}
	}

	for _, tt := range []struct {
		key, model string
		count      int64
	}{{"key-1", "logical-1", 1}, {"other", "logical-1", 0}, {"key-1", "other", 0}} {
		stats, err := fixture.repository.ModelStats(ctx, tt.key, tt.model)
		if err != nil || stats.Requests != tt.count || stats.SpeedSamples != tt.count || (tt.count == 1 && (stats.AverageOutputTPSMilli == nil || *stats.AverageOutputTPSMilli != 200000)) || (tt.count == 0 && stats.AverageOutputTPSMilli != nil) {
			t.Fatalf("key/model stats %+v err=%v", stats, err)
		}
	}
	backendReport, err := fixture.repository.QueryUsage(ctx, UsageQuery{
		From: from, To: from.Add(3 * time.Minute), Bucket: BucketMinute, BackendID: "backend-1",
	})
	if err != nil || backendReport.Summary.Requests != 1 || backendReport.Summary.Failed != 0 {
		t.Fatalf("backend-filtered report=%+v err=%v", backendReport.Summary, err)
	}
	*fixture.clock = fixture.clock.Add(48 * time.Hour)
	for _, bucket := range []UsageBucket{BucketMinute, BucketHour, BucketDay} {
		for _, backend := range []string{"", "backend-1"} {
			q := UsageQuery{From: from.Truncate(time.Hour), To: from.Add(time.Hour).Truncate(time.Hour), Bucket: bucket, BackendID: backend}
			run, err := fixture.repository.QueryUsage(ctx, q)
			if err != nil {
				t.Fatal(err)
			}
			args := usageQueryArguments(q)
			sum, e := queryLogicalUsageMetrics(ctx, fixture.database.DB(), logicalUsageWhere, args...)
			if e != nil || !reflect.DeepEqual(sum, run.Summary) {
				t.Fatalf("raw summary %v %v", sum, e)
			}
			series, e := queryUsageSeries(ctx, fixture.database.DB(), q, usageBucketMilliseconds(bucket), args)
			if e != nil || !reflect.DeepEqual(series, run.Series) {
				t.Fatalf("raw series %v", e)
			}
			keys, e := queryLogicalDimensions(ctx, fixture.database.DB(), "api_keys", "api_key_id", logicalUsageWhere, args)
			if e != nil || !reflect.DeepEqual(keys, run.ByAPIKey) {
				t.Fatalf("raw keys %v", e)
			}
			models, e := queryLogicalDimensions(ctx, fixture.database.DB(), "logical_models", "logical_model_id", logicalUsageWhere, args)
			if e != nil || !reflect.DeepEqual(models, run.ByModel) {
				t.Fatalf("raw models %v", e)
			}
			backends, e := queryBackendDimensions(ctx, fixture.database.DB(), q)
			if e != nil || !reflect.DeepEqual(backends, run.ByBackend) {
				t.Fatalf("raw attempts %v", e)
			}
		}
	}
	if n, err := fixture.repository.PruneTiming(ctx, 10); n != 0 || err != nil {
		t.Fatal(n, err)
	}
	if _, err := fixture.database.DB().Exec("UPDATE statistics_retention SET days=1"); err != nil {
		t.Fatal(err)
	}
	if n, err := fixture.repository.PruneTiming(ctx, 10); n != 2 || err != nil {
		t.Fatal(n, err)
	}
	if n, err := fixture.repository.PruneTiming(ctx, 10); n != 0 || err != nil {
		t.Fatal(n, err)
	}
	after, err := fixture.repository.QueryUsage(ctx, UsageQuery{From: from, To: from.Add(3 * time.Minute), Bucket: BucketMinute})
	if err != nil || !reflect.DeepEqual(after.Summary, report.Summary) {
		t.Fatalf("archive summary %v %v", after.Summary, err)
	}
	_, err = fixture.repository.QueryUsage(ctx, UsageQuery{From: from.Add(time.Millisecond), To: from.Add(3 * time.Minute), Bucket: BucketMinute})
	if !errors.Is(err, ErrArchivedGranularity) {
		t.Fatal(err)
	}
	if _, err := fixture.database.DB().Exec("UPDATE logical_requests SET total_tokens=0 WHERE id=?", request.ID); err == nil {
		t.Fatal("archive allowed finalized usage mutation")
	}

}

func TestQueryUsageRejectsInvalidRangeAndUnknownFilters(t *testing.T) {
	fixture := newMeteringFixture(t)
	ctx := context.Background()
	now := *fixture.clock
	tests := []UsageQuery{
		{From: now, To: now, Bucket: BucketMinute},
		{From: now.Add(-1001 * time.Minute), To: now, Bucket: BucketMinute},
		{From: now.Add(-time.Hour), To: now, Bucket: "week"},
		{From: now.Add(-time.Hour), To: now.Add(6 * time.Minute), Bucket: BucketHour},
		{From: now.Add(-time.Hour), To: now, Bucket: BucketHour, APIKeyID: " invalid"},
	}
	for _, query := range tests {
		if _, err := fixture.repository.QueryUsage(ctx, query); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("query=%+v err=%v", query, err)
		}
	}
	if _, err := fixture.repository.QueryUsage(ctx, UsageQuery{
		From: now.Add(-time.Hour), To: now, Bucket: BucketHour, APIKeyID: "missing-key",
	}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown filter err=%v", err)
	}
}
