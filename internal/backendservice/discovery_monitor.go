package backendservice

import (
	"context"
	"errors"
	"math/rand"
	"sync"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
)

const DefaultDiscoveryInterval = 60 * time.Second

type DiscoveryChecker interface {
	DiscoverBackendRevision(context.Context, string, int64) (DiscoveryResult, error)
}

type DiscoveryMonitorOptions struct {
	DiscoveryInterval time.Duration
	RefreshInterval   time.Duration
	BusyRetry         time.Duration
	Now               func() time.Time
	After             func(time.Duration) <-chan time.Time
	Jitter            func(time.Duration) time.Duration
}

type DiscoveryMonitor struct {
	catalog MonitorCatalog
	checker DiscoveryChecker
	options DiscoveryMonitorOptions

	mu      sync.Mutex
	running bool
	cancel  context.CancelFunc
	done    chan struct{}
}

func NewDiscoveryMonitor(
	source MonitorCatalog,
	checker DiscoveryChecker,
	options DiscoveryMonitorOptions,
) (*DiscoveryMonitor, error) {
	if source == nil || checker == nil {
		return nil, newError(CodeValidationFailed)
	}
	if options.DiscoveryInterval == 0 {
		options.DiscoveryInterval = DefaultDiscoveryInterval
	}
	if options.RefreshInterval == 0 {
		options.RefreshInterval = DefaultMonitorRefresh
	}
	if options.BusyRetry == 0 {
		options.BusyRetry = DefaultProbeBusyRetry
	}
	if options.DiscoveryInterval <= 0 || options.RefreshInterval <= 0 || options.BusyRetry <= 0 {
		return nil, newError(CodeValidationFailed)
	}
	if options.Now == nil {
		options.Now = time.Now
	}
	if options.After == nil {
		options.After = time.After
	}
	if options.Jitter == nil {
		options.Jitter = func(base time.Duration) time.Duration {
			factor := 1 - monitorJitterFraction + rand.Float64()*(2*monitorJitterFraction)
			return time.Duration(float64(base) * factor)
		}
	}
	return &DiscoveryMonitor{catalog: source, checker: checker, options: options}, nil
}

func (monitor *DiscoveryMonitor) Start(parent context.Context) error {
	if monitor == nil || parent == nil {
		return newError(CodeValidationFailed)
	}
	monitor.mu.Lock()
	defer monitor.mu.Unlock()
	if monitor.running {
		return newError(CodeValidationFailed)
	}
	if err := parent.Err(); err != nil {
		return err
	}
	targets, err := monitor.catalog.ListEnabledBackendHealth(parent)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	monitor.running = true
	monitor.cancel = cancel
	monitor.done = done
	go monitor.run(ctx, targets, done)
	return nil
}

func (monitor *DiscoveryMonitor) Stop() {
	if monitor == nil {
		return
	}
	monitor.mu.Lock()
	if !monitor.running {
		monitor.mu.Unlock()
		return
	}
	cancel := monitor.cancel
	done := monitor.done
	monitor.mu.Unlock()
	cancel()
	<-done
}

func (monitor *DiscoveryMonitor) Done() <-chan struct{} {
	monitor.mu.Lock()
	defer monitor.mu.Unlock()
	return monitor.done
}

type discoveryProbeResult struct {
	task   scheduledProbe
	result DiscoveryResult
	err    error
}

func (monitor *DiscoveryMonitor) run(
	ctx context.Context,
	initial []catalog.BackendHealth,
	done chan struct{},
) {
	defer func() {
		monitor.mu.Lock()
		if monitor.done == done {
			monitor.running = false
			monitor.cancel = nil
		}
		monitor.mu.Unlock()
		close(done)
	}()
	jobs := make(chan scheduledProbe, MaxConcurrentProbes)
	results := make(chan discoveryProbeResult, MaxConcurrentProbes)
	var workers sync.WaitGroup
	for range MaxConcurrentProbes {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for task := range jobs {
				result, err := monitor.checker.DiscoverBackendRevision(ctx, task.backendID, task.revision)
				select {
				case results <- discoveryProbeResult{task: task, result: result, err: err}:
				case <-ctx.Done():
					return
				}
			}
		}()
	}
	schedule := newMonitorSchedule()
	now := monitor.options.Now().UTC()
	monitor.syncTargets(schedule, initial, now)
	nextRefresh := now.Add(monitor.options.RefreshInterval)
	for {
		now = monitor.options.Now().UTC()
		if !nextRefresh.After(now) {
			if targets, err := monitor.catalog.ListEnabledBackendHealth(ctx); err == nil {
				monitor.syncTargets(schedule, targets, now)
			}
			nextRefresh = now.Add(monitor.options.RefreshInterval)
		}
		monitor.dispatchReady(schedule, jobs, now)
		wakeAt := nextRefresh
		if next, ok := schedule.peek(); ok && next.due.Before(wakeAt) {
			wakeAt = next.due
		}
		wait := wakeAt.Sub(now)
		if wait < 0 {
			wait = 0
		}
		wake := monitor.options.After(wait)
		select {
		case <-ctx.Done():
			close(jobs)
			workers.Wait()
			return
		case result := <-results:
			monitor.handleResult(schedule, result, monitor.options.Now().UTC())
		case <-wake:
		}
	}
}

