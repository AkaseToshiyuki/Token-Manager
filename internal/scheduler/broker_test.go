package scheduler

import (
	"context"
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

	pool := []Candidate{fast, slow}
	fastTraining, err := broker.TryAcquire(pool, 10)
	if err != nil {
		t.Fatal(err)
	}
	slowTraining, err := broker.TryAcquire(pool, 10)
	if err != nil {
		t.Fatal(err)
	}
	if fastTraining.Candidate() != fast || slowTraining.Candidate() != slow {
		t.Fatal("training leases selected wrong targets")
	}
	if err := fastTraining.Complete(Observation{
		Success: true, TimeToFirstToken: 100 * time.Millisecond, OutputTokens: 100, GenerationDuration: time.Second,
	}); err != nil {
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
	busySlow, err := broker.TryAcquire(pool, 10)
	if err != nil || busySlow.Candidate() != slow {
		t.Fatal("expected slow target while fast is busy")
	}
	selected.Release()
	for range 6 {
		failure, err := broker.TryAcquire(pool, 1)
		if err != nil {
			t.Fatal(err)
		}
		if err := failure.Complete(Observation{Success: false}); err != nil {
			t.Fatal(err)
		}
	}
	busySlow.Release()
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

func TestBrokerQueueOrdersByPriorityThenFIFO(t *testing.T) {
	broker := NewBroker()
	target := candidate("queued", 100, 1)
	blocker, err := broker.TryAcquire([]Candidate{target}, 1)
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		name  string
		lease *Lease
		err   error
	}
	results := make(chan result, 3)
	start := func(name string, priority int) {
		go func() {
			lease, err := broker.Acquire(context.Background(), []Candidate{target}, 1, priority)
			results <- result{name: name, lease: lease, err: err}
		}()
	}
	start("low-first", 8)
	waitForQueued(t, broker, 1)
	start("high-first", 1)
	waitForQueued(t, broker, 2)
	start("high-second", 1)
	waitForQueued(t, broker, 3)
	if snapshot := broker.QueueSnapshot(); snapshot.ByPriority[1] != 2 || snapshot.ByPriority[8] != 1 || snapshot.EstimatedWork != 3 {
		t.Fatalf("priority snapshot = %+v", snapshot)
	}
	blocker.Release()

	for _, expected := range []string{"high-first", "high-second", "low-first"} {
		select {
		case acquired := <-results:
			if acquired.err != nil || acquired.name != expected || acquired.lease == nil {
				t.Fatalf("acquired=%s err=%v, want %s", acquired.name, acquired.err, expected)
			}
			acquired.lease.Release()
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for %s", expected)
		}
	}
	if snapshot := broker.QueueSnapshot(); snapshot.Waiting != 0 {
		t.Fatalf("final queue = %+v", snapshot)
	}
}

func TestBrokerQueueSkipsBlockedUnrelatedModel(t *testing.T) {
	broker := NewBroker()
	blocked := candidate("blocked", 100, 1)
	blocker, err := broker.TryAcquire([]Candidate{blocked}, 1)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	blockedResult := make(chan error, 1)
	go func() {
		_, err := broker.Acquire(ctx, []Candidate{blocked}, 1, 0)
		blockedResult <- err
	}()
	waitForQueued(t, broker, 1)

	independent := candidate("independent", 100, 1)
	independent.LogicalModelID = "logical-2"
	lease, err := broker.Acquire(context.Background(), []Candidate{independent}, 1, 10)
	if err != nil || lease == nil {
		t.Fatalf("independent lease=%+v err=%v", lease, err)
	}
	lease.Release()
	cancel()
	if err := <-blockedResult; !errors.Is(err, context.Canceled) {
		t.Fatalf("blocked cancel error = %v", err)
	}
	blocker.Release()
}

func TestBrokerQueueIsBoundedAndCancellationDoesNotLeakCapacity(t *testing.T) {
	broker := NewBroker()
	broker.maxQueued = 1
	target := candidate("bounded", 100, 1)
	blocker, err := broker.TryAcquire([]Candidate{target}, 1)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	first := make(chan error, 1)
	go func() {
		_, err := broker.Acquire(ctx, []Candidate{target}, 1, 5)
		first <- err
	}()
	waitForQueued(t, broker, 1)
	if _, err := broker.Acquire(context.Background(), []Candidate{target}, 1, 5); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("full queue error = %v", err)
	}
	cancel()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled waiter error = %v", err)
	}
	if snapshot := broker.QueueSnapshot(); snapshot.Waiting != 0 {
		t.Fatalf("queue after cancel = %+v", snapshot)
	}
	blocker.Release()
	replacement, err := broker.TryAcquire([]Candidate{target}, 1)
	if err != nil {
		t.Fatalf("capacity leaked after cancellation: %v", err)
	}
	replacement.Release()
}

