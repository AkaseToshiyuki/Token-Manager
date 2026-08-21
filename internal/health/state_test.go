package health

import (
	"errors"
	"testing"
	"time"
)

var testNow = time.Date(2026, time.August, 16, 12, 0, 0, 0, time.UTC)

func TestHardFailuresDegradeThenOpenCircuit(t *testing.T) {
	policy := DefaultPolicy()
	state := State{Health: Healthy, Circuit: Closed}

	state = applyExpected(t, policy, state, HardFailure, Degraded, Closed, 1, 0, true)
	state = applyExpected(t, policy, state, HardFailure, Degraded, Closed, 2, 0, false)
	state = applyExpected(t, policy, state, HardFailure, Unhealthy, Open, 3, 0, true)
	if state.PermitUntil == nil || !state.PermitUntil.Equal(testNow.Add(policy.OpenCooldown)) {
		t.Fatalf("open deadline = %v", state.PermitUntil)
	}
}

func TestUnknownToleratesTwoFailuresAndSuccessBecomesHealthy(t *testing.T) {
	policy := DefaultPolicy()
	state := Initial()
	state = applyExpected(t, policy, state, HardFailure, Unknown, Closed, 1, 0, false)
	state = applyExpected(t, policy, state, HardFailure, Unknown, Closed, 2, 0, false)
	state = applyExpected(t, policy, state, Success, Healthy, Closed, 0, 0, true)
}

func TestDegradedRequiresTwoConsecutiveSuccesses(t *testing.T) {
	policy := DefaultPolicy()
	state := State{Health: Degraded, Circuit: Closed, ConsecutiveFailures: 1}
	state = applyExpected(t, policy, state, Success, Degraded, Closed, 0, 1, false)
	state = applyExpected(t, policy, state, Success, Healthy, Closed, 0, 0, true)

	state = State{Health: Degraded, Circuit: Closed, ConsecutiveSuccesses: 1}
	state = applyExpected(t, policy, state, HardFailure, Degraded, Closed, 1, 0, false)
}

func TestSoftOverloadDegradesWithoutOpeningCircuit(t *testing.T) {
	policy := DefaultPolicy()
	for _, start := range []State{
		{Health: Unknown, Circuit: Closed, ConsecutiveFailures: 2},
		{Health: Healthy, Circuit: Closed, ConsecutiveSuccesses: 1},
		{Health: Degraded, Circuit: Closed, ConsecutiveFailures: 2},
	} {
		next, changed, _, err := Apply(policy, start, SoftOverload, testNow)
		if err != nil {
			t.Fatal(err)
		}
		if next.Health != Degraded || next.Circuit != Closed || next.ConsecutiveFailures != 0 || next.ConsecutiveSuccesses != 0 {
			t.Fatalf("overload from %+v = %+v", start, next)
		}
		if !changed {
			t.Fatal("overload did not report durable change")
		}
	}
}

func TestOpenCooldownAndHalfOpenRecoveryLease(t *testing.T) {
	policy := DefaultPolicy()
	deadline := testNow.Add(policy.OpenCooldown)
	state := State{Health: Unhealthy, Circuit: Open, ConsecutiveFailures: 3, PermitUntil: &deadline}

	before, err := BeginProbe(policy, state, deadline.Add(-time.Nanosecond))
	if err != nil || before.Allowed || before.Persist || before.State != state {
		t.Fatalf("probe before cooldown = %+v, err=%v", before, err)
	}
	permit, err := BeginProbe(policy, state, deadline)
	if err != nil || !permit.Allowed || !permit.Persist || !permit.Transition || permit.State.Circuit != HalfOpen {
		t.Fatalf("half-open permit = %+v, err=%v", permit, err)
	}
	if permit.State.PermitUntil == nil || !permit.State.PermitUntil.Equal(deadline.Add(policy.HalfOpenLease)) {
		t.Fatalf("half-open lease = %v", permit.State.PermitUntil)
	}
	blocked, err := BeginProbe(policy, permit.State, deadline.Add(time.Second))
	if err != nil || blocked.Allowed || blocked.Persist {
		t.Fatalf("second concurrent half-open permit = %+v, err=%v", blocked, err)
	}

	first, _, transitioned, err := Apply(policy, permit.State, Success, deadline.Add(2*time.Second))
	if err != nil || !transitioned || first.Health != Degraded || first.Circuit != HalfOpen || first.ConsecutiveSuccesses != 1 || first.PermitUntil != nil {
		t.Fatalf("first half-open success = %+v, transition=%v err=%v", first, transitioned, err)
	}
	secondPermit, err := BeginProbe(policy, first, deadline.Add(3*time.Second))
	if err != nil || !secondPermit.Allowed || !secondPermit.Persist {
		t.Fatalf("second recovery permit = %+v, err=%v", secondPermit, err)
	}
	recovered, _, transitioned, err := Apply(policy, secondPermit.State, Success, deadline.Add(4*time.Second))
	if err != nil || !transitioned || recovered != (State{Health: Healthy, Circuit: Closed}) {
		t.Fatalf("second half-open success = %+v, transition=%v err=%v", recovered, transitioned, err)
	}
}

