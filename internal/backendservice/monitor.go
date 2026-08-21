package backendservice

import (
	"container/heap"
	"context"
	"errors"
	"math/rand"
	"sync"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
)

const (
	DefaultHealthInterval = 5 * time.Second
	DefaultMonitorRefresh = time.Second
	DefaultProbeBusyRetry = 250 * time.Millisecond
	monitorJitterFraction = 0.20
)

type MonitorCatalog interface {
	ListEnabledBackendHealth(context.Context) ([]catalog.BackendHealth, error)
}

type HealthChecker interface {
	CheckBackendRevision(context.Context, string, int64) (catalog.BackendHealth, error)
}

type MonitorOptions struct {
	HealthInterval  time.Duration
	RefreshInterval time.Duration
	BusyRetry       time.Duration
	Now             func() time.Time
	After           func(time.Duration) <-chan time.Time
	Jitter          func(time.Duration) time.Duration
}

type Monitor struct {
	catalog MonitorCatalog
	checker HealthChecker
	options MonitorOptions

	mu      sync.Mutex
	running bool
	cancel  context.CancelFunc
	done    chan struct{}
}

func NewMonitor(source MonitorCatalog, checker HealthChecker, options MonitorOptions) (*Monitor, error) {
	if source == nil || checker == nil {
		return nil, newError(CodeValidationFailed)
	}
	if options.HealthInterval == 0 {
		options.HealthInterval = DefaultHealthInterval
	}
	if options.RefreshInterval == 0 {
		options.RefreshInterval = DefaultMonitorRefresh
	}
	if options.BusyRetry == 0 {
		options.BusyRetry = DefaultProbeBusyRetry
	}
	if options.HealthInterval <= 0 || options.RefreshInterval <= 0 || options.BusyRetry <= 0 {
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
	return &Monitor{catalog: source, checker: checker, options: options}, nil
}

// Start synchronously loads the initial catalog. Failure leaves the monitor
// stopped so the caller can keep process readiness false.
func (monitor *Monitor) Start(parent context.Context) error {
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

// Stop cancels scheduling and network work and waits for all workers. It is
// safe to call repeatedly; after it returns the database may be closed.
func (monitor *Monitor) Stop() {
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

func (monitor *Monitor) Done() <-chan struct{} {
	monitor.mu.Lock()
	defer monitor.mu.Unlock()
	return monitor.done
}

type scheduledProbe struct {
	backendID    string
	revision     int64
	stateVersion int64
	due          time.Time
	generation   uint64
}

type probeHeap []scheduledProbe

func (items probeHeap) Len() int { return len(items) }
func (items probeHeap) Less(left, right int) bool {
	if items[left].due.Equal(items[right].due) {
		return items[left].backendID < items[right].backendID
	}
	return items[left].due.Before(items[right].due)
}
func (items probeHeap) Swap(left, right int) { items[left], items[right] = items[right], items[left] }
func (items *probeHeap) Push(value any)      { *items = append(*items, value.(scheduledProbe)) }
func (items *probeHeap) Pop() any {
	old := *items
	last := old[len(old)-1]
	*items = old[:len(old)-1]
	return last
}

type probeResult struct {
	task   scheduledProbe
	health catalog.BackendHealth
	err    error
}

type monitorSchedule struct {
	items      probeHeap
	scheduled  map[string]scheduledProbe
	inFlight   map[string]scheduledProbe
	generation uint64
}

func newMonitorSchedule() *monitorSchedule {
	result := &monitorSchedule{
		scheduled: make(map[string]scheduledProbe),
		inFlight:  make(map[string]scheduledProbe),
	}
	heap.Init(&result.items)
	return result
}

func (schedule *monitorSchedule) put(backendID string, revision, stateVersion int64, due time.Time) {
	schedule.generation++
	task := scheduledProbe{
		backendID: backendID, revision: revision, stateVersion: stateVersion,
		due: due.UTC(), generation: schedule.generation,
	}
	schedule.scheduled[backendID] = task
	heap.Push(&schedule.items, task)
}

func (schedule *monitorSchedule) remove(backendID string) {
	delete(schedule.scheduled, backendID)
}

func (schedule *monitorSchedule) peek() (scheduledProbe, bool) {
	for schedule.items.Len() > 0 {
		candidate := schedule.items[0]
		current, exists := schedule.scheduled[candidate.backendID]
		if exists && current.generation == candidate.generation {
			return candidate, true
		}
		heap.Pop(&schedule.items)
	}
	return scheduledProbe{}, false
}

func (schedule *monitorSchedule) popReady(now time.Time) (scheduledProbe, bool) {
	candidate, ok := schedule.peek()
	if !ok || candidate.due.After(now) {
		return scheduledProbe{}, false
	}
	heap.Pop(&schedule.items)
	delete(schedule.scheduled, candidate.backendID)
	return candidate, true
}

func (monitor *Monitor) run(ctx context.Context, initial []catalog.BackendHealth, done chan struct{}) {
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
	results := make(chan probeResult, MaxConcurrentProbes)
	var workers sync.WaitGroup
	for range MaxConcurrentProbes {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for task := range jobs {
				health, err := monitor.checker.CheckBackendRevision(ctx, task.backendID, task.revision)
				select {
				case results <- probeResult{task: task, health: health, err: err}:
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

func (monitor *Monitor) syncTargets(schedule *monitorSchedule, targets []catalog.BackendHealth, now time.Time) {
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
		schedule.put(
			target.BackendID, target.BackendRevision, target.StateVersion,
			monitor.nextDue(target, now),
		)
	}
	for backendID := range schedule.scheduled {
		if _, exists := seen[backendID]; !exists {
			schedule.remove(backendID)
		}
	}
}

func (monitor *Monitor) nextDue(target catalog.BackendHealth, now time.Time) time.Time {
	if (target.Circuit == catalog.CircuitOpen || target.Circuit == catalog.CircuitHalfOpen) &&
		target.CircuitOpenUntil != nil {
		deadline := time.UnixMilli(*target.CircuitOpenUntil).UTC()
		if deadline.After(now) {
			return deadline
		}
		return now
	}
	if target.LastProbeAt == nil {
		return now
	}
	due := time.UnixMilli(*target.LastProbeAt).UTC().Add(monitor.jitteredHealthInterval())
	if due.Before(now) {
		return now
	}
	return due
}

func (monitor *Monitor) jitteredHealthInterval() time.Duration {
	base := monitor.options.HealthInterval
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

func (monitor *Monitor) dispatchReady(schedule *monitorSchedule, jobs chan<- scheduledProbe, now time.Time) {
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

func (monitor *Monitor) handleResult(schedule *monitorSchedule, result probeResult, now time.Time) {
	active, exists := schedule.inFlight[result.task.backendID]
	if !exists || active.generation != result.task.generation {
		return
	}
	delete(schedule.inFlight, result.task.backendID)
	if result.err == nil {
		schedule.put(
			result.health.BackendID, result.health.BackendRevision, result.health.StateVersion,
			monitor.nextDueAfterCompletion(result.health, now),
		)
		return
	}
	if errors.Is(result.err, context.Canceled) || errors.Is(result.err, catalog.ErrStaleProbeResult) ||
		errors.Is(result.err, catalog.ErrBackendNotEnabled) || errors.Is(result.err, catalog.ErrBackendNotFound) {
		return
	}
	delay := monitor.jitteredHealthInterval()
	if errors.Is(result.err, ErrProbeBusy) || errors.Is(result.err, catalog.ErrProbeNotPermitted) ||
		errors.Is(result.err, catalog.ErrProbeLeaseExpired) {
		delay = monitor.options.BusyRetry
	}
	schedule.put(result.task.backendID, result.task.revision, result.task.stateVersion, now.Add(delay))
}

func (monitor *Monitor) nextDueAfterCompletion(health catalog.BackendHealth, now time.Time) time.Time {
	if (health.Circuit == catalog.CircuitOpen || health.Circuit == catalog.CircuitHalfOpen) &&
		health.CircuitOpenUntil != nil {
		deadline := time.UnixMilli(*health.CircuitOpenUntil).UTC()
		if deadline.After(now) {
			return deadline
		}
	}
	return now.Add(monitor.jitteredHealthInterval())
}
