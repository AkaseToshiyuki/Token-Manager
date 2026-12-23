package scheduler

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestSessionAffinitySplitsNewConversationsAndRebindsOnFailure(t *testing.T) {
	broker := NewBroker()
	a, b := candidate("A", 100, 1), candidate("B", 100, 1)
	pool := []Candidate{a, b}
	acquire := func(pool []Candidate, key string) *Lease {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		l, err := broker.AcquireForSession(ctx, pool, 1, 1, "key", key)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	first := acquire(pool, "conversation-one")
	one := first.Candidate()
	first.Release()
	second := acquire(pool, "conversation-two")
	two := second.Candidate()
	second.Release()
	if one.TargetID == two.TargetID {
		t.Fatal("new conversations not split")
	}
	held := acquire(pool, "conversation-one")
	if held.Candidate().TargetID != one.TargetID {
		t.Fatal("lost affinity")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, e := broker.AcquireForSession(ctx, pool, 1, 1, "key", "conversation-one"); !errors.Is(e, context.DeadlineExceeded) {
		t.Fatalf("saturated pinned session: %v", e)
	}
	other := acquire(pool, "conversation-two")
	other.Release()
	held.Release()
	alternate, e := broker.TryAlternateForSession(pool, 1, one.BackendID, "conversation-one")
	if e != nil || alternate.Candidate().TargetID != two.TargetID {
		t.Fatal("failed to rebind", e)
	}
	alternate.Release()
	next := acquire(pool, "conversation-one")
	if next.Candidate().TargetID != two.TargetID {
		t.Fatal("lost new binding")
	}
	next.Release()
	changed := acquire([]Candidate{one}, "conversation-one")
	changed.Release()
	next = acquire(pool, "conversation-one")
	if next.Candidate().TargetID != one.TargetID {
		t.Fatal("failed to replace a removed target")
	}
	next.Release()
}

func TestSessionBindingsExpireAndAreBounded(t *testing.T) {
	var s sessionBindings
	at := time.Now()
	for i := range maxSessionBindings + 1 {
		s.bind(fmt.Sprint(i), "target", at)
	}
	if s.byTarget["target"] != maxSessionBindings || s.lookup("0", at) != "" {
		t.Fatal("limit")
	}
	if s.lookup("1", at.Add(sessionIdleTTL)) != "" || len(s.byKey) != 0 || len(s.byTarget) != 0 {
		t.Fatal("expiry")
	}
}

func TestSessionLoadPrefersFreeInstanceWithoutMovingPinnedTraffic(t *testing.T) {
	broker := NewBroker()
	a, b := candidate("a", 100, 4), candidate("b", 100, 4)
	pool := []Candidate{a, b}
	acquire := func(key string, want Candidate) {
		t.Helper()
		lease, err := broker.AcquireForSession(t.Context(), pool, 1, 1, "key", key)
		if err != nil {
			t.Fatal(err)
		}
		defer lease.Release()
		if lease.Candidate() != want {
			t.Fatalf("selected %s, want %s", lease.Candidate().TargetID, want.TargetID)
		}
	}
	broker.ObserveLoad(a.BackendID, 1, 3, 0)
	acquire("first", b)
	broker.ObserveLoad(b.BackendID, 1, 0, 1)
	acquire("first", b)
	acquire("second", a)
	broker.ObserveLoad(a.BackendID, 1, 4, 6)
	// Both report queues. The gauges guide selection without blocking admission.
	acquire("third", b)
}

func TestSessionLoadExpiresAndRespectsBackendRevision(t *testing.T) {
	broker := NewBroker()
	now := time.Unix(1000, 0)
	broker.now = func() time.Time { return now }
	c := candidate("a", 1, 4)
	physical := &physicalCapacity{inflight: 2}
	broker.ObserveLoad(c.BackendID, 1, 2, 0)
	if got := broker.sessionLoad(c, physical, now); got.pressure != 0.5 {
		t.Fatal("double counted gateway leases", got)
	}
	broker.ObserveLoad(c.BackendID, 2, 3, 1)
	broker.ObserveLoad(c.BackendID, 1, 1, 8)
	if got := broker.sessionLoad(c, physical, now); got.queued || got.pressure != 0.5 {
		t.Fatal("read load for another revision", got)
	}
	c.BackendRevision = 2
	if got := broker.sessionLoad(c, physical, now); !got.queued || got.pressure != 1 {
		t.Fatal("lost current load", got)
	}
	now = now.Add(loadTTL)
	if got := broker.sessionLoad(c, physical, now); got.queued || got.pressure != 0.5 {
		t.Fatal("used stale load", got)
	}
	broker.ObserveLoad("new", 1, 0, 0)
	if len(broker.loads) != 1 {
		t.Fatal("expired backend retained")
	}
}

func TestSessionWorkAcrossLogicalRoutes(t *testing.T) {
	broker := NewBroker()
	a, b := candidate("a", 100, 4), candidate("b", 100, 4)
	for _, tc := range []struct {
		c    Candidate
		work float64
	}{{a, 10000}, {b, 10}} {
		tc.c.LogicalModelID = "other-route"
		l, err := broker.TryAcquire([]Candidate{tc.c}, tc.work)
		if err != nil {
			t.Fatal(err)
		}
		defer l.Release()
	}
	lease, err := broker.AcquireForSession(t.Context(), []Candidate{a, b}, 1, 1, "key", "first")
	if err != nil {
		t.Fatal(err)
	}
	if lease.Candidate() != b {
		t.Error("picked the longer workload at equal occupancy")
	}
	lease.Release()
	lease.Release()
	if got := broker.physical[b.TargetID].inflightWork; got != 10 {
		t.Fatalf("remaining work %v, want 10", got)
	}
}

func TestBlockedLookupDoesNotRenewSession(t *testing.T) {
	var bindings sessionBindings
	now := time.Unix(1000, 0)
	bindings.bind("session", "a", now)
	bindings.lookup("session", now.Add(sessionIdleTTL-time.Second))
	if bindings.lookup("session", now.Add(sessionIdleTTL)) != "" {
		t.Fatal("looking up a blocked session extended the binding")
	}
	bindings.bind("session", "a", now)
	bindings.bind("session", "a", now.Add(time.Minute))
	if bindings.lookup("session", now.Add(sessionIdleTTL)) != "a" {
		t.Fatal("a new lease did not renew the binding")
	}
}

func BenchmarkSaturatedSessionRecheck(b *testing.B) {
	broker := NewBroker()
	pool := []Candidate{candidate("a", 1, 1), candidate("b", 1, 1)}
	held, err := broker.AcquireForSession(b.Context(), pool, 1, 1, "key", "sticky")
	if err != nil {
		b.Fatal(err)
	}
	defer held.Release()
	for i := range 128 {
		other := candidate(fmt.Sprintf("other-%d", i), 1, 1)
		other.LogicalModelID = other.TargetID
		lease, err := broker.TryAcquire([]Candidate{other}, 1)
		if err != nil {
			b.Fatal(err)
		}
		lease.Release()
	}
	keys, err := validateCandidates(pool)
	if err != nil {
		b.Fatal(err)
	}
	broker.mu.Lock()
	defer broker.mu.Unlock()
	b.ReportAllocs()
	for b.Loop() {
		if _, err := broker.tryAcquireLocked(pool, keys, 1, "", "sticky"); err != ErrNoCapacity {
			b.Fatalf("blocked session: %v", err)
		}
	}
}

func TestSessionSnapshotExpiresIdleBindings(t *testing.T) {
	b := NewBroker()
	at := time.Now()
	b.now = func() time.Time { return at }
	lease, err := b.AcquireForSession(t.Context(), []Candidate{candidate("a", 100, 1)}, 1, 1, "key", "first")
	if err != nil {
		t.Fatal(err)
	}
	lease.Release()
	if b.Snapshot()[0].BoundSessions != 1 {
		t.Fatal("missing session")
	}
	at = at.Add(sessionIdleTTL)
	if b.Snapshot()[0].BoundSessions != 0 {
		t.Fatal("expired binding")
	}
}
