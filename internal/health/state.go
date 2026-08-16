// Package health implements the deterministic Backend health and circuit
// breaker state machine. It performs no I/O; persistence and probe scheduling
// are owned by higher-level services.
package health

import (
	"errors"
	"fmt"
	"time"
)

type HealthState string

const (
	Unknown   HealthState = "unknown"
	Healthy   HealthState = "healthy"
	Degraded  HealthState = "degraded"
	Unhealthy HealthState = "unhealthy"
	Disabled  HealthState = "disabled"
)

type CircuitState string

const (
	Closed   CircuitState = "closed"
	Open     CircuitState = "open"
	HalfOpen CircuitState = "half_open"
)

type Signal string

const (
	Success      Signal = "success"
	HardFailure  Signal = "hard_failure"
	SoftOverload Signal = "soft_overload"
)

var (
	ErrInvalidPolicy = errors.New("invalid health policy")
	ErrInvalidState  = errors.New("invalid health state")
	ErrInvalidSignal = errors.New("invalid health signal")
)

// Policy freezes the thresholds used by the state machine. HalfOpenLease must
// be longer than the maximum compound probe so a crashed worker eventually
// releases the single half-open permit.
type Policy struct {
	HardFailureThreshold int
	RecoverySuccesses    int
	OpenCooldown         time.Duration
	HalfOpenLease        time.Duration
}

func DefaultPolicy() Policy {
	return Policy{
		HardFailureThreshold: 3,
		RecoverySuccesses:    2,
		OpenCooldown:         15 * time.Second,
		HalfOpenLease:        30 * time.Second,
	}
}

// State is the complete durable state required for deterministic recovery.
// PermitUntil is the cooldown deadline while open and the in-flight lease
// deadline while half-open. A nil half-open deadline means no probe owns the
// permit, as happens after the first successful recovery observation.
type State struct {
	Health               HealthState
	Circuit              CircuitState
	ConsecutiveFailures  int
	ConsecutiveSuccesses int
	PermitUntil          *time.Time
}

// ProbeDecision describes an atomic BeginProbe result. Persist must be saved
// with optimistic concurrency before the caller starts network I/O. A false
// Allowed decision never changes state.
type ProbeDecision struct {
	State      State
	Allowed    bool
	Persist    bool
	Transition bool
}

func Initial() State {
	return State{Health: Unknown, Circuit: Closed}
}

func DisabledState() State {
	return State{Health: Disabled, Circuit: Closed}
}

// BeginProbe obtains the circuit-breaker probe permit. Callers must compare
// and persist this result atomically; evaluating two copies in memory is not a
// substitute for a database compare-and-swap.
func BeginProbe(policy Policy, current State, now time.Time) (ProbeDecision, error) {
	if err := validate(policy, current, now); err != nil {
		return ProbeDecision{}, err
	}
	switch current.Circuit {
	case Closed:
		if current.Health == Disabled {
			return ProbeDecision{State: current}, nil
		}
		return ProbeDecision{State: current, Allowed: true}, nil
	case Open:
		if now.Before(*current.PermitUntil) {
			return ProbeDecision{State: current}, nil
		}
		next := current
		next.Health = Unhealthy
		next.Circuit = HalfOpen
		next.ConsecutiveFailures = 0
		next.ConsecutiveSuccesses = 0
		next.PermitUntil = timePointer(now.Add(policy.HalfOpenLease))
		return ProbeDecision{State: next, Allowed: true, Persist: true, Transition: true}, nil
	case HalfOpen:
		if current.PermitUntil != nil && now.Before(*current.PermitUntil) {
			return ProbeDecision{State: current}, nil
		}
		next := current
		next.PermitUntil = timePointer(now.Add(policy.HalfOpenLease))
		return ProbeDecision{State: next, Allowed: true, Persist: true}, nil
	default:
		return ProbeDecision{}, ErrInvalidState
	}
}

