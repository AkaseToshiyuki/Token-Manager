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
