// Package scheduler owns process-local queueing, load selection, and capacity
// leases. It never reads credentials, prompts, responses, or persistent data.
package scheduler

import (
	"context"
	"crypto/rand"
	"errors"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	maximumIdentifierBytes  = 128
	ewmaAlpha               = 0.2
	maximumErrorPenalty     = 30.0
	scoreEpsilon            = 1e-12
	maximumPriority         = 10
	defaultMaximumQueued    = 4096
	defaultMaximumQueueWork = 1_048_576.0
)

var (
	ErrInvalidInput = errors.New("invalid scheduler input")
	ErrNoCandidates = errors.New("no routing candidates")
	ErrNoCapacity   = errors.New("no routing capacity")
	ErrQueueFull    = errors.New("scheduler queue is full")
	// ErrUnknownWaiter is returned when no queued waiter matches the given
	// identifier, typically because it was dispatched or canceled meanwhile.
	ErrUnknownWaiter = errors.New("unknown queued waiter")
	// ErrNotSwappable is returned when a waiter cannot exchange places with
	// its neighbour: it already sits at the queue boundary or the neighbour
	// lives in a different effective priority layer.
	ErrNotSwappable = errors.New("waiter cannot swap with its neighbour")
)

// Candidate is an immutable, already-authorized and already-health-filtered
// dispatch candidate. LogicalModelRevision and BackendRevision form the
// configuration generation used by capacity accounting.
type Candidate struct {
	LogicalModelID       string
	LogicalModelRevision int64
	TargetID             string
	BackendID            string
	BackendRevision      int64
	Weight               int
	AutoConcurrency      bool
	MaxConcurrency       int
}

type generationKey struct {
	logicalModelID       string
	logicalModelRevision int64
	targetID             string
	backendID            string
	backendRevision      int64
}

// One counter is shared by every logical route and revision that can reach
// the same physical model. Its lifetime follows retained target states.
type physicalCapacity struct {
	inflightWork float64
	inflight     int
	references   int
}

type targetState struct {
	capacity       *physicalCapacity
	candidate      Candidate
	inflight       int
	inflightWork   float64
	serviceSamples uint64
	serviceSeconds float64
	typicalOutput  float64
	samples        uint64
	ewmaTTFT       float64
	ewmaOutputTPS  float64
	errorPenalty   float64
}

// Broker owns all live target capacity for one TokenManager process.
type Broker struct {
	policy           QueuePolicy
	keyRunning       map[string]int
	running          map[*Lease]struct{}
	estimates        map[*waiter]QueueStatus
	estimatedAt      time.Time
	loads            map[string]backendLoad
	lastLoadSweep    time.Time
	sessions         sessionBindings
	mu               sync.Mutex
	states           map[string]map[generationKey]*targetState
	physical         map[string]*physicalCapacity
	cursor           uint64
	waiters          []*waiter
	settingsRevision int64
	maxQueued        int
	queuedWork       float64
	maxQueueWork     float64
	now              func() time.Time
	sequence         uint64
	rounds           map[queueClass]uint64
}

func NewBroker() *Broker {
	return &Broker{
		policy: DefaultQueuePolicy(), keyRunning: make(map[string]int), running: make(map[*Lease]struct{}),
		loads:    make(map[string]backendLoad),
		physical: make(map[string]*physicalCapacity), now: time.Now, rounds: make(map[queueClass]uint64), states: make(map[string]map[generationKey]*targetState), maxQueued: defaultMaximumQueued,
		maxQueueWork: defaultMaximumQueueWork,
	}
}

// ApplyQueueLimits ignores reordered notifications from concurrent saves.
func (broker *Broker) ApplyQueueLimits(revision int64, maxQueued, maxWork int, policy ...QueuePolicy) {
	broker.mu.Lock()
	defer broker.mu.Unlock()
	if revision <= broker.settingsRevision || maxQueued < 1 || maxQueued > defaultMaximumQueued || maxWork < 1 || maxWork > int(defaultMaximumQueueWork) {
		return
	}
	if len(policy) > 0 {
		if !policy[0].Valid() {
			return
		}
		broker.policy = policy[0]
	}
	broker.estimates = nil
	broker.settingsRevision = revision
	broker.maxQueued = maxQueued
	broker.maxQueueWork = float64(maxWork)
}

type queueClass struct {
	model    string
	priority int
}