// Apply records a completed permitted probe. changed is true whenever durable
// counters or deadlines changed; transition is true only when health/circuit
// changed and therefore a history event must be appended.
func Apply(policy Policy, current State, signal Signal, observedAt time.Time) (next State, changed, transition bool, err error) {
	if err := validate(policy, current, observedAt); err != nil {
		return State{}, false, false, err
	}
	if signal != Success && signal != HardFailure && signal != SoftOverload {
		return State{}, false, false, ErrInvalidSignal
	}
	if current.Health == Disabled {
		return current, false, false, nil
	}
	if current.Circuit == Open {
		return State{}, false, false, fmt.Errorf("%w: an open circuit has no probe permit", ErrInvalidState)
	}

	next = current
	switch signal {
	case HardFailure:
		next.ConsecutiveSuccesses = 0
		if current.Circuit == HalfOpen {
			next.Health = Unhealthy
			next.Circuit = Open
			next.ConsecutiveFailures = policy.HardFailureThreshold
			next.PermitUntil = timePointer(observedAt.Add(policy.OpenCooldown))
			break
		}
		next.ConsecutiveFailures = min(current.ConsecutiveFailures+1, policy.HardFailureThreshold)
		if next.ConsecutiveFailures >= policy.HardFailureThreshold {
			next.Health = Unhealthy
			next.Circuit = Open
			next.PermitUntil = timePointer(observedAt.Add(policy.OpenCooldown))
		} else if current.Health == Healthy {
			next.Health = Degraded
		}
	case Success:
		next.ConsecutiveFailures = 0
		if current.Circuit == HalfOpen {
			next.ConsecutiveSuccesses = current.ConsecutiveSuccesses + 1
			next.PermitUntil = nil
			if next.ConsecutiveSuccesses >= policy.RecoverySuccesses {
				next.Health = Healthy
				next.Circuit = Closed
				next.ConsecutiveSuccesses = 0
			} else {
				next.Health = Degraded
			}
			break
		}
		switch current.Health {
		case Unknown, Healthy:
			next.Health = Healthy
			next.ConsecutiveSuccesses = 0
		case Degraded:
			next.ConsecutiveSuccesses = current.ConsecutiveSuccesses + 1
			if next.ConsecutiveSuccesses >= policy.RecoverySuccesses {
				next.Health = Healthy
				next.ConsecutiveSuccesses = 0
			}
		default:
			next.ConsecutiveSuccesses = current.ConsecutiveSuccesses + 1
		}
	case SoftOverload:
		next.ConsecutiveFailures = 0
		next.ConsecutiveSuccesses = 0
		if current.Health == Unknown || current.Health == Healthy {
			next.Health = Degraded
		}
		if current.Circuit == HalfOpen {
			next.PermitUntil = nil
		}
	}

	transition = next.Health != current.Health || next.Circuit != current.Circuit
	changed = transition || next.ConsecutiveFailures != current.ConsecutiveFailures ||
		next.ConsecutiveSuccesses != current.ConsecutiveSuccesses || !equalTimePointers(next.PermitUntil, current.PermitUntil)
	return next, changed, transition, nil
}

func DisableState(current State) (State, bool) {
	next := DisabledState()
	return next, next != currentWithoutPointer(current) || current.PermitUntil != nil
}

func EnableState(current State) (State, bool) {
	next := Initial()
	return next, next != currentWithoutPointer(current) || current.PermitUntil != nil
}

func validate(policy Policy, state State, now time.Time) error {
	if policy.HardFailureThreshold < 1 || policy.RecoverySuccesses < 1 ||
		policy.OpenCooldown <= 0 || policy.HalfOpenLease <= 0 {
		return ErrInvalidPolicy
	}
	if now.IsZero() || state.ConsecutiveFailures < 0 || state.ConsecutiveSuccesses < 0 ||
		!validHealth(state.Health) || !validCircuit(state.Circuit) {
		return ErrInvalidState
	}
	if state.Health == Disabled && (state.Circuit != Closed || state.ConsecutiveFailures != 0 ||
		state.ConsecutiveSuccesses != 0 || state.PermitUntil != nil) {
		return ErrInvalidState
	}
	if state.Circuit == Open && (state.Health != Unhealthy || state.PermitUntil == nil) {
		return ErrInvalidState
	}
	if state.Circuit == Closed && state.PermitUntil != nil {
		return ErrInvalidState
	}
	return nil
}

func validHealth(state HealthState) bool {
	switch state {
	case Unknown, Healthy, Degraded, Unhealthy, Disabled:
		return true
	default:
		return false
	}
}

func validCircuit(state CircuitState) bool {
	return state == Closed || state == Open || state == HalfOpen
}

func timePointer(value time.Time) *time.Time {
	value = value.UTC()
	return &value
}

func equalTimePointers(left, right *time.Time) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return left.Equal(*right)
}

func currentWithoutPointer(state State) State {
	state.PermitUntil = nil
	return state
}
