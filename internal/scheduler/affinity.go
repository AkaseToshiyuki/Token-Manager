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
		b := e.Value.(*sessionBinding)
		b.lastUsed = now
		s.recent.MoveToFront(e)
		return b.target
	}
	return ""
}

func (s *sessionBindings) bind(key, target string, now time.Time) {
	if s.byKey == nil {
		s.byKey = make(map[string]*list.Element)
		s.byTarget = make(map[string]int)
	}
	if e := s.byKey[key]; e != nil {
		if e.Value.(*sessionBinding).target == target {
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