func (monitor *DiscoveryMonitor) syncTargets(
	schedule *monitorSchedule,
	targets []catalog.BackendHealth,
	now time.Time,
) {
	seen := make(map[string]struct{}, len(targets))
	for _, target := range targets {
		seen[target.BackendID] = struct{}{}
		if _, active := schedule.inFlight[target.BackendID]; active {
			continue
		}
		if current, exists := schedule.scheduled[target.BackendID]; exists &&
			current.revision == target.BackendRevision && current.stateVersion == target.StateVersion {
			continue
		}
		schedule.put(target.BackendID, target.BackendRevision, target.StateVersion, monitor.nextDue(target, now))
	}
	for backendID := range schedule.scheduled {
		if _, exists := seen[backendID]; !exists {
			schedule.remove(backendID)
		}
	}
}

func (monitor *DiscoveryMonitor) nextDue(target catalog.BackendHealth, now time.Time) time.Time {
	if target.Circuit != catalog.CircuitClosed ||
		(target.Health != catalog.HealthHealthy && target.Health != catalog.HealthDegraded) {
		if target.CircuitOpenUntil != nil {
			deadline := time.UnixMilli(*target.CircuitOpenUntil).UTC().Add(monitor.options.BusyRetry)
			if deadline.After(now) {
				return deadline
			}
		}
		return now.Add(monitor.options.BusyRetry)
	}
	if target.LastDiscoveryAt == nil {
		return now
	}
	due := time.UnixMilli(*target.LastDiscoveryAt).UTC().Add(monitor.jitteredInterval())
	if due.Before(now) {
		return now
	}
	return due
}

func (monitor *DiscoveryMonitor) jitteredInterval() time.Duration {
	base := monitor.options.DiscoveryInterval
	value := monitor.options.Jitter(base)
	minimum := time.Duration(float64(base) * (1 - monitorJitterFraction))
	maximum := time.Duration(float64(base) * (1 + monitorJitterFraction))
	if value < minimum {
		return minimum
	}
	if value > maximum {
		return maximum
	}
	return value
}

func (monitor *DiscoveryMonitor) dispatchReady(
	schedule *monitorSchedule,
	jobs chan<- scheduledProbe,
	now time.Time,
) {
	for {
		task, ok := schedule.popReady(now)
		if !ok {
			return
		}
		if _, exists := schedule.inFlight[task.backendID]; exists {
			continue
		}
		select {
		case jobs <- task:
			schedule.inFlight[task.backendID] = task
		default:
			schedule.put(task.backendID, task.revision, task.stateVersion, now.Add(monitor.options.BusyRetry))
			return
		}
	}
}

func (monitor *DiscoveryMonitor) handleResult(
	schedule *monitorSchedule,
	completed discoveryProbeResult,
	now time.Time,
) {
	active, exists := schedule.inFlight[completed.task.backendID]
	if !exists || active.generation != completed.task.generation {
		return
	}
	delete(schedule.inFlight, completed.task.backendID)
	if completed.err == nil {
		if completed.result.BackendID != completed.task.backendID ||
			completed.result.BackendRevision != completed.task.revision {
			schedule.put(
				completed.task.backendID, completed.task.revision, completed.task.stateVersion,
				now.Add(monitor.options.BusyRetry),
			)
			return
		}
		schedule.put(
			completed.result.BackendID, completed.result.BackendRevision, completed.task.stateVersion,
			now.Add(monitor.jitteredInterval()),
		)
		return
	}
	if errors.Is(completed.err, context.Canceled) || errors.Is(completed.err, catalog.ErrStaleProbeResult) ||
		errors.Is(completed.err, catalog.ErrBackendNotEnabled) || errors.Is(completed.err, catalog.ErrBackendNotFound) {
		return
	}
	delay := monitor.jitteredInterval()
	if errors.Is(completed.err, ErrProbeBusy) || errors.Is(completed.err, catalog.ErrProbeNotPermitted) {
		delay = monitor.options.BusyRetry
	}
	schedule.put(
		completed.task.backendID, completed.task.revision, completed.task.stateVersion,
		now.Add(delay),
	)
}
