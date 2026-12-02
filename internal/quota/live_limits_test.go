package quota

import (
	"context"
	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
	"testing"
	"time"
)

func TestLiveLimitsIncludePreviouslyUnlimitedRequests(t *testing.T) {
	now := time.Now().UTC()
	ctx := context.Background()
	for _, tc := range []struct {
		kind   Kind
		limits apikey.Limits
	}{
		{KindConcurrency, apikey.Limits{MaxConcurrency: ptr(1)}},
		{KindRPM, apikey.Limits{RequestsPerMinute: ptr(1)}},
		{KindTPM, apikey.Limits{TokensPerMinute: ptr(10)}},
		{KindDaily, apikey.Limits{DailyTokenLimit: ptr(10)}},
		{KindMonthly, apikey.Limits{MonthlyTokenLimit: ptr(10)}},
	} {
		t.Run(string(tc.kind), func(t *testing.T) {
			limiter := NewLimiter(nil)
			first, err := limiter.Admit(ctx, "key-a", apikey.Limits{}, 10, now)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := limiter.Admit(ctx, "key-a", tc.limits, 1, now); exceededKind(err) != tc.kind {
				t.Fatalf("live change omitted request: %v", err)
			}
			other, err := limiter.Admit(ctx, "key-b", tc.limits, 1, now)
			if err != nil {
				t.Fatalf("independent key shared quota: %v", err)
			}
			other.Complete(1)
			first.Complete(2)
			if tc.kind != KindRPM {
				next, err := limiter.Admit(ctx, "key-a", tc.limits, 1, now)
				if err != nil {
					t.Fatal(err)
				}
				next.Complete(1)
			}
		})
	}
}

func TestLiveEnableTPMAfterRPMTracksTokenUsage(t *testing.T) {
	limiter := NewLimiter(nil)
	now := time.Now().UTC()
	ctx := context.Background()
	first, err := limiter.Admit(ctx, "key-a", apikey.Limits{RequestsPerMinute: ptr(100)}, 20, now)
	if err != nil {
		t.Fatal(err)
	}
	first.Complete(15)
	if _, err := limiter.Admit(ctx, "key-a", apikey.Limits{TokensPerMinute: ptr(15)}, 1, now); exceededKind(err) != KindTPM {
		t.Fatalf("lost prior tokens: %v", err)
	}
}
