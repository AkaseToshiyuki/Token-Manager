// Package quota enforces process-local API Key admission limits against
// persistent metering baselines. It never receives credentials or content.
package quota

import (
	"context"
	"errors"
	"math"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
)

type Kind string

const (
	KindConcurrency Kind = "concurrency"
	KindRPM         Kind = "requests_per_minute"
	KindTPM         Kind = "tokens_per_minute"
	KindDaily       Kind = "daily_token_limit"
	KindMonthly     Kind = "monthly_token_limit"
)

var (
	ErrInvalidInput     = errors.New("invalid quota input")
	ErrUsageUnavailable = errors.New("quota usage baseline unavailable")
)

type ExceededError struct {
	Kind       Kind
	RetryAfter time.Duration
}

func (err *ExceededError) Error() string { return "API Key quota exceeded" }

type UsageReader interface {
	UsageTotals(context.Context, string, time.Time, time.Time) (requests int64, tokens int64, err error)
}

type Limiter struct {
	mu     sync.Mutex
	reader UsageReader
	keys   map[string]*keyState
}

type keyState struct {
	inflight int64
	windows  map[string]*usageWindow
}

type usageWindow struct {
	start          time.Time
	end            time.Time
	requests       int64
	actualTokens   int64
	reservedTokens int64
}

type windowReservation struct {
	window *usageWindow
	tokens int64
}

type Reservation struct {
	limiter   *Limiter
	keyID     string
	windows   []windowReservation
	inflight  bool
	completed atomic.Bool
}

func NewLimiter(reader UsageReader) *Limiter {
	return &Limiter{reader: reader, keys: make(map[string]*keyState)}
}

func (limiter *Limiter) Admit(
	ctx context.Context,
	apiKeyID string,
	limits apikey.Limits,
	estimatedTokens int64,
	acceptedAt time.Time,
) (*Reservation, error) {
	if limiter == nil || limiter.keys == nil || ctx == nil ||
		estimatedTokens < 1 || acceptedAt.IsZero() || acceptedAt.UnixMilli() < 0 || !validLimits(limits) {
		return nil, ErrInvalidInput
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if noLimits(limits) {
		return &Reservation{}, nil
	}
	if !validID(apiKeyID) {
		return nil, ErrInvalidInput
	}

	acceptedAt = acceptedAt.UTC()
	limiter.mu.Lock()
	defer limiter.mu.Unlock()
	state := limiter.keys[apiKeyID]
	if state == nil {
		state = &keyState{windows: make(map[string]*usageWindow)}
		limiter.keys[apiKeyID] = state
	}
	cleanupWindows(state, acceptedAt)
	if limits.MaxConcurrency != nil && state.inflight >= *limits.MaxConcurrency {
		return nil, exceeded(KindConcurrency, time.Second)
	}

	var minute, day, month *usageWindow
	var err error
	if limits.RequestsPerMinute != nil || limits.TokensPerMinute != nil {
		start := acceptedAt.Truncate(time.Minute)
		minute, err = limiter.loadWindow(ctx, state, apiKeyID, "minute", start, start.Add(time.Minute))
		if err != nil {
			return nil, err
		}
	}
	if limits.DailyTokenLimit != nil {
		start := time.Date(acceptedAt.Year(), acceptedAt.Month(), acceptedAt.Day(), 0, 0, 0, 0, time.UTC)
		day, err = limiter.loadWindow(ctx, state, apiKeyID, "day", start, start.AddDate(0, 0, 1))
		if err != nil {
			return nil, err
		}
	}
	if limits.MonthlyTokenLimit != nil {
		start := time.Date(acceptedAt.Year(), acceptedAt.Month(), 1, 0, 0, 0, 0, time.UTC)
		month, err = limiter.loadWindow(ctx, state, apiKeyID, "month", start, start.AddDate(0, 1, 0))
		if err != nil {
			return nil, err
		}
	}

	if limits.RequestsPerMinute != nil && wouldExceed(minute.requests, 1, *limits.RequestsPerMinute) {
		return nil, exceeded(KindRPM, minute.end.Sub(acceptedAt))
	}
	checks := []struct {
		window *usageWindow
		limit  *int64
		kind   Kind
	}{{minute, limits.TokensPerMinute, KindTPM}, {day, limits.DailyTokenLimit, KindDaily}, {month, limits.MonthlyTokenLimit, KindMonthly}}
	for _, check := range checks {
		if check.limit != nil && tokenTotalWouldExceed(check.window, estimatedTokens, *check.limit) {
			return nil, exceeded(check.kind, check.window.end.Sub(acceptedAt))
		}
	}

	reservation := &Reservation{limiter: limiter, keyID: apiKeyID}
	if limits.MaxConcurrency != nil {
		state.inflight++
		reservation.inflight = true
	}
	if minute != nil {
		minute.requests = saturatingAdd(minute.requests, 1)
	}
	for _, check := range checks {
		if check.limit == nil {
			continue
		}
		check.window.reservedTokens = saturatingAdd(check.window.reservedTokens, estimatedTokens)
		reservation.windows = append(reservation.windows, windowReservation{
			window: check.window, tokens: estimatedTokens,
		})
	}
	return reservation, nil
}

func (limiter *Limiter) loadWindow(
	ctx context.Context,
	state *keyState,
	apiKeyID, kind string,
	start, end time.Time,
) (*usageWindow, error) {
	key := kind + ":" + strconv.FormatInt(start.UnixMilli(), 10)
	if existing := state.windows[key]; existing != nil {
		return existing, nil
	}
	var requests, tokens int64
	var err error
	if limiter.reader != nil {
		requests, tokens, err = limiter.reader.UsageTotals(ctx, apiKeyID, start, end)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, ErrUsageUnavailable
		}
	}
	if requests < 0 || tokens < 0 {
		return nil, ErrUsageUnavailable
	}
	window := &usageWindow{start: start, end: end, requests: requests, actualTokens: tokens}
	state.windows[key] = window
	return window, nil
}

