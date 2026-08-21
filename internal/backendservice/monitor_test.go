package backendservice

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
)

type fakeMonitorCatalog struct {
	mu      sync.Mutex
	targets []catalog.BackendHealth
	err     error
	calls   int
}

func (source *fakeMonitorCatalog) ListEnabledBackendHealth(context.Context) ([]catalog.BackendHealth, error) {
	source.mu.Lock()
	defer source.mu.Unlock()
	source.calls++
	return append([]catalog.BackendHealth(nil), source.targets...), source.err
}

type fakeHealthChecker struct {
	clock   *manualMonitorClock
	started chan string
	block   bool
}

func (checker *fakeHealthChecker) CheckBackendRevision(
	ctx context.Context,
	backendID string,
	revision int64,
) (catalog.BackendHealth, error) {
	select {
	case checker.started <- backendID:
	case <-ctx.Done():
		return catalog.BackendHealth{}, ctx.Err()
	}
	if checker.block {
		<-ctx.Done()
		return catalog.BackendHealth{}, ctx.Err()
	}
	now := checker.clock.Now().UTC().UnixMilli()
	return catalog.BackendHealth{
		BackendID: backendID, BackendRevision: revision, StateVersion: 2,
		Health: catalog.HealthHealthy, Circuit: catalog.CircuitClosed, LastProbeAt: &now,
	}, nil
}

type manualTimer struct {
	deadline time.Time
	channel  chan time.Time
}

type manualMonitorClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*manualTimer
}

func newManualMonitorClock(now time.Time) *manualMonitorClock {
	return &manualMonitorClock{now: now.UTC()}
}

func (clock *manualMonitorClock) Now() time.Time {
	clock.mu.Lock()
	defer clock.mu.Unlock()
	return clock.now
}

func (clock *manualMonitorClock) After(duration time.Duration) <-chan time.Time {
	clock.mu.Lock()
	defer clock.mu.Unlock()
	channel := make(chan time.Time, 1)
	timer := &manualTimer{deadline: clock.now.Add(duration), channel: channel}
	clock.timers = append(clock.timers, timer)
	if duration <= 0 {
		channel <- clock.now
	}
	return channel
}

func (clock *manualMonitorClock) Advance(duration time.Duration) {
	clock.mu.Lock()
	clock.now = clock.now.Add(duration)
	remaining := clock.timers[:0]
	for _, timer := range clock.timers {
		if !timer.deadline.After(clock.now) {
			select {
			case timer.channel <- clock.now:
			default:
			}
			continue
		}
		remaining = append(remaining, timer)
	}
	clock.timers = remaining
	clock.mu.Unlock()
}

func (clock *manualMonitorClock) timerCount() int {
	clock.mu.Lock()
	defer clock.mu.Unlock()
	return len(clock.timers)
}

func TestMonitorStartupFailureLeavesItStopped(t *testing.T) {
	failure := errors.New("catalog unavailable")
	source := &fakeMonitorCatalog{err: failure}
	clock := newManualMonitorClock(time.Unix(100, 0))
	monitor, err := NewMonitor(source, &fakeHealthChecker{clock: clock, started: make(chan string, 1)}, MonitorOptions{
		Now: clock.Now, After: clock.After, Jitter: func(value time.Duration) time.Duration { return value },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := monitor.Start(context.Background()); !errors.Is(err, failure) {
		t.Fatalf("Start error = %v, want catalog failure", err)
	}
	if monitor.Done() != nil {
		t.Fatal("failed startup published a running Done channel")
	}
	monitor.Stop()
}

func TestMonitorRecoversPersistedOpenDeadlineWithVirtualClock(t *testing.T) {
	clock := newManualMonitorClock(time.Unix(200, 0))
	deadline := clock.Now().Add(15 * time.Second).UnixMilli()
	source := &fakeMonitorCatalog{targets: []catalog.BackendHealth{{
		BackendID: "open-backend", BackendRevision: 4, StateVersion: 7,
		Health: catalog.HealthUnhealthy, Circuit: catalog.CircuitOpen, CircuitOpenUntil: &deadline,
	}}}
	checker := &fakeHealthChecker{clock: clock, started: make(chan string, 2)}
	monitor, err := NewMonitor(source, checker, MonitorOptions{
		HealthInterval: 5 * time.Second, RefreshInterval: time.Hour, BusyRetry: time.Second,
		Now: clock.Now, After: clock.After, Jitter: func(value time.Duration) time.Duration { return value },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := monitor.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer monitor.Stop()
	waitForMonitorTimer(t, clock)
	clock.Advance(14 * time.Second)
	select {
	case backendID := <-checker.started:
		t.Fatalf("open Backend %q probed before cooldown", backendID)
	default:
	}
	clock.Advance(time.Second)
	select {
	case backendID := <-checker.started:
		if backendID != "open-backend" {
			t.Fatalf("probed Backend = %q", backendID)
		}
	case <-time.After(time.Second):
		t.Fatal("open Backend was not probed at persisted deadline")
	}
}

func TestMonitorStopCancelsWorkersAndWaits(t *testing.T) {
	clock := newManualMonitorClock(time.Unix(300, 0))
	source := &fakeMonitorCatalog{targets: []catalog.BackendHealth{{
		BackendID: "blocking-backend", BackendRevision: 1, StateVersion: 1,
		Health: catalog.HealthUnknown, Circuit: catalog.CircuitClosed,
	}}}
	checker := &fakeHealthChecker{clock: clock, started: make(chan string, 1), block: true}
	monitor, err := NewMonitor(source, checker, MonitorOptions{
		HealthInterval: 5 * time.Second, RefreshInterval: time.Hour, BusyRetry: time.Second,
		Now: clock.Now, After: clock.After, Jitter: func(value time.Duration) time.Duration { return value },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := monitor.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-checker.started:
	case <-time.After(time.Second):
		t.Fatal("monitor worker did not start")
	}
	stopped := make(chan struct{})
	go func() {
		monitor.Stop()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("Monitor.Stop did not wait for canceled worker")
	}
	select {
	case <-monitor.Done():
	default:
		t.Fatal("monitor Done was not closed")
	}
	monitor.Stop()
}

func TestMonitorJitterIsClampedToTwentyPercent(t *testing.T) {
	clock := newManualMonitorClock(time.Unix(400, 0))
	source := &fakeMonitorCatalog{}
	checker := &fakeHealthChecker{clock: clock, started: make(chan string, 1)}
	low, err := NewMonitor(source, checker, MonitorOptions{
		HealthInterval: 10 * time.Second, RefreshInterval: time.Hour, BusyRetry: time.Second,
		Jitter: func(time.Duration) time.Duration { return 0 },
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := low.jitteredHealthInterval(); got != 8*time.Second {
		t.Fatalf("low jitter = %s", got)
	}
	high, err := NewMonitor(source, checker, MonitorOptions{
		HealthInterval: 10 * time.Second, RefreshInterval: time.Hour, BusyRetry: time.Second,
		Jitter: func(time.Duration) time.Duration { return time.Hour },
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := high.jitteredHealthInterval(); got != 12*time.Second {
		t.Fatalf("high jitter = %s", got)
	}
}

func waitForMonitorTimer(t *testing.T, clock *manualMonitorClock) {
	t.Helper()
	deadline := time.After(time.Second)
	for clock.timerCount() == 0 {
		select {
		case <-deadline:
			t.Fatal("monitor did not register a timer")
		default:
			time.Sleep(time.Millisecond)
		}
	}
}