func TestBrokerQueueWorkLimitDoesNotRejectImmediateCapacity(t *testing.T) {
	broker := NewBroker()
	broker.maxQueueWork = 1
	target := candidate("work-limit", 100, 1)
	immediate, err := broker.Acquire(context.Background(), []Candidate{target}, 2, 5)
	if err != nil || immediate == nil {
		t.Fatalf("immediate oversized work lease=%+v err=%v", immediate, err)
	}
	if _, err := broker.Acquire(context.Background(), []Candidate{target}, 2, 5); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("queued work limit error = %v", err)
	}
	if snapshot := broker.QueueSnapshot(); snapshot.Waiting != 0 || snapshot.EstimatedWork != 0 {
		t.Fatalf("rejected work remained queued: %+v", snapshot)
	}
	immediate.Release()
}

func TestBrokerQueueCancellationDispatchRaceDoesNotOversell(t *testing.T) {
	for iteration := range 200 {
		broker := NewBroker()
		target := candidate("race", 100, 1)
		blocker, err := broker.TryAcquire([]Candidate{target}, 1)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		result := make(chan *Lease, 1)
		go func() {
			lease, _ := broker.Acquire(ctx, []Candidate{target}, 1, 5)
			result <- lease
		}()
		waitForQueued(t, broker, 1)
		if iteration%2 == 0 {
			cancel()
			blocker.Release()
		} else {
			blocker.Release()
			cancel()
		}
		if lease := <-result; lease != nil {
			lease.Release()
		}
		replacement, err := broker.TryAcquire([]Candidate{target}, 1)
		if err != nil {
			t.Fatalf("iteration %d leaked capacity: %v", iteration, err)
		}
		replacement.Release()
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
	for _, priority := range []int{-1, 11} {
		if _, err := NewBroker().Acquire(context.Background(), []Candidate{valid}, 1, priority); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("priority %d error = %v", priority, err)
		}
	}
	if _, err := NewBroker().Acquire(nil, []Candidate{valid}, 1, 0); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("nil context error = %v", err)
	}
}

func waitForQueued(t *testing.T, broker *Broker, expected int) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if snapshot := broker.QueueSnapshot(); snapshot.Waiting == expected {
			return
		}
		runtime.Gosched()
	}
	t.Fatalf("queue did not reach %d: %+v", expected, broker.QueueSnapshot())
}

func TestColdTargetReceivesSamples(t *testing.T) {
	b := NewBroker()
	a, c := candidate("warm", 100, 1), candidate("cold", 100, 1)
	obs := Observation{Success: true, TimeToFirstToken: 50 * time.Millisecond, OutputTokens: 100, GenerationDuration: time.Second}
	l, e := b.TryAcquire([]Candidate{a}, 32)
	if e != nil {
		t.Fatal(e)
	}
	if e = l.Complete(obs); e != nil {
		t.Fatal(e)
	}
	counts := map[string]int{}
	for i := 0; i < 20; i++ {
		l, e := b.TryAcquire([]Candidate{a, c}, 32)
		if e != nil {
			t.Fatal(e)
		}
		counts[l.Candidate().TargetID]++
		if e = l.Complete(obs); e != nil {
			t.Fatal(e)
		}
	}
	t.Logf("same weight and idle capacity, 20 sequential requests: warm=%d cold=%d", counts["warm"], counts["cold"])
	if counts["cold"] == 0 {
		t.Error("cold target never obtains first observation")
	}
}