type waiter struct {
	limit    int
	protocol string
	ticket   string
	affinity string
	key      string
	class    queueClass
	// round 是该等待者所属 queueClass 的记账轮次：入队时按 rounds[class]
	// 递增派发，派发时回写 rounds[class]，重排不得改动。
	// order 是同层排序轮次，与 sequence 组成层内全序；相邻交换只交换
	// order 与 sequence，跨 queueClass 借来的 order 不会污染本类的
	// rounds 计数器（broker.go:dispatchWaitersLocked）。
	round, order, sequence uint64
	publicID               string
	enqueued               time.Time
	priority               int
	candidates             []Candidate
	keys                   []generationKey
	work                   float64
	result                 chan acquireResult
}

type acquireResult struct {
	lease *Lease
	err   error
}

// Lease is an opaque, idempotently releasable capacity claim.
type Lease struct {
	previousBackend string
	owner           string
	started         time.Time
	output          atomic.Int64
	queued          bool
	broker          *Broker
	key             generationKey
	candidate       Candidate
	work            float64
	completed       atomic.Bool
}

// Observation is the bounded result used to update prediction history.
type Observation struct {
	SkipTiming         bool
	Success            bool
	TimeToFirstToken   time.Duration
	OutputTokens       int64
	GenerationDuration time.Duration
}

// TargetSnapshot is a safe process-local metrics projection.
type TargetSnapshot struct {
	BoundSessions int // Shared across generations and routes of the same physical target.
	Candidate     Candidate
	Inflight      int
	InflightWork  float64
	Samples       uint64
	EWMATTFT      time.Duration
	EWMAOutputTPS float64
	ErrorPenalty  time.Duration
}

// QueueSnapshot is a bounded aggregate and contains no principal or request
// identifiers.
type QueueSnapshot struct {
	Waiting       int
	EstimatedWork float64
	ByPriority    [maximumPriority + 1]int
}

// TryAcquire chooses the lowest-score non-saturated candidate and atomically
// claims one unit of its hard concurrency capacity.
func (broker *Broker) TryAcquire(candidates []Candidate, estimatedWork float64) (*Lease, error) {
	if broker == nil || broker.states == nil || !finitePositive(estimatedWork) {
		return nil, ErrInvalidInput
	}
	keys, err := validateCandidates(candidates)
	if err != nil {
		return nil, err
	}

	broker.mu.Lock()
	defer broker.mu.Unlock()
	return broker.tryAcquireLocked(candidates, keys, estimatedWork, "", "")
}

// Acquire joins the bounded process-local queue and waits for a capacity
// lease. Smaller priority values dispatch first; equal priorities are FIFO.
func (broker *Broker) Acquire(
	ctx context.Context,
	candidates []Candidate,
	estimatedWork float64,
	priority int,
) (*Lease, error) {
	return broker.AcquireForKey(ctx, candidates, estimatedWork, priority, "")
}

func (broker *Broker) AcquireForKey(ctx context.Context, candidates []Candidate, estimatedWork float64, priority int, key string) (*Lease, error) {
	return broker.AcquireForSession(ctx, candidates, estimatedWork, priority, key, "")
}

func (broker *Broker) AcquireForSession(ctx context.Context, candidates []Candidate, estimatedWork float64, priority int, key, affinity string) (*Lease, error) {
	return broker.AcquireWithQueue(ctx, candidates, estimatedWork, priority, key, affinity, Admission{})
}

