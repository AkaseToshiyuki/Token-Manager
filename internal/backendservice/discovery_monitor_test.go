package backendservice

import (
	"context"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
)

type fakeDiscoveryChecker struct {
	clock   *manualMonitorClock
	started chan string
	block   bool
}

func (checker *fakeDiscoveryChecker) DiscoverBackendRevision(
	ctx context.Context,
	backendID string,
	revision int64,
) (DiscoveryResult, error) {
	select {
	case checker.started <- backendID:
	case <-ctx.Done():
		return DiscoveryResult{}, ctx.Err()
	}
	if checker.block {
		<-ctx.Done()
		return DiscoveryResult{}, ctx.Err()
	}
	return DiscoveryResult{
		BackendID: backendID, BackendRevision: revision,
		ObservedAt: checker.clock.Now().UTC().Truncate(time.Millisecond),
		Models:     catalog.ModelDiscoveryResult{Complete: true},
	}, nil
}

func TestDiscoveryMonitorUsesPersistedWatermarkAndVirtualClock(t *testing.T) {
	clock := newManualMonitorClock(time.Unix(600, 0))
	watermark := clock.Now().UnixMilli()
	source := &fakeMonitorCatalog{targets: []catalog.BackendHealth{{
		BackendID: "discovery-scheduled", BackendRevision: 3, StateVersion: 9,
		Health: catalog.HealthHealthy, Circuit: catalog.CircuitClosed, LastDiscoveryAt: &watermark,
	}}}
	checker := &fakeDiscoveryChecker{clock: clock, started: make(chan string, 2)}
	monitor, err := NewDiscoveryMonitor(source, checker, DiscoveryMonitorOptions{
		DiscoveryInterval: time.Minute, RefreshInterval: time.Hour, BusyRetry: time.Second,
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
	clock.Advance(59 * time.Second)
	select {
	case backendID := <-checker.started:
		t.Fatalf("Backend %q discovered before its interval", backendID)
	default:
	}
	clock.Advance(time.Second)
	select {
	case backendID := <-checker.started:
		if backendID != "discovery-scheduled" {
			t.Fatalf("discovered Backend = %q", backendID)
		}
	case <-time.After(time.Second):
		t.Fatal("discovery did not run at persisted watermark interval")
	}
}

func TestDiscoveryMonitorDefersOpenCircuitPastHealthDeadline(t *testing.T) {
	clock := newManualMonitorClock(time.Unix(700, 0))
	deadline := clock.Now().Add(15 * time.Second).UnixMilli()
	source := &fakeMonitorCatalog{targets: []catalog.BackendHealth{{
		BackendID: "discovery-open", BackendRevision: 1, StateVersion: 4,
		Health: catalog.HealthUnhealthy, Circuit: catalog.CircuitOpen, CircuitOpenUntil: &deadline,
	}}}
	checker := &fakeDiscoveryChecker{clock: clock, started: make(chan string, 1)}
	monitor, err := NewDiscoveryMonitor(source, checker, DiscoveryMonitorOptions{
		DiscoveryInterval: time.Minute, RefreshInterval: time.Hour, BusyRetry: 250 * time.Millisecond,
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
	clock.Advance(15 * time.Second)
	select {
	case backendID := <-checker.started:
		t.Fatalf("open Backend %q discovery raced the health cooldown boundary", backendID)
	default:
	}
	clock.Advance(250 * time.Millisecond)
	select {
	case <-checker.started:
	case <-time.After(time.Second):
		t.Fatal("discovery was not reconsidered after health-priority grace")
	}
}

func TestDiscoveryMonitorStopCancelsWorkers(t *testing.T) {
	clock := newManualMonitorClock(time.Unix(800, 0))
	source := &fakeMonitorCatalog{targets: []catalog.BackendHealth{{
		BackendID: "discovery-blocking", BackendRevision: 1, StateVersion: 1,
		Health: catalog.HealthHealthy, Circuit: catalog.CircuitClosed,
	}}}
	checker := &fakeDiscoveryChecker{clock: clock, started: make(chan string, 1), block: true}
	monitor, err := NewDiscoveryMonitor(source, checker, DiscoveryMonitorOptions{
		DiscoveryInterval: time.Minute, RefreshInterval: time.Hour, BusyRetry: time.Second,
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
		t.Fatal("discovery worker did not start")
	}
	stopped := make(chan struct{})
	go func() {
		monitor.Stop()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("DiscoveryMonitor.Stop did not wait for worker")
	}
	select {
	case <-monitor.Done():
	default:
		t.Fatal("discovery monitor Done was not closed")
	}
}
