package scheduler

import (
	"context"
	"testing"
	"time"
)

// startWaiter 在后台发起一次会排队的 Acquire，轮询到新等待者真正入队后
// 返回其 publicID 与租约通道（被拒绝时通道收到 nil）。
func startWaiter(
	t *testing.T,
	broker *Broker,
	candidate Candidate,
	priority int,
) (string, <-chan []*Lease) {
	t.Helper()
	before := map[string]bool{}
	for _, waiter := range broker.Waiters() {
		before[waiter.ID] = true
	}
	done := make(chan []*Lease, 1)
	go func() {
		lease, err := broker.Acquire(context.Background(), []Candidate{candidate}, 10, priority)
		if err != nil {
			done <- nil
			return
		}
		done <- []*Lease{lease}
	}()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		fresh := ""
		for _, waiter := range broker.Waiters() {
			if !before[waiter.ID] {
				if fresh != "" {
					t.Fatal("multiple waiters joined at once; test assumption broken")
				}
				fresh = waiter.ID
			}
		}
		if fresh != "" {
			return fresh, done
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("waiter did not join the queue")
	return "", done
}

// startWaiterLease 只发起排队并返回租约通道，适用于不关心等待者 ID 的场景。
func startWaiterLease(t *testing.T, broker *Broker, candidate Candidate, priority int) <-chan []*Lease {
	t.Helper()
	_, leases := startWaiter(t, broker, candidate, priority)
	return leases
}

func dispatchOrder(broker *Broker) []string {
	ids := []string{}
	for _, waiter := range broker.Waiters() {
		ids = append(ids, waiter.ID)
	}
	return ids
}

func waiterVanished(t *testing.T, broker *Broker, id string) bool {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		found := false
		for _, waiter := range broker.Waiters() {
			if waiter.ID == id {
				found = true
				break
			}
		}
		if !found {
			return true
		}
		time.Sleep(time.Millisecond)
	}
	return false
}

func waiterSortKeys(t *testing.T, broker *Broker, id string) (round, order uint64, found bool) {
	t.Helper()
	broker.mu.Lock()
	defer broker.mu.Unlock()
	for _, waiting := range broker.waiters {
		if waiting.publicID == id {
			return waiting.round, waiting.order, true
		}
	}
	return 0, 0, false
}

func roundsSnapshot(broker *Broker) map[queueClass]uint64 {
	broker.mu.Lock()
	defer broker.mu.Unlock()
	rounds := make(map[queueClass]uint64, len(broker.rounds))
	for class, round := range broker.rounds {
		rounds[class] = round
	}
	return rounds
}

func receiveLease(t *testing.T, ch <-chan []*Lease) *Lease {
	t.Helper()
	select {
	case leases := <-ch:
		if len(leases) != 1 {
			t.Fatal("waiter did not obtain a lease")
		}
		return leases[0]
	case <-time.After(2 * time.Second):
		t.Fatal("waiter was not dispatched in time")
		return nil
	}
}

// roundDisparityFixture 是跨类不同轮场景的句柄。
type roundDisparityFixture struct {
	broker   *Broker
	modelX   string
	secondX  string // 队列中 round=2 的 X 类等待者
	waiterY  string // Y 类 round=1 等待者
	waiterZ  string // Z 类 round=1 等待者
	leaseY   *Lease // 测试中途可释放的 Y 类容量
	leaseZ   *Lease // 测试中途可释放的 Z 类容量
	grantedX *Lease // helper 派发时占住 X 类容量的租约，释放后 secondX 可派发
	chX1     chan<- []*Lease
}

// roundDisparityBroker 构造跨类不同轮的排队场景：
//   - X/Y/Z 三类容量各为 1 且先被占满；
//   - X 类排两个等待者（同 key FIFO 使第二个 round=2），释放一份 X 容量：
//     先入队者派发，rounds[X] 抬到 1 且因后入队者仍在队而不清零；
//   - Y、Z 类各排一个 round=1 的等待者。
//
// cleanup 自动回收全部租约，防止 goroutine 泄漏。
func roundDisparityBroker(t *testing.T) roundDisparityFixture {
	t.Helper()
	broker := NewBroker()
	x := reorderCandidate("logical-round-x")
	y := reorderCandidate("logical-round-y")
	z := reorderCandidate("logical-round-z")
	leaseX, err := broker.TryAcquire([]Candidate{x}, 10)
	if err != nil {
		t.Fatal(err)
	}
	leaseY, err := broker.TryAcquire([]Candidate{y}, 10)
	if err != nil {
		t.Fatal(err)
	}
	leaseZ, err := broker.TryAcquire([]Candidate{z}, 10)
	if err != nil {
		t.Fatal(err)
	}
	chX1 := make(chan []*Lease, 1)
	chX2 := make(chan []*Lease, 1)
	for _, ch := range []*chan []*Lease{&chX1, &chX2} {
		local := ch
		go func() {
			lease, err := broker.Acquire(context.Background(), []Candidate{x}, 10, 3)
			if err != nil {
				*local <- nil
				return
			}
			*local <- []*Lease{lease}
		}()
	}
	waitForQueued(t, broker, 2)
	leaseX.Release()
	waitForQueued(t, broker, 1)
	// 竞速决定哪个 goroutine 先入队；被派发者的租约落在其一通道。
	var grantedX *Lease
	select {
	case leases := <-chX1:
		if len(leases) == 1 {
			grantedX = leases[0]
		}
	case leases := <-chX2:
		if len(leases) == 1 {
			grantedX = leases[0]
		}
	case <-time.After(2 * time.Second):
		t.Fatal("first X waiter was not dispatched in time")
	}
	_, chY := startWaiter(t, broker, y, 3)
	_, chZ := startWaiter(t, broker, z, 3)
	// 队列：Y(1) < Z(1) < 第二个X(2)（同 key FIFO 抬轮）。
	order := dispatchOrder(broker)
	fixture := roundDisparityFixture{
		broker:   broker,
		modelX:   x.LogicalModelID,
		secondX:  order[2],
		waiterY:  order[0],
		waiterZ:  order[1],
		leaseY:   leaseY,
		leaseZ:   leaseZ,
		grantedX: grantedX,
		chX1:     chX1,
	}
	t.Cleanup(func() {
		leaseY.Release()
		leaseZ.Release()
		if grantedX != nil {
			grantedX.Release()
		}
		// 逐个回收派发租约，直到队列清空（通道归属随竞速而异，逐个 select）。
		for broker.QueueSnapshot().Waiting > 0 {
			select {
			case leases := <-chX1:
				if len(leases) == 1 {
					leases[0].Release()
				}
			case leases := <-chX2:
				if len(leases) == 1 {
					leases[0].Release()
				}
			case leases := <-chY:
				if len(leases) == 1 {
					leases[0].Release()
				}
			case leases := <-chZ:
				if len(leases) == 1 {
					leases[0].Release()
				}
			case <-time.After(2 * time.Second):
				t.Fatal("waiter was not dispatched during cleanup")
			}
		}
	})
	return fixture
}

