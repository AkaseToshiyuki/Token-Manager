package scheduler

import (
	"container/heap"
	"math"
	"time"
)

// Project the earliest release of each occupied slot. Unknown durations stay
// unknown until a different, measured slot can serve the request.
type releases []float64

func (r releases) Len() int           { return len(r) }
func (r releases) Less(i, j int) bool { return r[i] < r[j] }
func (r releases) Swap(i, j int)      { r[i], r[j] = r[j], r[i] }
func (r *releases) Push(x any)        { *r = append(*r, x.(float64)) }
func (r *releases) Pop() any          { n := len(*r) - 1; v := (*r)[n]; *r = (*r)[:n]; return v }
func (r *releases) next(limit int) float64 {
	if limit <= 0 || r == nil || len(*r) < limit {
		return 0
	}
	// Capacity may have shrunk since the active leases were granted.
	if len(*r) > limit {
		return math.Inf(1)
	}
	return (*r)[0]
}
func (r *releases) book(limit int, finish float64) {
	if limit > 0 && len(*r) >= limit {
		heap.Pop(r)
	}
	heap.Push(r, finish)
}

type forecast struct {
	target   map[generationKey]*releases
	physical map[string]*releases
	key      map[string]*releases
}

func slots[K comparable](m map[K]*releases, k K) *releases {
	if m[k] == nil {
		m[k] = new(releases)
	}
	return m[k]
}

func durationEstimate(s *targetState) float64 {
	if s == nil || s.serviceSamples < 3 {
		return math.Inf(1)
	}
	return s.serviceSeconds
}

func (b *Broker) forecast(now time.Time) forecast {
	f := forecast{map[generationKey]*releases{}, map[string]*releases{}, map[string]*releases{}}
	for l := range b.running {
		s := b.states[l.key.logicalModelID][l.key]
		duration := durationEstimate(s)
		remaining := duration - now.Sub(l.started).Seconds()
		if produced := l.output.Load(); produced > 0 && s != nil && s.ewmaOutputTPS > 0 && s.typicalOutput > 0 && !math.IsInf(duration, 1) {
			remaining = (s.typicalOutput - float64(produced)) / s.ewmaOutputTPS
		}
		remaining = max(1, remaining, duration*.1)
		heap.Push(slots(f.target, l.key), remaining)
		heap.Push(slots(f.physical, l.key.targetID), remaining)
		if l.owner != "" {
			heap.Push(slots(f.key, l.owner), remaining)
		}
	}
	return f
}

func (b *Broker) estimate(f forecast, w *waiter, now time.Time) *int64 {
	keyStart := f.key[w.key].next(w.limit)
	pinned := ""
	if w.affinity != "" {
		if binding := b.sessions.byKey[w.affinity]; binding != nil {
			p := binding.Value.(*sessionBinding)
			if now.Sub(p.lastUsed) < sessionIdleTTL {
				for _, c := range w.candidates {
					if c.TargetID == p.target {
						pinned = p.target
						break
					}
				}
			}
		}
	}
	best, idx := math.Inf(1), -1
	for i, c := range w.candidates {
		if pinned != "" && c.TargetID != pinned {
			continue
		}
		start := max(keyStart, f.target[w.keys[i]].next(c.MaxConcurrency))
		if c.AutoConcurrency {
			start = max(start, f.physical[c.TargetID].next(c.MaxConcurrency))
		}
		if start < best {
			idx, best = i, start
		}
	}
	if idx < 0 {
		return nil
	}
	k, c := w.keys[idx], w.candidates[idx]
	end := best + durationEstimate(b.states[w.class.model][k])
	slots(f.target, k).book(c.MaxConcurrency, end)
	if c.AutoConcurrency {
		slots(f.physical, k.targetID).book(c.MaxConcurrency, end)
	} else {
		heap.Push(slots(f.physical, k.targetID), end)
	}
	if w.key != "" && w.limit > 0 {
		slots(f.key, w.key).book(w.limit, end)
	}
	if best <= 0 || best > float64(b.policy.TimeoutSeconds)-now.Sub(w.enqueued).Seconds() {
		return nil
	}
	ms := now.UnixMilli() + int64(math.Ceil(best*1000))
	return &ms
}

func (b *Broker) refreshEstimates(now time.Time, ordered []*waiter) {
	b.estimatedAt = now
	b.estimates = make(map[*waiter]QueueStatus, len(ordered))
	if len(ordered) == 0 {
		return
	}
	var f forecast
	if b.policy.ShowETA {
		f = b.forecast(now)
	}
	positions := make(map[string]int)
	for _, w := range ordered {
		positions[w.class.model]++
		s := QueueStatus{Ticket: w.ticket, Position: positions[w.class.model], Reason: "backend_capacity", WaitedMS: max(0, now.Sub(w.enqueued).Milliseconds())}
		if b.keyFull(w.key, w.limit) {
			s.Reason = "key_concurrency"
		}
		if b.policy.ShowETA {
			s.EstimatedStartAt = b.estimate(f, w, now)
		}
		b.estimates[w] = s
	}
}
