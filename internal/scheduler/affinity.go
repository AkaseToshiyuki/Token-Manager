package scheduler

import (
	"container/list"
	"time"
)

const maxSessionBindings = 8192
const sessionIdleTTL = 30 * time.Minute

type sessionBinding struct {
	key, target string
	lastUsed    time.Time
}

// Accessed under Broker.mu. Keys are opaque digests supplied by the gateway.
type sessionBindings struct {
	byKey    map[string]*list.Element
	byTarget map[string]int
	recent   list.List
}

func (s *sessionBindings) remove(e *list.Element) {
	b := e.Value.(*sessionBinding)
	delete(s.byKey, b.key)
	s.byTarget[b.target]--
	if s.byTarget[b.target] == 0 {
		delete(s.byTarget, b.target)
	}
	s.recent.Remove(e)
}

func (s *sessionBindings) lookup(key string, now time.Time) string {
	for e := s.recent.Back(); e != nil; e = s.recent.Back() {
		if now.Sub(e.Value.(*sessionBinding).lastUsed) < sessionIdleTTL {
			break
		}
		s.remove(e)
	}
	if e := s.byKey[key]; e != nil {
		return e.Value.(*sessionBinding).target
	}
	return ""
}

func (s *sessionBindings) bind(key, target string, now time.Time) {
	if s.byKey == nil {
		s.byKey = make(map[string]*list.Element)
		s.byTarget = make(map[string]int)
	}
	if e := s.byKey[key]; e != nil {
		b := e.Value.(*sessionBinding)
		if b.target == target {
			b.lastUsed = now
			s.recent.MoveToFront(e)
			return
		}
		s.remove(e)
	}
	if s.recent.Len() >= maxSessionBindings {
		s.remove(s.recent.Back())
	}
	s.byKey[key] = s.recent.PushFront(&sessionBinding{key, target, now})
	s.byTarget[target]++
}

const loadTTL = 12 * time.Second

type backendLoad struct {
	revision         int64
	running, waiting int
	at               time.Time
}

// ObserveLoad stores instance-wide gauges, never a second capacity limit.
func (broker *Broker) ObserveLoad(backendID string, revision int64, running, waiting int) {
	if backendID == "" || revision < 1 || running < 0 || waiting < 0 {
		return
	}
	broker.mu.Lock()
	defer broker.mu.Unlock()
	now := broker.now()
	if now.Sub(broker.lastLoadSweep) >= loadTTL {
		for id, sample := range broker.loads {
			if now.Sub(sample.at) >= loadTTL {
				delete(broker.loads, id)
			}
		}
		broker.lastLoadSweep = now
	}
	if previous := broker.loads[backendID]; previous.revision <= revision {
		broker.loads[backendID] = backendLoad{revision, running, waiting, now}
	}
}

type sessionLoad struct {
	queued                   bool
	pressure, work, bindings float64
}

func (broker *Broker) sessionLoad(c Candidate, physical *physicalCapacity, now time.Time) sessionLoad {
	limit := float64(c.MaxConcurrency)
	occupied := float64(physical.inflight)
	sample := broker.loads[c.BackendID]
	queued := false
	if age := now.Sub(sample.at); sample.revision == c.BackendRevision && age >= 0 && age < loadTTL {
		// Upstream requests include work admitted by this gateway.
		occupied = max(occupied, float64(sample.running)+float64(sample.waiting))
		queued = sample.waiting > 0
	}
	return sessionLoad{
		queued:   queued,
		pressure: occupied / limit,
		work:     physical.inflightWork / limit,
		bindings: float64(broker.sessions.byTarget[c.TargetID]+1) / float64(c.Weight),
	}
}

func (a sessionLoad) less(b sessionLoad) bool {
	if a.queued != b.queued {
		return !a.queued
	}
	if a.pressure != b.pressure {
		return a.pressure < b.pressure
	}
	if a.work != b.work {
		return a.work < b.work
	}
	return a.bindings < b.bindings
}
