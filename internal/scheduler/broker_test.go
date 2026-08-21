package scheduler

import (
	"errors"
	"math"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func candidate(target string, weight, maximum int) Candidate {
	return Candidate{
		LogicalModelID: "logical-1", LogicalModelRevision: 1,
		TargetID: target, BackendID: "backend-" + target, BackendRevision: 1,
		Weight: weight, MaxConcurrency: maximum,
	}
}

func TestBrokerColdSelectionHonorsWeightCapacityAndTieRotation(t *testing.T) {
	broker := NewBroker()
	light := candidate("light", 100, 2)
	heavy := candidate("heavy", 200, 1)
	first, err := broker.TryAcquire([]Candidate{light, heavy}, 10)
	if err != nil || first.Candidate().TargetID != heavy.TargetID {
		t.Fatalf("first lease = %+v, %v", first, err)
	}
	second, err := broker.TryAcquire([]Candidate{light, heavy}, 10)
	if err != nil || second.Candidate().TargetID != light.TargetID {
		t.Fatalf("second lease = %+v, %v", second, err)
	}
	third, err := broker.TryAcquire([]Candidate{light, heavy}, 10)
	if err != nil || third.Candidate().TargetID != light.TargetID {
		t.Fatalf("third lease = %+v, %v", third, err)
	}
	if _, err := broker.TryAcquire([]Candidate{light, heavy}, 10); !errors.Is(err, ErrNoCapacity) {
		t.Fatalf("saturated acquire error = %v", err)
	}
	first.Release()
	second.Release()
	third.Release()
	third.Release()
	for _, snapshot := range broker.Snapshot() {
		if snapshot.Inflight != 0 || snapshot.InflightWork != 0 {
			t.Fatalf("released snapshot = %+v", snapshot)
		}
	}

	tieBroker := NewBroker()
	left := candidate("left", 100, 1)
	right := candidate("right", 100, 1)
	counts := map[string]int{}
	for range 20 {
		lease, err := tieBroker.TryAcquire([]Candidate{left, right}, 1)
		if err != nil {
			t.Fatal(err)
		}
		counts[lease.Candidate().TargetID]++
		lease.Release()
	}
	if counts[left.TargetID] != 10 || counts[right.TargetID] != 10 {
		t.Fatalf("tie distribution = %v", counts)
	}
}

func TestBrokerPredictionUsesTTFTTPSAndRecentErrors(t *testing.T) {
	broker := NewBroker()
	fast := candidate("fast", 100, 1)
	slow := candidate("slow", 100, 1)

	fastTraining, err := broker.TryAcquire([]Candidate{fast}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if err := fastTraining.Complete(Observation{
		Success: true, TimeToFirstToken: 100 * time.Millisecond,
		OutputTokens: 100, GenerationDuration: time.Second,
	}); err != nil {
		t.Fatal(err)
	}
	slowTraining, err := broker.TryAcquire([]Candidate{slow}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if err := slowTraining.Complete(Observation{
		Success: true, TimeToFirstToken: 500 * time.Millisecond,
		OutputTokens: 20, GenerationDuration: time.Second,
	}); err != nil {
		t.Fatal(err)
	}

	selected, err := broker.TryAcquire([]Candidate{slow, fast}, 100)
	if err != nil || selected.Candidate().TargetID != fast.TargetID {
		t.Fatalf("predicted selection = %+v, %v", selected, err)
	}
	selected.Release()
	for range 6 {
		failure, err := broker.TryAcquire([]Candidate{fast}, 1)
		if err != nil {
			t.Fatal(err)
		}
		if err := failure.Complete(Observation{Success: false}); err != nil {
			t.Fatal(err)
		}
	}
	selected, err = broker.TryAcquire([]Candidate{fast, slow}, 100)
	if err != nil || selected.Candidate().TargetID != slow.TargetID {
		t.Fatalf("error-penalized selection = %+v, %v", selected, err)
	}
	selected.Release()
}

func TestBrokerSeparatesConfigurationGenerations(t *testing.T) {
	broker := NewBroker()
	oldCandidate := candidate("same", 100, 1)
	oldLease, err := broker.TryAcquire([]Candidate{oldCandidate}, 4)
	if err != nil {
		t.Fatal(err)
	}
	newCandidate := oldCandidate
	newCandidate.LogicalModelRevision = 2
	newCandidate.BackendRevision = 2
	newLease, err := broker.TryAcquire([]Candidate{newCandidate}, 4)
	if err != nil {
		t.Fatalf("new generation was blocked by old lease: %v", err)
	}
	if snapshots := broker.Snapshot(); len(snapshots) != 2 || snapshots[0].Inflight != 1 || snapshots[1].Inflight != 1 {
		t.Fatalf("generation snapshots = %+v", snapshots)
	}
	oldLease.Release()
	if _, err := broker.TryAcquire([]Candidate{newCandidate}, 1); !errors.Is(err, ErrNoCapacity) {
		t.Fatalf("new generation hard cap error = %v", err)
	}
	if snapshots := broker.Snapshot(); len(snapshots) != 1 || snapshots[0].Candidate.BackendRevision != 2 {
		t.Fatalf("stale generation was not pruned: %+v", snapshots)
	}
	newLease.Release()
}

func TestBrokerInvalidObservationStillReleasesCapacity(t *testing.T) {
	broker := NewBroker()
	target := candidate("invalid-observation", 100, 1)
	lease, err := broker.TryAcquire([]Candidate{target}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.Complete(Observation{OutputTokens: 1}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("invalid observation error = %v", err)
	}
	if replacement, err := broker.TryAcquire([]Candidate{target}, 1); err != nil {
		t.Fatalf("invalid observation leaked capacity: %v", err)
	} else {
		replacement.Release()
	}
	if err := lease.Complete(Observation{Success: true}); err != nil {
		t.Fatalf("duplicate completion error = %v", err)
	}
}

func TestBrokerTenThousandDeterministicAcquisitionsPreserveInvariants(t *testing.T) {
	broker := NewBroker()
	candidates := []Candidate{
		candidate("a", 100, 2), candidate("b", 200, 3), candidate("c", 50, 1),
	}
	for index := range 10_000 {
		lease, err := broker.TryAcquire(candidates, float64(index%97+1))
		if err != nil {
			t.Fatalf("acquire %d: %v", index, err)
		}
		observation := Observation{Success: index%11 != 0}
		if observation.Success {
			observation.TimeToFirstToken = time.Duration(index%20) * time.Millisecond
			observation.OutputTokens = int64(index%64 + 1)
			observation.GenerationDuration = time.Duration(index%100+1) * time.Millisecond
		}
		if err := lease.Complete(observation); err != nil {
			t.Fatalf("complete %d: %v", index, err)
		}
	}
	for _, snapshot := range broker.Snapshot() {
		if snapshot.Inflight != 0 || snapshot.InflightWork != 0 ||
			math.IsNaN(snapshot.EWMAOutputTPS) || math.IsInf(snapshot.EWMAOutputTPS, 0) {
			t.Fatalf("invalid final snapshot = %+v", snapshot)
		}
	}
}

func TestBrokerConcurrentAcquireNeverOversells(t *testing.T) {
	broker := NewBroker()
	target := candidate("concurrent", 100, 8)
	var active atomic.Int64
	var maximum atomic.Int64
	var successes atomic.Int64
	var wait sync.WaitGroup
	for range 1_000 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			lease, err := broker.TryAcquire([]Candidate{target}, 1)
			if errors.Is(err, ErrNoCapacity) {
				return
			}
			if err != nil {
				t.Errorf("TryAcquire: %v", err)
				return
			}
			successes.Add(1)
			current := active.Add(1)
			for {
				observed := maximum.Load()
				if current <= observed || maximum.CompareAndSwap(observed, current) {
					break
				}
			}
			runtime.Gosched()
			active.Add(-1)
			lease.Release()
		}()
	}
	wait.Wait()
	if successes.Load() == 0 || maximum.Load() > int64(target.MaxConcurrency) {
		t.Fatalf("successes/maximum = %d/%d", successes.Load(), maximum.Load())
	}
	if snapshots := broker.Snapshot(); len(snapshots) != 1 || snapshots[0].Inflight != 0 || snapshots[0].InflightWork != 0 {
		t.Fatalf("concurrent final snapshot = %+v", snapshots)
	}
}

func TestBrokerRejectsInvalidInputs(t *testing.T) {
	valid := candidate("valid", 100, 1)
	tests := []struct {
		name       string
		broker     *Broker
		candidates []Candidate
		work       float64
		want       error
	}{
		{name: "nil broker", candidates: []Candidate{valid}, work: 1, want: ErrInvalidInput},
		{name: "no candidates", broker: NewBroker(), work: 1, want: ErrNoCandidates},
		{name: "zero work", broker: NewBroker(), candidates: []Candidate{valid}, want: ErrInvalidInput},
		{name: "nan work", broker: NewBroker(), candidates: []Candidate{valid}, work: math.NaN(), want: ErrInvalidInput},
		{name: "bad weight", broker: NewBroker(), candidates: []Candidate{func() Candidate { value := valid; value.Weight = 0; return value }()}, work: 1, want: ErrInvalidInput},
		{name: "duplicate", broker: NewBroker(), candidates: []Candidate{valid, valid}, work: 1, want: ErrInvalidInput},
		{name: "mixed pool", broker: NewBroker(), candidates: []Candidate{valid, func() Candidate {
			value := valid
			value.TargetID = "other"
			value.BackendID = "backend-other"
			value.LogicalModelID = "logical-2"
			return value
		}()}, work: 1, want: ErrInvalidInput},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := test.broker.TryAcquire(test.candidates, test.work); !errors.Is(err, test.want) {
				t.Fatalf("error = %v, want %v", err, test.want)
			}
		})
	}
}