// 跨 queueClass 的相邻交换只交换层内排序键（order+sequence）：交换对占据
// 的两个位置不变，第三方等待者相对位置不动，各类记账 round 也不随交换移动。
func TestReorderWaiterCrossClassKeepsThirdPartyOrder(t *testing.T) {
	fixture := roundDisparityBroker(t)
	broker := fixture.broker
	if order := dispatchOrder(broker); order[0] != fixture.waiterY || order[1] != fixture.waiterZ ||
		order[2] != fixture.secondX {
		t.Fatalf("initial order = %v, want [%s %s %s]",
			order, fixture.waiterY, fixture.waiterZ, fixture.secondX)
	}
	classX := queueClass{fixture.modelX, 3}
	if rounds := roundsSnapshot(broker); rounds[classX] != 1 {
		t.Fatalf("rounds before swap = %v, want X:1", rounds)
	}
	// secondX（X 类）上移：与邻居 waiterZ（Z 类）跨类交换。
	if err := broker.ReorderWaiter(fixture.secondX, true); err != nil {
		t.Fatalf("reorder up: %v", err)
	}
	// 交换对 {Z, secondX} 仍占第 2、3 位，第三方 waiterY 的位置不动。
	if order := dispatchOrder(broker); order[0] != fixture.waiterY ||
		order[1] != fixture.secondX || order[2] != fixture.waiterZ {
		t.Fatalf("order after swap = %v, want [%s %s %s]",
			order, fixture.waiterY, fixture.secondX, fixture.waiterZ)
	}
	// 记账 round 不随交换移动：只有层内排序键 order 互换。
	if round, order, found := waiterSortKeys(t, broker, fixture.secondX); !found || round != 2 || order != 1 {
		t.Fatalf("secondX (round,order) = (%d,%d) found=%v, want (2,1)", round, order, found)
	}
	if round, order, found := waiterSortKeys(t, broker, fixture.waiterZ); !found || round != 1 || order != 2 {
		t.Fatalf("waiterZ (round,order) = (%d,%d) found=%v, want (1,2)", round, order, found)
	}
	if round, order, found := waiterSortKeys(t, broker, fixture.waiterY); !found || round != 1 || order != 1 {
		t.Fatalf("waiterY (round,order) = (%d,%d) found=%v, want (1,1)", round, order, found)
	}
}

// 交换后派发时，各类 rounds 计数器按等待者自己的 round 回写；跨类借来的
// 排序轮次不得抬高接收方类的计数器。
func TestReorderWaiterDoesNotBorrowRoundsAcrossClasses(t *testing.T) {
	fixture := roundDisparityBroker(t)
	broker := fixture.broker
	x := reorderCandidate(fixture.modelX)
	classX := queueClass{fixture.modelX, 3}
	if rounds := roundsSnapshot(broker); rounds[classX] != 1 || len(rounds) != 1 {
		t.Fatalf("rounds before swap = %v, want only X:1", rounds)
	}
	if err := broker.ReorderWaiter(fixture.secondX, true); err != nil {
		t.Fatalf("reorder up: %v", err)
	}
	// 交换本身不改任何类的 rounds 计数器。
	if rounds := roundsSnapshot(broker); rounds[classX] != 1 || len(rounds) != 1 {
		t.Fatalf("rounds after swap = %v, want only X:1", rounds)
	}
	// 再排一个 X 类等待者，保住 rounds[X] 不因 X 类清空被删除。
	thirdX, _ := startWaiter(t, broker, x, 3) // 同 key FIFO：round 3
	// 释放 X 容量 → secondX（交换后队首）派发：用自己的 round=2 回写
	// rounds[X]；旧实现持有交换借来的 Z 类 round=1，rounds[X] 会停在 1。
	fixture.grantedX.Release()
	if !waiterVanished(t, broker, fixture.secondX) {
		t.Fatal("secondX was not dispatched after releasing X capacity")
	}
	if rounds := roundsSnapshot(broker); rounds[classX] != 2 {
		t.Fatalf("rounds[X] after dispatch = %d, want 2（旧实现借入 Z 的 round 停在 1）", rounds[classX])
	}
	// thirdX 仍在队且其自身 round 未受交换影响。
	if round, _, found := waiterSortKeys(t, broker, thirdX); !found || round != 3 {
		t.Fatalf("thirdX round = %d (found=%v), want 3", round, found)
	}
}