func TestHalfOpenFailureReopensAndRenewsCooldown(t *testing.T) {
	policy := DefaultPolicy()
	lease := testNow.Add(policy.HalfOpenLease)
	state := State{Health: Unhealthy, Circuit: HalfOpen, PermitUntil: &lease}
	next, _, transitioned, err := Apply(policy, state, HardFailure, testNow)
	if err != nil || !transitioned || next.Health != Unhealthy || next.Circuit != Open || next.ConsecutiveFailures != 3 {
		t.Fatalf("half-open failure = %+v, transition=%v err=%v", next, transitioned, err)
	}
	if next.PermitUntil == nil || !next.PermitUntil.Equal(testNow.Add(policy.OpenCooldown)) {
		t.Fatalf("renewed cooldown = %v", next.PermitUntil)
	}
}

func TestExpiredHalfOpenLeaseCanBeReacquired(t *testing.T) {
	policy := DefaultPolicy()
	expired := testNow.Add(-time.Second)
	state := State{Health: Unhealthy, Circuit: HalfOpen, PermitUntil: &expired}
	decision, err := BeginProbe(policy, state, testNow)
	if err != nil || !decision.Allowed || !decision.Persist || decision.Transition {
		t.Fatalf("reacquire expired lease = %+v, err=%v", decision, err)
	}
	if decision.State.PermitUntil == nil || !decision.State.PermitUntil.Equal(testNow.Add(policy.HalfOpenLease)) {
		t.Fatalf("renewed lease = %v", decision.State.PermitUntil)
	}
}

func TestDisableAndEnableResetAllState(t *testing.T) {
	deadline := testNow.Add(time.Minute)
	current := State{Health: Unhealthy, Circuit: Open, ConsecutiveFailures: 3, PermitUntil: &deadline}
	disabled, changed := DisableState(current)
	if !changed || disabled != DisabledState() {
		t.Fatalf("DisableState = %+v changed=%v", disabled, changed)
	}
	enabled, changed := EnableState(disabled)
	if !changed || enabled != Initial() {
		t.Fatalf("EnableState = %+v changed=%v", enabled, changed)
	}
	next, changed, transition, err := Apply(DefaultPolicy(), disabled, Success, testNow)
	if err != nil || changed || transition || next != disabled {
		t.Fatalf("disabled observation = %+v/%v/%v err=%v", next, changed, transition, err)
	}
}

func TestRejectsInvalidPolicyStateAndSignal(t *testing.T) {
	if _, err := BeginProbe(Policy{}, Initial(), testNow); !errors.Is(err, ErrInvalidPolicy) {
		t.Fatalf("invalid policy error = %v", err)
	}
	if _, err := BeginProbe(DefaultPolicy(), State{Health: Unhealthy, Circuit: Open}, testNow); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("invalid open state error = %v", err)
	}
	if _, _, _, err := Apply(DefaultPolicy(), Initial(), Signal("other"), testNow); !errors.Is(err, ErrInvalidSignal) {
		t.Fatalf("invalid signal error = %v", err)
	}
	deadline := testNow.Add(time.Second)
	open := State{Health: Unhealthy, Circuit: Open, PermitUntil: &deadline}
	if _, _, _, err := Apply(DefaultPolicy(), open, Success, testNow); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("observation without permit error = %v", err)
	}
}

func applyExpected(t *testing.T, policy Policy, current State, signal Signal, health HealthState, circuit CircuitState, failures, successes int, transition bool) State {
	t.Helper()
	next, changed, gotTransition, err := Apply(policy, current, signal, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("Apply reported no durable change")
	}
	if next.Health != health || next.Circuit != circuit || next.ConsecutiveFailures != failures || next.ConsecutiveSuccesses != successes || gotTransition != transition {
		t.Fatalf("Apply(%+v, %s) = %+v transition=%v, want %s/%s failures=%d successes=%d transition=%v",
			current, signal, next, gotTransition, health, circuit, failures, successes, transition)
	}
	return next
}
