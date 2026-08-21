// Package scheduler owns process-local queueing, load selection, and capacity
// leases. It never reads credentials, prompts, responses, or persistent data.
package scheduler

import (
	"errors"
	"math"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	maximumIdentifierBytes = 128
	ewmaAlpha              = 0.2
	maximumErrorPenalty    = 30.0
	scoreEpsilon           = 1e-12
)

var (
	ErrInvalidInput = errors.New("invalid scheduler input")
	ErrNoCandidates = errors.New("no routing candidates")
	ErrNoCapacity   = errors.New("no routing capacity")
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
	MaxConcurrency       int
}

type generationKey struct {
	logicalModelID       string
	logicalModelRevision int64
	targetID             string
	backendID            string
	backendRevision      int64
}

type targetState struct {
	candidate     Candidate
	inflight      int
	inflightWork  float64
	samples       uint64
	ewmaTTFT      float64
	ewmaOutputTPS float64
	errorPenalty  float64
}

// Broker owns all live target capacity for one TokenManager process.
type Broker struct {
	mu     sync.Mutex
	states map[generationKey]*targetState
	cursor uint64
}

func NewBroker() *Broker {
	return &Broker{states: make(map[generationKey]*targetState)}
}

// Lease is an opaque, idempotently releasable capacity claim.
type Lease struct {
	broker    *Broker
	key       generationKey
	candidate Candidate
	work      float64
	completed atomic.Bool
}

// Observation is the bounded result used to update prediction history.
type Observation struct {
	Success            bool
	TimeToFirstToken   time.Duration
	OutputTokens       int64
	GenerationDuration time.Duration
}

// TargetSnapshot is a safe process-local metrics projection.
type TargetSnapshot struct {
	Candidate     Candidate
	Inflight      int
	InflightWork  float64
	Samples       uint64
	EWMATTFT      time.Duration
	EWMAOutputTPS float64
	ErrorPenalty  time.Duration
}

// TryAcquire chooses the lowest-score non-saturated candidate and atomically
// claims one unit of its hard concurrency capacity.
func (broker *Broker) TryAcquire(candidates []Candidate, estimatedWork float64) (*Lease, error) {
	if broker == nil || broker.states == nil || !finitePositive(estimatedWork) {
		return nil, ErrInvalidInput
	}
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

	broker.mu.Lock()
	defer broker.mu.Unlock()
	logicalModelID := candidates[0].LogicalModelID
	for key, state := range broker.states {
		if key.logicalModelID == logicalModelID && state.inflight == 0 {
			if _, current := active[key]; !current {
				delete(broker.states, key)
			}
		}
	}

	start := int(broker.cursor % uint64(len(candidates)))
	broker.cursor++
	selected := -1
	selectedScore := math.Inf(1)
	for offset := 0; offset < len(candidates); offset++ {
		index := (start + offset) % len(candidates)
		candidate := candidates[index]
		state := broker.states[keys[index]]
		if state == nil {
			state = &targetState{candidate: candidate}
			broker.states[keys[index]] = state
		}
		if state.inflight >= candidate.MaxConcurrency {
			continue
		}
		score := predictionScore(state, estimatedWork)
		if score+scoreEpsilon < selectedScore {
			selected = index
			selectedScore = score
		}
	}
	if selected < 0 {
		return nil, ErrNoCapacity
	}
	state := broker.states[keys[selected]]
	state.inflight++
	state.inflightWork += estimatedWork
	return &Lease{
		broker: broker, key: keys[selected], candidate: candidates[selected], work: estimatedWork,
	}, nil
}

func predictionScore(state *targetState, estimatedWork float64) float64 {
	weight := float64(state.candidate.Weight)
	if state.samples == 0 || !finitePositive(state.ewmaOutputTPS) {
		return (float64(state.inflight+1) + state.errorPenalty) / weight
	}
	return (state.ewmaTTFT + (state.inflightWork+estimatedWork)/state.ewmaOutputTPS + state.errorPenalty) / weight
}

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
	lease.broker.complete(lease.key, lease.work, observation, valid)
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
	lease.broker.complete(lease.key, lease.work, Observation{}, false)
}

func (broker *Broker) complete(key generationKey, work float64, observation Observation, record bool) {
	broker.mu.Lock()
	defer broker.mu.Unlock()
	state := broker.states[key]
	if state == nil {
		return
	}
	if state.inflight > 0 {
		state.inflight--
	}
	state.inflightWork = math.Max(0, state.inflightWork-work)
	if !record {
		return
	}
	if !observation.Success {
		state.errorPenalty = math.Min(maximumErrorPenalty, state.errorPenalty+1)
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
	state.errorPenalty *= 0.5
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
	defer broker.mu.Unlock()
	result := make([]TargetSnapshot, 0, len(broker.states))
	for _, state := range broker.states {
		result = append(result, TargetSnapshot{
			Candidate: state.candidate, Inflight: state.inflight, InflightWork: state.inflightWork,
			Samples: state.samples, EWMATTFT: durationSeconds(state.ewmaTTFT),
			EWMAOutputTPS: state.ewmaOutputTPS, ErrorPenalty: durationSeconds(state.errorPenalty),
		})
	}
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
