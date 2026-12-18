package scheduler

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestQueueJointAdmission(t *testing.T) {
	b := NewBroker()
	p := DefaultQueuePolicy()
	p.MaxPerKey = 1
	b.ApplyQueueLimits(1, 20, 500, p)
	a := candidate("A", 1, 1)
	other := candidate("B", 1, 1)
	other.LogicalModelID = "other"
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	acquire := func(c Candidate, key string) (*Lease, error) {
		return b.AcquireWithQueue(ctx, []Candidate{c}, 1, 1, key, "", Admission{Limit: 1, Protocol: "openai"})
	}
	held, e := acquire(a, "first")
	if e != nil {
		t.Fatal(e)
	}
	defer held.Release()
	result := make(chan acquireResult, 1)
	go func() { l, e := acquire(a, "second"); result <- acquireResult{l, e} }()
	waitForQueued(t, b, 1)
	status := b.QueueFor("second", "openai")
	if len(status) != 1 || status[0].Reason != "backend_capacity" || status[0].EstimatedStartAt != nil || len(b.QueueFor("second", "claude"))+len(b.QueueFor("first", "openai")) != 0 {
		t.Fatal(status)
	}
	// A blocked waiter holds neither a key slot nor an independent route.
	alt, e := acquire(other, "second")
	if e != nil {
		t.Fatal(e)
	}
	held.Release()
	if len(b.Waiters()) != 1 || b.Waiters()[0].Status.Reason != "key_concurrency" {
		t.Fatal("escaped key cap")
	}
	if _, e := acquire(a, "second"); !errors.Is(e, ErrQueueFull) {
		t.Fatal(e)
	}
	if _, e := b.TryAlternateForKey([]Candidate{a}, 1, "other", "", "second", 1); !errors.Is(e, ErrNoCapacity) {
		t.Fatal(e)
	}
	alt.Release()
	r := <-result
	if r.err != nil || !r.lease.Queued() {
		t.Fatal(r.err)
	}
	defer r.lease.Release()
	p.QueueOnKeyLimit = false
	b.ApplyQueueLimits(2, 20, 500, p)
	if _, e := acquire(other, "second"); !errors.Is(e, ErrKeyFull) {
		t.Fatal(e)
	}
	if _, e := b.TryAlternateForKey([]Candidate{other}, 1, a.BackendID, "", "second", 1); !errors.Is(e, ErrNoCapacity) {
		t.Fatal(e)
	}
	r.lease.Release()
	if len(b.keyRunning)+len(b.running) != 0 {
		t.Fatal("leaked execution slot")
	}
}

func TestQueueForecastPositionAndCancellation(t *testing.T) {
	b := NewBroker()
	now := time.Unix(1000, 0)
	b.now = func() time.Time { return now }
	pool := []Candidate{candidate("A", 1, 1)}
	for range 3 {
		l, _ := b.TryAcquire(pool, 1)
		now = now.Add(11 * time.Second)
		if err := l.Complete(Observation{Success: true, TimeToFirstToken: time.Second, GenerationDuration: 10 * time.Second, OutputTokens: 100}); err != nil {
			t.Fatal(err)
		}
	}
	held, _ := b.TryAcquire(pool, 1)
	defer held.Release()
	held.ObserveOutput(40)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 2)
	for i, key := range []string{"one", "two"} {
		go func() { _, err := b.AcquireForKey(ctx, pool, 1, 1, key); done <- err }()
		waitForQueued(t, b, i+1)
	}
	rows := b.Waiters()
	for i, secs := range []int64{6, 17} {
		s := rows[i].Status
		if s.Position != i+1 || s.EstimatedStartAt == nil || *s.EstimatedStartAt != now.UnixMilli()+secs*1000 {
			t.Fatal(s)
		}
	}
	if err := b.ReorderWaiter(rows[1].ID, true); err != nil {
		t.Fatal(err)
	}
	if s := b.QueueFor("two", ""); len(s) != 1 || s[0].Position != 1 {
		t.Fatal(s)
	}
	p := DefaultQueuePolicy()
	p.ShowETA = false
	b.ApplyQueueLimits(1, 10, 500, p)
	if b.Waiters()[0].Status.EstimatedStartAt != nil {
		t.Fatal("ETA still on")
	}
	cancel()
	for range 2 {
		if !errors.Is(<-done, context.Canceled) {
			t.Fatal("cancel")
		}
	}
	if b.QueueSnapshot().Waiting != 0 {
		t.Fatal("queue leak")
	}
}

func TestNotificationFailureRacingDispatch(t *testing.T) {
	b := NewBroker()
	pool := []Candidate{candidate("A", 1, 1)}
	held, _ := b.TryAcquire(pool, 1)
	writeErr := errors.New("broken stream")
	_, err := b.AcquireWithQueue(context.Background(), pool, 1, 1, "key", "", Admission{Immediate: true, Limit: 1, Notify: func(s QueueStatus) error {
		if s.Position != 1 || s.Ticket == "" {
			t.Fatal(s)
		}
		held.Release()
		return writeErr
	}})
	if err != writeErr || b.QueueSnapshot().Waiting != 0 || len(b.running)+len(b.keyRunning) != 0 {
		t.Fatal("capacity leak", err)
	}
}