func (reservation *Reservation) Complete(actualTokens int64) {
	if reservation == nil || !reservation.completed.CompareAndSwap(false, true) || reservation.limiter == nil {
		return
	}
	if actualTokens < 0 {
		actualTokens = 0
	}
	reservation.limiter.mu.Lock()
	defer reservation.limiter.mu.Unlock()
	state := reservation.limiter.keys[reservation.keyID]
	if state == nil {
		return
	}
	if reservation.inflight && state.inflight > 0 {
		state.inflight--
	}
	for _, item := range reservation.windows {
		item.window.reservedTokens = max(0, item.window.reservedTokens-item.tokens)
		item.window.actualTokens = saturatingAdd(item.window.actualTokens, actualTokens)
	}
	if state.inflight == 0 && len(state.windows) == 0 {
		delete(reservation.limiter.keys, reservation.keyID)
	}
}

func cleanupWindows(state *keyState, now time.Time) {
	for key, window := range state.windows {
		if !window.end.After(now) && window.reservedTokens == 0 {
			delete(state.windows, key)
		}
	}
}

func tokenTotalWouldExceed(window *usageWindow, estimate, limit int64) bool {
	if window == nil {
		return true
	}
	total := saturatingAdd(window.actualTokens, window.reservedTokens)
	return wouldExceed(total, estimate, limit)
}

func wouldExceed(current, addition, limit int64) bool {
	return current > limit || addition > limit-current
}

func saturatingAdd(left, right int64) int64 {
	if right > 0 && left > math.MaxInt64-right {
		return math.MaxInt64
	}
	return left + right
}

func exceeded(kind Kind, retry time.Duration) error {
	if retry < time.Second {
		retry = time.Second
	}
	return &ExceededError{Kind: kind, RetryAfter: retry}
}

func validLimits(limits apikey.Limits) bool {
	for _, value := range []*int64{
		limits.MaxConcurrency, limits.RequestsPerMinute, limits.TokensPerMinute,
		limits.DailyTokenLimit, limits.MonthlyTokenLimit,
	} {
		if value != nil && *value <= 0 {
			return false
		}
	}
	return true
}

func noLimits(limits apikey.Limits) bool {
	return limits.MaxConcurrency == nil && limits.RequestsPerMinute == nil &&
		limits.TokensPerMinute == nil && limits.DailyTokenLimit == nil && limits.MonthlyTokenLimit == nil
}

func validID(value string) bool {
	return value != "" && value == strings.TrimSpace(value) && len(value) <= 128
}
