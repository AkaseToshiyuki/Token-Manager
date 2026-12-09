package scheduler

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func reorderCandidate(logicalModel string) Candidate {
	return Candidate{
		LogicalModelID: logicalModel, LogicalModelRevision: 1,
		TargetID: "physical-" + logicalModel, BackendID: "backend-" + logicalModel,
		BackendRevision: 1, Weight: 100, MaxConcurrency: 1,
	}
}

// enqueueWaiters 饱和容量后让 count 个同优先级请求排队，返回它们的快照。
func enqueueWaiters(t *testing.T, broker *Broker, candidate Candidate, priority, count int) []WaiterInfo {
	t.Helper()
	initial, err := broker.TryAcquire([]Candidate{candidate}, 10)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan []*Lease, count)
	for index := 0; index < count; index++ {
		go func() {
			lease, err := broker.Acquire(context.Background(), []Candidate{candidate}, 10, priority)
			if err != nil {
				done <- nil
				return
			}
			done <- []*Lease{lease}
		}()
	}
	deadline := time.Now().Add(time.Second)
	for broker.QueueSnapshot().Waiting != count && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if broker.QueueSnapshot().Waiting != count {
		t.Fatal("waiters did not join the queue")
	}
	waiters := broker.Waiters()
	// 单个 cleanup 内先释放初始租约再回收排队获得的租约：cleanup 按
	// LIFO 执行，拆成两个会互相等待造成死锁。
	t.Cleanup(func() {
		initial.Release()
		for index := 0; index < count; index++ {
			for _, lease := range <-done {
				if lease != nil {
					lease.Release()
				}
			}
		}
	})
	return waiters
}

func TestWaitersExposeDispatchOrderAndReorderFlags(t *testing.T) {
	broker := NewBroker()
	waiters := enqueueWaiters(t, broker, reorderCandidate("logical-order"), 3, 2)
	if len(waiters) != 2 {
		t.Fatalf("waiters = %+v", waiters)
	}
	first, second := waiters[0], waiters[1]
	if first.ID == "" || second.ID == "" || first.ID == second.ID {
		t.Fatalf("waiter identifiers = %q %q", first.ID, second.ID)
	}
	if first.Priority != 3 || first.EffectivePriority != 3 || first.Waited < 0 {
		t.Fatalf("first waiter = %+v", first)
	}
	if first.LogicalModelID != "logical-order" || first.APIKeyID != "" {
		t.Fatalf("first waiter identity = %+v", first)
	}
	if !first.CanMoveDown || first.CanMoveUp {
		t.Fatalf("first reorder flags = %+v", first)
	}
	if !second.CanMoveUp || second.CanMoveDown {
		t.Fatalf("second reorder flags = %+v", second)
	}
}

func TestReorderWaiterSwapsAdjacentSamePriorityWaiters(t *testing.T) {
	broker := NewBroker()
	waiters := enqueueWaiters(t, broker, reorderCandidate("logical-swap"), 2, 2)
	if err := broker.ReorderWaiter(waiters[1].ID, true); err != nil {
		t.Fatalf("reorder up: %v", err)
	}
	after := broker.Waiters()
	if after[0].ID != waiters[1].ID || after[1].ID != waiters[0].ID {
		t.Fatalf("order after swap = %+v (was %+v)", after, waiters)
	}
	// 同类交换不改变每类 round 的取值集合，调度公平性的记账保持不变。
	if err := broker.ReorderWaiter(waiters[1].ID, true); !errors.Is(err, ErrNotSwappable) {
		t.Fatalf("reorder at boundary = %v", err)
	}
}

func TestReorderWaiterRejectsCrossPriorityAndUnknownWaiters(t *testing.T) {
	broker := NewBroker()
	candidate := reorderCandidate("logical-cross")
	low := enqueueWaiters(t, broker, candidate, 5, 1)
	waitContext, cancelWait := context.WithCancel(context.Background())
	t.Cleanup(cancelWait)
	highDone := make(chan struct{})
	go func() {
		defer close(highDone)
		if high, err := broker.Acquire(waitContext, []Candidate{candidate}, 10, 1); err == nil {
			high.Release()
		}
	}()
	deadline := time.Now().Add(time.Second)
	for broker.QueueSnapshot().Waiting != 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	waiters := broker.Waiters()
	if len(waiters) != 2 || waiters[0].Priority != 1 || waiters[1].ID != low[0].ID {
		t.Fatalf("waiters = %+v", waiters)
	}
	if err := broker.ReorderWaiter(low[0].ID, true); !errors.Is(err, ErrNotSwappable) {
		t.Fatalf("cross-priority reorder = %v", err)
	}
	if err := broker.ReorderWaiter("q404", true); !errors.Is(err, ErrUnknownWaiter) {
		t.Fatalf("unknown waiter = %v", err)
	}
	if err := broker.ReorderWaiter("", true); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("empty id = %v", err)
	}
	cancelWait()
	select {
	case <-highDone:
	case <-time.After(time.Second):
		t.Fatal("high-priority waiter did not exit")
	}
}

func TestReorderWaiterSurvivesConcurrentDispatch(t *testing.T) {
	broker := NewBroker()
	candidate := reorderCandidate("logical-race")
	// 高优先级（大的 priority 数值更靠后）… 这里全部同优先级，重排与
	// 完成释放并发进行，只要求不 panic、不丢等待者、不破坏不变量。
	waiters := enqueueWaiters(t, broker, candidate, 4, 4)
	var group sync.WaitGroup
	group.Add(3)
	go func() {
		defer group.Done()
		for index := 0; index < 200; index++ {
			list := broker.Waiters()
			if len(list) == 0 {
				continue
			}
			_ = broker.ReorderWaiter(list[len(list)-1].ID, true)
		}
	}()
	go func() {
		defer group.Done()
		for index := 0; index < 200; index++ {
			_ = broker.QueueSnapshot()
			_ = broker.Snapshot()
		}
	}()
	go func() {
		defer group.Done()
		// 持续取走队首再立即释放，触发 dispatchWaitersLocked 与重排并发。
		for index := 0; index < 50; index++ {
			ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
			lease, err := broker.Acquire(ctx, []Candidate{candidate}, 10, 4)
			cancel()
			if err == nil {
				lease.Release()
			}
		}
	}()
	group.Wait()
	if remaining := broker.QueueSnapshot().Waiting; remaining > 4 {
		t.Fatalf("waiting = %d", remaining)
	}
	for _, waiter := range waiters {
		if waiter.ID == "" {
			t.Fatal("empty waiter id")
		}
	}
}