func (broker *Broker) AcquireWithQueue(ctx context.Context, candidates []Candidate, estimatedWork float64, priority int, key, affinity string, admission Admission) (*Lease, error) {
	if broker == nil || broker.states == nil || ctx == nil ||
		!finitePositive(estimatedWork) || priority < 0 || priority > maximumPriority {
		return nil, ErrInvalidInput
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	keys, err := validateCandidates(candidates)
	if err != nil {
		return nil, err
	}
	broker.mu.Lock()
	blocked := broker.keyFull(key, admission.Limit)
	if blocked && !broker.policy.QueueOnKeyLimit {
		broker.mu.Unlock()
		return nil, ErrKeyFull
	}
	hadWaiters := len(broker.waiters) > 0
	if !hadWaiters && !blocked {
		lease, err := broker.tryAcquireLocked(candidates, keys, estimatedWork, "", affinity)
		if !errors.Is(err, ErrNoCapacity) {
			broker.assign(lease, key, false)
			broker.mu.Unlock()
			if canceled := ctx.Err(); canceled != nil {
				if lease != nil {
					lease.Release()
				}
				return nil, canceled
			}
			return lease, err
		}
	}
	waiting := &waiter{affinity: affinity, limit: admission.Limit, protocol: admission.Protocol, ticket: rand.Text(),
		priority: priority, candidates: append([]Candidate(nil), candidates...),
		keys: keys, work: estimatedWork,
		result: make(chan acquireResult, 1),
	}
	waiting.class = queueClass{candidates[0].LogicalModelID, priority}
	waiting.key = key
	waiting.round = broker.rounds[waiting.class] + 1
	sameKey := 0
	for _, w := range broker.waiters {
		if key != "" && w.key == key {
			sameKey++
		}
		if w.class == waiting.class && w.key == key {
			waiting.round = max(waiting.round, w.round+1)
		}
	}
	waiting.order = waiting.round
	waiting.enqueued = broker.now()
	broker.sequence++
	waiting.sequence = broker.sequence
	waiting.publicID = waiterPublicID(broker.sequence)
	broker.estimates = nil
	broker.waiters = append(broker.waiters, waiting)
	broker.queuedWork += waiting.work
	if hadWaiters {
		broker.dispatchWaitersLocked()
	}
	if broker.containsWaiterLocked(waiting) &&
		(sameKey >= broker.policy.MaxPerKey || len(broker.waiters) > broker.maxQueued || broker.queuedWork > broker.maxQueueWork) {
		broker.removeWaiterLocked(waiting)
		broker.mu.Unlock()
		return nil, ErrQueueFull
	}
	broker.mu.Unlock()

	return broker.await(ctx, waiting, admission)
}

func (broker *Broker) tryAcquireLocked(
	candidates []Candidate,
	keys []generationKey,
	estimatedWork float64,
	excludedBackend, affinity string,
) (*Lease, error) {
	logicalID := candidates[0].LogicalModelID
	states := broker.states[logicalID]
	if states == nil {
		states = make(map[generationKey]*targetState)
		broker.states[logicalID] = states
	}
	pinned, preferred, previousBackend := "", "", ""
	var now time.Time
	if affinity != "" {
		now = broker.now()
		preferred = broker.sessions.lookup(affinity, now)
		for i, c := range candidates {
			if c.TargetID == preferred && c.BackendID != excludedBackend {
				// A blocked continuation cannot use another slot. Avoid scanning
				// every other route on each queue recheck.
				if !broker.hasCapacity(c, states[keys[i]]) {
					return nil, ErrNoCapacity
				}
				pinned = preferred
				break
			}
		}
	}
	// Catalog filters a route by the request's capabilities. Absence from
	// this subset is not evidence that a target generation has expired.
	revisions := make(map[string]int64, len(keys))
	predict := true
	for i, key := range keys {
		state := states[key]
		if candidates[i].BackendID != excludedBackend && broker.hasCapacity(candidates[i], state) && (state == nil || state.ewmaOutputTPS <= 0) {
			predict = false
		}
		revisions[key.backendID] = key.backendRevision
	}
	revision := candidates[0].LogicalModelRevision
	for key, state := range states {
		// Read the previous binding before retiring obsolete generations.
		if preferred != "" && pinned == "" && key.targetID == preferred {
			previousBackend = key.backendID
		}
		if state.inflight != 0 || key.logicalModelRevision > revision {
			continue
		}
		if key.logicalModelRevision == revision && revisions[key.backendID] <= key.backendRevision {
			continue
		}
		delete(states, key)
		state.capacity.references--
		if state.capacity.references == 0 {
			delete(broker.physical, key.targetID)
		}
	}

	start := int(broker.cursor % uint64(len(candidates)))
	broker.cursor++
	selected := -1
	selectedScore := math.Inf(1)
	var bestLoad sessionLoad
	for offset := 0; offset < len(candidates); offset++ {
		index := (start + offset) % len(candidates)
		candidate := candidates[index]
		state := states[keys[index]]
		if state == nil {
			capacity := broker.physical[candidate.TargetID]
			if capacity == nil {
				capacity = &physicalCapacity{}
				broker.physical[candidate.TargetID] = capacity
			}
			capacity.references++
			state = &targetState{candidate: candidate, capacity: capacity}
			states[keys[index]] = state
		}
		if candidate.BackendID == excludedBackend || (pinned != "" && candidate.TargetID != pinned) || !broker.hasCapacity(candidate, state) {
			continue
		}
		score := predictionScore(state, estimatedWork, predict)
		var load sessionLoad
		if affinity != "" && pinned == "" {
			load = broker.sessionLoad(candidate, state.capacity, now)
		}
		if selected < 0 || load.less(bestLoad) || (load == bestLoad && score+scoreEpsilon < selectedScore) {
			bestLoad = load
			selected = index
			selectedScore = score
		}
	}
	if selected < 0 {
		return nil, ErrNoCapacity
	}
	if affinity != "" {
		broker.sessions.bind(affinity, candidates[selected].TargetID, now)
	}
	state := states[keys[selected]]
	state.candidate.MaxConcurrency = candidates[selected].MaxConcurrency
	state.capacity.inflight++
	state.capacity.inflightWork += estimatedWork
	state.inflight++
	state.inflightWork += estimatedWork
	lease := &Lease{
		previousBackend: previousBackend, started: broker.now(), broker: broker, key: keys[selected], candidate: candidates[selected], work: estimatedWork,
	}
	broker.running[lease] = struct{}{}
	return lease, nil
}

func (broker *Broker) hasCapacity(candidate Candidate, state *targetState) bool {
	if candidate.AutoConcurrency {
		var capacity *physicalCapacity
		if state != nil {
			capacity = state.capacity
		} else {
			capacity = broker.physical[candidate.TargetID]
		}
		if capacity != nil && capacity.inflight >= candidate.MaxConcurrency {
			return false
		}
	}
	return state == nil || state.inflight < candidate.MaxConcurrency
}

const agingStep = 3 * time.Second

func (w *waiter) effectivePriority(now time.Time) int {
	steps := int(now.Sub(w.enqueued) / agingStep)
	if steps >= maximumPriority {
		return -1
	}
	return max(0, w.priority-steps)
}
func (broker *Broker) dispatchWaitersLocked() {
	if len(broker.waiters) > 1 {
		now := broker.now()
		sort.Slice(broker.waiters, func(i, j int) bool {
			return broker.lessWaiters(broker.waiters[i], broker.waiters[j], now)
		})
	}
	for index := 0; index < len(broker.waiters); {
		waiting := broker.waiters[index]
		if broker.keyFull(waiting.key, waiting.limit) {
			index++
			continue
		}
		lease, err := broker.tryAcquireLocked(waiting.candidates, waiting.keys, waiting.work, "", waiting.affinity)
		if errors.Is(err, ErrNoCapacity) {
			index++
			continue
		}
		if lease != nil {
			broker.assign(lease, waiting.key, true)
			broker.rounds[waiting.class] = max(broker.rounds[waiting.class], waiting.round)
		}
		broker.removeWaiterAtLocked(index)
		waiting.result <- acquireResult{lease: lease, err: err}
	}
}

func (broker *Broker) removeWaiterLocked(target *waiter) bool {
	for index, waiting := range broker.waiters {
		if waiting == target {
			broker.removeWaiterAtLocked(index)
			return true
		}
	}
	return false
}

func (broker *Broker) removeWaiterAtLocked(index int) {
	broker.estimates = nil
	broker.queuedWork = math.Max(0, broker.queuedWork-broker.waiters[index].work)
	class := broker.waiters[index].class
	copy(broker.waiters[index:], broker.waiters[index+1:])
	last := len(broker.waiters) - 1
	broker.waiters[last] = nil
	broker.waiters = broker.waiters[:last]
	for _, w := range broker.waiters {
		if w.class == class {
			return
		}
	}
	delete(broker.rounds, class)
}

func (broker *Broker) containsWaiterLocked(target *waiter) bool {
	for _, waiting := range broker.waiters {
		if waiting == target {
			return true
		}
	}
	return false
}

func predictionScore(state *targetState, estimatedWork float64, predict bool) float64 {
	weight := float64(state.candidate.Weight)
	if !predict {
		return (float64(state.inflight+1) + state.errorPenalty) / weight
	}
	return (state.ewmaTTFT + (state.inflightWork+estimatedWork)/state.ewmaOutputTPS + state.errorPenalty) / weight
}

// PreviousBackend returns the previous backend only if affinity could not be kept.
func (lease *Lease) PreviousBackend() string { return lease.previousBackend }

// Candidate returns the immutable dispatch target bound to this lease.
func (lease *Lease) Candidate() Candidate {
	if lease == nil {
		return Candidate{}
	}
	return lease.candidate
}

// Complete releases capacity exactly once and, when valid, records a bounded
// success or failure observation. Invalid observations still release capacity.
func (lease *Lease) Complete(observation Observation) error {
	if lease == nil || lease.broker == nil || !lease.completed.CompareAndSwap(false, true) {
		return nil
	}
	valid := validObservation(observation)
	lease.broker.complete(lease, observation, valid)
	if !valid {
		return ErrInvalidInput
	}
	return nil
}

// Release idempotently frees capacity without changing prediction history.
func (lease *Lease) Release() {
	if lease == nil || lease.broker == nil || !lease.completed.CompareAndSwap(false, true) {
		return
	}
	lease.broker.complete(lease, Observation{}, false)
}

func (broker *Broker) complete(lease *Lease, observation Observation, record bool) {
	broker.mu.Lock()
	defer broker.mu.Unlock()
	key, work := lease.key, lease.work
	delete(broker.running, lease)
	if lease.owner != "" {
		broker.keyRunning[lease.owner]--
		if broker.keyRunning[lease.owner] == 0 {
			delete(broker.keyRunning, lease.owner)
		}
	}
	broker.estimates = nil
	state := broker.states[key.logicalModelID][key]
	if state == nil {
		return
	}
	defer broker.dispatchWaitersLocked()
	if state.inflight > 0 {
		state.inflight--
		state.capacity.inflight--
		state.capacity.inflightWork = math.Max(0, state.capacity.inflightWork-work)
		if state.capacity.inflight == 0 {
			state.capacity.inflightWork = 0
		}
	}
	state.inflightWork = math.Max(0, state.inflightWork-work)
	if !record {
		return
	}
	if !observation.Success {
		state.errorPenalty = math.Min(maximumErrorPenalty, state.errorPenalty+1)
		return
	}
	state.errorPenalty *= 0.5
	if duration := broker.now().Sub(lease.started).Seconds(); !lease.started.IsZero() && duration > 0 {
		if state.serviceSamples == 0 {
			state.serviceSeconds = duration
		} else {
			state.serviceSeconds = ewma(state.serviceSeconds, duration)
		}
		state.serviceSamples++
		if observation.OutputTokens > 0 {
			if state.typicalOutput == 0 {
				state.typicalOutput = float64(observation.OutputTokens)
			} else {
				state.typicalOutput = ewma(state.typicalOutput, float64(observation.OutputTokens))
			}
		}
	}
	if observation.SkipTiming {
		return
	}
	ttft := observation.TimeToFirstToken.Seconds()
	if state.samples == 0 {
		state.ewmaTTFT = ttft
	} else {
		state.ewmaTTFT = ewma(state.ewmaTTFT, ttft)
	}
	if observation.OutputTokens > 0 && observation.GenerationDuration > 0 {
		tps := float64(observation.OutputTokens) / observation.GenerationDuration.Seconds()
		if state.samples == 0 || state.ewmaOutputTPS == 0 {
			state.ewmaOutputTPS = tps
		} else {
			state.ewmaOutputTPS = ewma(state.ewmaOutputTPS, tps)
		}
	}
	state.samples++
}

func ewma(previous, observation float64) float64 {
	return ewmaAlpha*observation + (1-ewmaAlpha)*previous
}

// Snapshot returns stable generation order and never exposes request data.
func (broker *Broker) Snapshot() []TargetSnapshot {
	if broker == nil {
		return []TargetSnapshot{}
	}
	broker.mu.Lock()
	broker.sessions.lookup("", broker.now()) // expire idle sessions even without new traffic
	result := make([]TargetSnapshot, 0, len(broker.states))
	for _, states := range broker.states {
		for _, state := range states {
			result = append(result, TargetSnapshot{
				BoundSessions: broker.sessions.byTarget[state.candidate.TargetID], Candidate: state.candidate, Inflight: state.inflight, InflightWork: state.inflightWork,
				Samples: state.samples, EWMATTFT: durationSeconds(state.ewmaTTFT),
				EWMAOutputTPS: state.ewmaOutputTPS, ErrorPenalty: durationSeconds(state.errorPenalty),
			})
		}
	}
	broker.mu.Unlock()
	sort.Slice(result, func(left, right int) bool {
		first, second := result[left].Candidate, result[right].Candidate
		if first.LogicalModelID != second.LogicalModelID {
			return first.LogicalModelID < second.LogicalModelID
		}
		if first.TargetID != second.TargetID {
			return first.TargetID < second.TargetID
		}
		if first.LogicalModelRevision != second.LogicalModelRevision {
			return first.LogicalModelRevision < second.LogicalModelRevision
		}
		return first.BackendRevision < second.BackendRevision
	})
	return result
}

func (broker *Broker) QueueSnapshot() QueueSnapshot {
	if broker == nil {
		return QueueSnapshot{}
	}
	broker.mu.Lock()
	defer broker.mu.Unlock()
	result := QueueSnapshot{Waiting: len(broker.waiters), EstimatedWork: broker.queuedWork}
	for _, waiting := range broker.waiters {
		result.ByPriority[waiting.priority]++
	}
	return result
}

// WaiterInfo is a bounded, admin-facing projection of one queued request.
// Unlike QueueSnapshot it carries the queue position and the API key
// identifier needed by the runtime dashboard; it never carries prompts,
// response bodies or credentials.
type WaiterInfo struct {
	Status            QueueStatus
	Protocol          string
	ID                string
	APIKeyID          string
	LogicalModelID    string
	Priority          int
	EffectivePriority int
	EnqueuedAt        time.Time
	Waited            time.Duration
	CanMoveUp         bool
	CanMoveDown       bool
}

// Waiters returns the queued requests in dispatch order: effective priority
// first, then per-class rotation round, then arrival sequence. The flag pair
// mirrors the reorder rule so the UI can disable impossible moves.
func (broker *Broker) Waiters() []WaiterInfo {
	if broker == nil || broker.states == nil {
		return []WaiterInfo{}
	}
	broker.mu.Lock()
	defer broker.mu.Unlock()
	now := broker.now()
	sorted := broker.sortedWaitersLocked(now)
	broker.refreshEstimates(now, sorted)
	result := make([]WaiterInfo, 0, len(sorted))
	for index, waiting := range sorted {
		effective := waiting.effectivePriority(now)
		result = append(result, WaiterInfo{
			Status: broker.estimates[waiting], Protocol: waiting.protocol,
			ID:                waiting.publicID,
			APIKeyID:          waiting.key,
			LogicalModelID:    waiting.class.model,
			Priority:          waiting.priority,
			EffectivePriority: effective,
			EnqueuedAt:        waiting.enqueued,
			Waited:            now.Sub(waiting.enqueued),
			CanMoveUp:         index > 0 && effective == sorted[index-1].effectivePriority(now),
			CanMoveDown:       index+1 < len(sorted) && effective == sorted[index+1].effectivePriority(now),
		})
	}
	return result
}

// ReorderWaiter exchanges the identified waiter with its adjacent neighbour
// in dispatch order. Swaps are confined to one effective priority layer:
// crossing layers would alter dispatch semantics rather than mere order.
// The swap exchanges the layer sort keys (order and sequence) as a set, so
// the pair keeps occupying the same two positions and no third waiter moves
// relative to it. The accounting round is intentionally NOT exchanged: a
// borrowed round would inflate the receiving class's rotation counter at
// dispatch time (dispatchWaitersLocked), delaying that class's future
// arrivals behind unrelated waiters until the class empties.
func (broker *Broker) ReorderWaiter(id string, up bool) error {
	if broker == nil || broker.states == nil || id == "" {
		return ErrInvalidInput
	}
	broker.mu.Lock()
	defer broker.mu.Unlock()
	now := broker.now()
	sorted := broker.sortedWaitersLocked(now)
	index := -1
	for position, waiting := range sorted {
		if waiting.publicID == id {
			index = position
			break
		}
	}
	if index < 0 {
		return ErrUnknownWaiter
	}
	neighbour := index - 1
	if !up {
		neighbour = index + 1
	}
	if neighbour < 0 || neighbour >= len(sorted) {
		return ErrNotSwappable
	}
	first, second := sorted[index], sorted[neighbour]
	if first.effectivePriority(now) != second.effectivePriority(now) {
		return ErrNotSwappable
	}
	first.order, second.order = second.order, first.order
	first.sequence, second.sequence = second.sequence, first.sequence
	broker.estimates = nil
	broker.dispatchWaitersLocked()
	return nil
}

func (broker *Broker) sortedWaitersLocked(now time.Time) []*waiter {
	sorted := append([]*waiter(nil), broker.waiters...)
	sort.Slice(sorted, func(left, right int) bool {
		return broker.lessWaiters(sorted[left], sorted[right], now)
	})
	return sorted
}

func (broker *Broker) lessWaiters(a, b *waiter, now time.Time) bool {
	pa, pb := a.effectivePriority(now), b.effectivePriority(now)
	if pa != pb {
		return pa < pb
	}
	if pa >= 0 && a.order != b.order {
		return a.order < b.order
	}
	return a.sequence < b.sequence
}

func waiterPublicID(sequence uint64) string {
	return "q" + strconv.FormatUint(sequence, 16)
}

func validateCandidates(candidates []Candidate) ([]generationKey, error) {
	if len(candidates) == 0 {
		return nil, ErrNoCandidates
	}
	keys := make([]generationKey, len(candidates))
	active := make(map[generationKey]struct{}, len(candidates))
	for index, candidate := range candidates {
		key, err := validateCandidate(candidate)
		if err != nil {
			return nil, err
		}
		if index > 0 && (candidate.LogicalModelID != candidates[0].LogicalModelID ||
			candidate.LogicalModelRevision != candidates[0].LogicalModelRevision) {
			return nil, ErrInvalidInput
		}
		if _, duplicate := active[key]; duplicate {
			return nil, ErrInvalidInput
		}
		keys[index] = key
		active[key] = struct{}{}
	}
	return keys, nil
}

func validateCandidate(candidate Candidate) (generationKey, error) {
	identifiers := []string{candidate.LogicalModelID, candidate.TargetID, candidate.BackendID}
	for _, identifier := range identifiers {
		if strings.TrimSpace(identifier) == "" || identifier != strings.TrimSpace(identifier) || len(identifier) > maximumIdentifierBytes {
			return generationKey{}, ErrInvalidInput
		}
	}
	if candidate.LogicalModelRevision < 1 || candidate.BackendRevision < 1 ||
		candidate.Weight < 1 || candidate.Weight > 1000 ||
		candidate.MaxConcurrency < 1 || candidate.MaxConcurrency > 1024 {
		return generationKey{}, ErrInvalidInput
	}
	return generationKey{
		logicalModelID: candidate.LogicalModelID, logicalModelRevision: candidate.LogicalModelRevision,
		targetID: candidate.TargetID, backendID: candidate.BackendID, backendRevision: candidate.BackendRevision,
	}, nil
}

func validObservation(observation Observation) bool {
	if observation.TimeToFirstToken < 0 || observation.OutputTokens < 0 || observation.GenerationDuration < 0 {
		return false
	}
	if observation.OutputTokens > 0 && observation.GenerationDuration <= 0 {
		return false
	}
	return finiteNonNegative(observation.TimeToFirstToken.Seconds()) &&
		finiteNonNegative(observation.GenerationDuration.Seconds())
}

func finitePositive(value float64) bool {
	return value > 0 && !math.IsNaN(value) && !math.IsInf(value, 0)
}

func finiteNonNegative(value float64) bool {
	return value >= 0 && !math.IsNaN(value) && !math.IsInf(value, 0)
}

func durationSeconds(value float64) time.Duration {
	if !finiteNonNegative(value) || value > float64(math.MaxInt64)/float64(time.Second) {
		return time.Duration(math.MaxInt64)
	}
	return time.Duration(value * float64(time.Second))
}

// TryAlternate checks immediately available capacity without overtaking queued requests.
func (broker *Broker) TryAlternate(candidates []Candidate, work float64, failedBackend string) (*Lease, error) {
	return broker.TryAlternateForSession(candidates, work, failedBackend, "")
}

func (broker *Broker) TryAlternateForSession(candidates []Candidate, work float64, failedBackend, affinity string) (*Lease, error) {
	return broker.TryAlternateForKey(candidates, work, failedBackend, affinity, "", 0)
}
func (broker *Broker) TryAlternateForKey(candidates []Candidate, work float64, failedBackend, affinity, key string, limit int) (*Lease, error) {
	if broker == nil || !finitePositive(work) || failedBackend == "" {
		return nil, ErrInvalidInput
	}
	keys, err := validateCandidates(candidates)
	if err != nil {
		return nil, err
	}
	broker.mu.Lock()
	defer broker.mu.Unlock()
	if len(broker.waiters) != 0 || broker.keyFull(key, limit) {
		return nil, ErrNoCapacity
	}
	lease, err := broker.tryAcquireLocked(candidates, keys, work, failedBackend, affinity)
	broker.assign(lease, key, false)
	return lease, err
}