func BenchmarkAvailableAcquireRelease(b *testing.B) {
	broker := NewBroker()
	candidates := []Candidate{candidate("left", 100, 2), candidate("right", 100, 2)}
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		lease, err := broker.Acquire(ctx, candidates, 512, 3)
		if err != nil {
			b.Fatal(err)
		}
		lease.Release()
	}
}

func TestKeyFairnessAndAging(t *testing.T) {
	b := NewBroker()
	now := time.Unix(100, 0)
	b.now = func() time.Time { return now }
	pool := []Candidate{candidate("fair", 100, 1)}
	block, err := b.TryAcquire(pool, 1)
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		name  string
		lease *Lease
	}
	out := make(chan result, 6)
	enqueue := func(name, key string, priority, count int) {
		go func() {
			l, e := b.AcquireForKey(context.Background(), pool, 1, priority, key)
			if e != nil {
				t.Error(e)
				return
			}
			out <- result{name, l}
		}()
		waitForQueued(t, b, count)
	}
	enqueue("aged", "slow", 10, 1)
	b.mu.Lock()
	now = now.Add(30 * time.Second)
	b.mu.Unlock()
	enqueue("a1", "a", 0, 2)
	enqueue("a2", "a", 0, 3)
	enqueue("a3", "a", 0, 4)
	enqueue("b1", "b", 0, 5)
	enqueue("b2", "b", 0, 6)
	block.Release()
	for _, want := range []string{"aged", "a1", "b1", "a2", "b2", "a3"} {
		select {
		case got := <-out:
			if got.name != want {
				t.Fatalf("got %s, want %s", got.name, want)
			}
			got.lease.Release()
		case <-time.After(time.Second):
			t.Fatal("queue stalled")
		}
	}
	if len(b.rounds) != 0 {
		t.Fatal("idle queue retained a class")
	}
}

func TestAutoCapacitySharedByAliasesAndRevisions(t *testing.T) {
	b := NewBroker()
	old := candidate("physical", 100, 7)
	lease, err := b.TryAcquire([]Candidate{old}, 1)
	if err != nil {
		t.Fatal(err)
	}
	alias := old
	alias.LogicalModelID = "alias"
	alias.LogicalModelRevision++
	alias.AutoConcurrency = true
	alias.MaxConcurrency = 1
	if _, err := b.TryAcquire([]Candidate{alias}, 1); !errors.Is(err, ErrNoCapacity) {
		t.Fatalf("active manual lease ignored by automatic alias: %v", err)
	}
	lease.Release()
	lease, err = b.TryAcquire([]Candidate{alias}, 1)
	if err != nil {
		t.Fatal(err)
	}
	alias.BackendRevision++
	if _, err := b.TryAcquire([]Candidate{alias}, 1); !errors.Is(err, ErrNoCapacity) {
		t.Fatalf("new revision double-counted capacity: %v", err)
	}
	lease.Release()
	if b.physical[alias.TargetID].inflight != 0 {
		t.Fatal("released target retained in flight")
	}
}

func TestRuntimeQueueLimitChangesIgnoreReorderedNotifications(t *testing.T) {
	b := NewBroker()
	b.ApplyQueueLimits(3, 30, 70)
	b.ApplyQueueLimits(2, 20, 60)
	if b.maxQueued != 30 || b.maxQueueWork != 70 {
		t.Fatal("stale write replaced queue limits")
	}
	c := candidate("one", 1, 1)
	l, err := b.TryAcquire([]Candidate{c}, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Release()
	if _, err := b.Acquire(context.Background(), []Candidate{c}, 71, 5); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("work budget not applied: %v", err)
	}
}
