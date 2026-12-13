package scheduler

import (
	"strconv"
	"testing"
	"time"
)

func TestFilteredCandidatesKeepHistoryUntilSuperseded(t *testing.T) {
	b := NewBroker()
	text, vision := candidate("text", 100, 1), candidate("vision", 100, 1)
	acquire := func(c Candidate) *Lease {
		t.Helper()
		l, err := b.TryAcquire([]Candidate{c}, 1)
		if err != nil || l.Candidate().TargetID != c.TargetID {
			t.Fatalf("acquire %s: %v", c.TargetID, err)
		}
		return l
	}
	if err := acquire(text).Complete(Observation{Success: true, OutputTokens: 45, GenerationDuration: time.Second}); err != nil {
		t.Fatal(err)
	}
	acquire(vision).Release()
	if got := b.Snapshot(); len(got) != 2 || got[0].EWMAOutputTPS != 45 {
		t.Fatalf("lost text measurements: %+v", got)
	}
	newer := text
	newer.BackendRevision++
	acquire(newer).Release()
	if got := b.Snapshot(); len(got) != 2 || got[0].Samples != 0 || got[0].Candidate != newer {
		t.Fatalf("stale backend: %+v", got)
	}
	next := vision
	next.LogicalModelRevision++
	acquire(next).Release()
	if got := b.Snapshot(); len(got) != 1 || got[0].Candidate != next || len(b.physical) != 1 {
		t.Fatalf("stale route: %+v", got)
	}
	// An old queue snapshot must not discard measurements of the new revision.
	acquire(text).Release()
	if got := b.Snapshot(); len(got) != 2 {
		t.Fatalf("lost current generation: %+v", got)
	}
	acquire(next).Release()
	if len(b.Snapshot()) != 1 {
		t.Fatal("did not reclaim old generation")
	}
}

func BenchmarkSessionLeaseByRouteCount(b *testing.B) {
	for _, n := range []int{1, 128, 512} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			broker := NewBroker()
			var pool []Candidate
			for i := 0; i < n; i++ {
				c := candidate(strconv.Itoa(i), 100, 4)
				c.LogicalModelID = "route-" + c.TargetID
				pool = []Candidate{c}
				l, err := broker.TryAcquire(pool, 1)
				if err != nil {
					b.Fatal(err)
				}
				l.Release()
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				l, err := broker.AcquireForSession(b.Context(), pool, 1, 1, "key", "sticky")
				if err != nil {
					b.Fatal(err)
				}
				l.Release()
			}
		})
	}
}
