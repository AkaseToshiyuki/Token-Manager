package quota

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
)

type fakeUsageReader struct {
	mu       sync.Mutex
	requests int64
	tokens   int64
	err      error
	calls    int
}

func (reader *fakeUsageReader) UsageTotals(
	_ context.Context,
	_ string,
	_, _ time.Time,
) (int64, int64, error) {
	reader.mu.Lock()
	defer reader.mu.Unlock()
	reader.calls++
	return reader.requests, reader.tokens, reader.err
}

func ptr(value int64) *int64 { return &value }

func TestLimiterAtomicallyReservesAndReconcilesTokenWindows(t *testing.T) {
	reader := &fakeUsageReader{requests: 1, tokens: 20}
	limiter := NewLimiter(reader)
	accepted := time.Date(2026, 8, 21, 12, 34, 20, 0, time.UTC)
	limits := apikey.Limits{
		MaxConcurrency: ptr(2), RequestsPerMinute: ptr(3), TokensPerMinute: ptr(100),
		DailyTokenLimit: ptr(200), MonthlyTokenLimit: ptr(300),
	}
	first, err := limiter.Admit(context.Background(), "key-1", limits, 50, accepted)
	if err != nil {
		t.Fatal(err)
	}
	if reader.calls != 3 {
		t.Fatalf("baseline calls = %d, want minute/day/month", reader.calls)
	}
	if _, err := limiter.Admit(context.Background(), "key-1", limits, 31, accepted); exceededKind(err) != KindTPM {
		t.Fatalf("reserved TPM error = %v", err)
	}
	first.Complete(10)
	first.Complete(99)
	second, err := limiter.Admit(context.Background(), "key-1", limits, 70, accepted)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Complete(70)
	if _, err := limiter.Admit(context.Background(), "key-1", limits, 1, accepted); exceededKind(err) != KindRPM {
		t.Fatalf("RPM error = %v", err)
	}
	if reader.calls != 3 {
		t.Fatalf("loaded window baseline more than once: %d", reader.calls)
	}
}

func TestLimiterEnforcesConcurrencyAndReleasesIdempotently(t *testing.T) {
	limiter := NewLimiter(nil)
	limits := apikey.Limits{MaxConcurrency: ptr(1)}
	accepted := time.Now().UTC()
	reservation, err := limiter.Admit(context.Background(), "key-concurrency", limits, 1, accepted)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := limiter.Admit(context.Background(), "key-concurrency", limits, 1, accepted); exceededKind(err) != KindConcurrency {
		t.Fatalf("concurrency error = %v", err)
	}
	reservation.Complete(0)
	reservation.Complete(0)
	next, err := limiter.Admit(context.Background(), "key-concurrency", limits, 1, accepted)
	if err != nil {
		t.Fatal(err)
	}
	next.Complete(0)
}

func TestLimiterRestoresPersistentBaselineAndRollsUTCMinute(t *testing.T) {
	reader := &fakeUsageReader{tokens: 95}
	limiter := NewLimiter(reader)
	limits := apikey.Limits{TokensPerMinute: ptr(100)}
	accepted := time.Date(2026, 8, 21, 12, 34, 20, 0, time.UTC)
	if _, err := limiter.Admit(context.Background(), "key-restart", limits, 6, accepted); exceededKind(err) != KindTPM {
		t.Fatalf("restored baseline error = %v", err)
	}
	reservation, err := limiter.Admit(context.Background(), "key-restart", limits, 5, accepted)
	if err != nil {
		t.Fatal(err)
	}
	reservation.Complete(4)
	if _, err := limiter.Admit(context.Background(), "key-restart", limits, 2, accepted); exceededKind(err) != KindTPM {
		t.Fatalf("reconciled total error = %v", err)
	}
	reader.mu.Lock()
	reader.tokens = 0
	reader.mu.Unlock()
	next, err := limiter.Admit(context.Background(), "key-restart", limits, 100, accepted.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	next.Complete(100)
}

func TestLimiterFailsClosedWhenUsageBaselineUnavailable(t *testing.T) {
	reader := &fakeUsageReader{err: errors.New("database unavailable")}
	limiter := NewLimiter(reader)
	_, err := limiter.Admit(context.Background(), "key-fail-closed", apikey.Limits{
		DailyTokenLimit: ptr(100),
	}, 1, time.Now().UTC())
	if !errors.Is(err, ErrUsageUnavailable) || errors.Is(err, reader.err) {
		t.Fatalf("usage baseline error = %v", err)
	}
}

func TestLimiterSkipsStateForUnlimitedPrincipal(t *testing.T) {
	limiter := NewLimiter(&fakeUsageReader{err: errors.New("must not be called")})
	reservation, err := limiter.Admit(context.Background(), "", apikey.Limits{}, 1, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	reservation.Complete(0)
}

func TestLimiterDoesNotOversubscribeConcurrentAdmission(t *testing.T) {
	limiter := NewLimiter(nil)
	limits := apikey.Limits{MaxConcurrency: ptr(5)}
	accepted := time.Now().UTC()
	var wait sync.WaitGroup
	var mu sync.Mutex
	reservations := make([]*Reservation, 0, 5)
	for range 100 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			reservation, err := limiter.Admit(context.Background(), "key-race", limits, 1, accepted)
			if err == nil {
				mu.Lock()
				reservations = append(reservations, reservation)
				mu.Unlock()
			} else if exceededKind(err) != KindConcurrency {
				t.Errorf("unexpected admission error: %v", err)
			}
		}()
	}
	wait.Wait()
	if len(reservations) != 5 {
		t.Fatalf("admitted = %d, want 5", len(reservations))
	}
	for _, reservation := range reservations {
		reservation.Complete(0)
	}
}

func exceededKind(err error) Kind {
	var exceeded *ExceededError
	if errors.As(err, &exceeded) {
		return exceeded.Kind
	}
	return ""
}
