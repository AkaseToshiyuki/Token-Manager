package scheduler

import (
	"context"
	"errors"
	"time"
)

var ErrKeyFull = errors.New("key execution capacity is full")

type QueuePolicy struct {
	QueueOnKeyLimit  bool `json:"queue_on_key_limit"`
	MaxPerKey        int  `json:"max_per_key"`
	TimeoutSeconds   int  `json:"timeout_seconds"`
	UpdateSeconds    int  `json:"update_seconds"`
	HeartbeatSeconds int  `json:"heartbeat_seconds"`
	ShowETA          bool `json:"show_eta"`
}

func DefaultQueuePolicy() QueuePolicy {
	return QueuePolicy{QueueOnKeyLimit: true, MaxPerKey: 16, TimeoutSeconds: 1800, UpdateSeconds: 2, HeartbeatSeconds: 10, ShowETA: true}
}
func (p QueuePolicy) Valid() bool {
	return p.MaxPerKey >= 1 && p.MaxPerKey <= 4096 && p.TimeoutSeconds >= 1 && p.TimeoutSeconds <= 7200 && p.UpdateSeconds >= 1 && p.UpdateSeconds <= 60 && p.HeartbeatSeconds >= 1 && p.HeartbeatSeconds <= 60
}
func (b *Broker) Policy() QueuePolicy {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.policy
}

type QueueStatus struct {
	Ticket           string `json:"ticket"`
	Position         int    `json:"position"`
	Reason           string `json:"reason"`
	WaitedMS         int64  `json:"waited_ms"`
	EstimatedStartAt *int64 `json:"estimated_start_at"`
}

type Admission struct {
	Limit     int
	Protocol  string
	Interval  time.Duration
	Immediate bool
	Notify    func(QueueStatus) error
}

func (b *Broker) keyFull(key string, limit int) bool {
	return key != "" && limit > 0 && b.keyRunning[key] >= limit
}
func (b *Broker) assign(l *Lease, key string, queued bool) {
	if l == nil {
		return
	}
	l.queued = queued
	l.owner = key
	if key != "" {
		b.keyRunning[key]++
	}
}
func (l *Lease) Queued() bool          { return l.queued }
func (l *Lease) ObserveOutput(n int64) { l.output.Store(n) }

// The caller owns all writes. The dispatch path only sends a buffered result,
// never calls into the network, and can win a cancellation race exactly once.
func (b *Broker) await(ctx context.Context, w *waiter, a Admission) (*Lease, error) {
	cancel := func(err error) (*Lease, error) {
		b.mu.Lock()
		removed := b.removeWaiterLocked(w)
		if removed {
			b.dispatchWaitersLocked()
		}
		b.mu.Unlock()
		if !removed {
			if r := <-w.result; r.lease != nil {
				r.lease.Release()
			}
		}
		return nil, err
	}
	var ticks <-chan time.Time
	if a.Notify != nil && a.Interval > 0 {
		t := time.NewTicker(a.Interval)
		defer t.Stop()
		ticks = t.C
	}
	notify := a.Immediate && a.Notify != nil
	for {
		if notify {
			b.mu.Lock()
			now := b.now()
			if b.estimates == nil || now.Sub(b.estimatedAt) >= time.Second {
				b.refreshEstimates(now, b.sortedWaitersLocked(now))
			}
			s, waiting := b.estimates[w]
			b.mu.Unlock()
			if waiting && ctx.Err() == nil {
				if err := a.Notify(s); err != nil {
					return cancel(err)
				}
			}
		}
		select {
		case r := <-w.result:
			if err := ctx.Err(); err != nil {
				if r.lease != nil {
					r.lease.Release()
				}
				return nil, err
			}
			return r.lease, r.err
		case <-ctx.Done():
			return cancel(ctx.Err())
		case <-ticks:
			notify = true
		}
	}
}

// QueueFor excludes admin identifiers and unrelated keys or protocols.
func (b *Broker) QueueFor(key, protocol string) []QueueStatus {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := []QueueStatus{}
	if key == "" || len(b.waiters) == 0 {
		return out
	}
	now := b.now()
	ordered := b.sortedWaitersLocked(now)
	if b.estimates == nil || now.Sub(b.estimatedAt) >= time.Second {
		b.refreshEstimates(now, ordered)
	}
	for _, w := range ordered {
		if w.key == key && w.protocol == protocol {
			out = append(out, b.estimates[w])
		}
	}
	return out
}
