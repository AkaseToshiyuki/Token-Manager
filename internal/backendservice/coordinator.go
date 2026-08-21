package backendservice

import (
	"strings"
	"sync"
	"sync/atomic"
)

type coordinatorState struct {
	global   chan struct{}
	mu       sync.Mutex
	backends map[string]*permitLease
}

var processCoordinatorState = &coordinatorState{
	global:   make(chan struct{}, MaxConcurrentProbes),
	backends: make(map[string]*permitLease),
}

// Coordinator is a process-wide non-blocking concurrency facade. Every
// facade returned by ProcessCoordinator shares the same global capacity and
// per-Backend registry, so constructing multiple Probers cannot bypass it.
type Coordinator struct {
	state *coordinatorState
}

func ProcessCoordinator() *Coordinator {
	return &Coordinator{state: processCoordinatorState}
}

type permitLease struct {
	coordinator *coordinatorState
	backendID   string
	used        atomic.Bool
	released    atomic.Bool
}

// ProbePermit is an opaque, idempotently releasable capability. A Backend-
// bound permit must remain held across BeginProbe, network I/O, and
// CompleteProbe.
type ProbePermit struct {
	lease *permitLease
}

func (coordinator *Coordinator) TryAcquire() (*ProbePermit, error) {
	return coordinator.tryAcquire("")
}

func (coordinator *Coordinator) TryAcquireBackend(backendID string) (*ProbePermit, error) {
	if strings.TrimSpace(backendID) == "" || backendID != strings.TrimSpace(backendID) {
		return nil, newError(CodeValidationFailed)
	}
	return coordinator.tryAcquire(backendID)
}

func (coordinator *Coordinator) tryAcquire(backendID string) (*ProbePermit, error) {
	if coordinator == nil || coordinator.state == nil {
		return nil, newError(CodeValidationFailed)
	}
	lease := &permitLease{coordinator: coordinator.state, backendID: backendID}
	if backendID != "" {
		coordinator.state.mu.Lock()
		if _, exists := coordinator.state.backends[backendID]; exists {
			coordinator.state.mu.Unlock()
			return nil, ErrProbeBusy
		}
		coordinator.state.backends[backendID] = lease
		coordinator.state.mu.Unlock()
	}

	select {
	case coordinator.state.global <- struct{}{}:
		return &ProbePermit{lease: lease}, nil
	default:
		if backendID != "" {
			coordinator.state.mu.Lock()
			if coordinator.state.backends[backendID] == lease {
				delete(coordinator.state.backends, backendID)
			}
			coordinator.state.mu.Unlock()
		}
		return nil, ErrProbeBusy
	}
}

func (permit *ProbePermit) BackendID() string {
	if permit == nil || permit.lease == nil {
		return ""
	}
	return permit.lease.backendID
}

func (permit *ProbePermit) Release() {
	if permit == nil || permit.lease == nil || !permit.lease.released.CompareAndSwap(false, true) {
		return
	}
	lease := permit.lease
	<-lease.coordinator.global
	if lease.backendID != "" {
		lease.coordinator.mu.Lock()
		if lease.coordinator.backends[lease.backendID] == lease {
			delete(lease.coordinator.backends, lease.backendID)
		}
		lease.coordinator.mu.Unlock()
	}
}

func (permit *ProbePermit) claimFor(coordinator *Coordinator, backendID string) bool {
	return permit != nil && permit.lease != nil && coordinator != nil && coordinator.state != nil &&
		permit.lease.coordinator == coordinator.state && permit.lease.backendID == backendID &&
		backendID != "" && !permit.lease.released.Load() && permit.lease.used.CompareAndSwap(false, true)
}
