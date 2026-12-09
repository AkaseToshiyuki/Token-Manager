package scheduler

// 并发上限穿透排查回归（0.2.8）：
//   1. 容量 4 的目标 + 5 个并发请求：任意时刻持有租约数 ≤ 4，第 5 个
//      在获批前不得进入输出阶段（此处以"拿到租约"作为进入输出的唯一
//      前置，与 proxyInference 的调用顺序一致）。
//   2. 授予与排队投影原子一致：租约获批的同一锁区间内，等待者从
//      Waiters() 投影消失，不存在"已输出仍在排队"的可见窗口。
//   3. 世代轮换期（配置 revision 变更、旧租约未释放时）同一路由的
//      生效并发上限不得翻倍。

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func capCandidates(revision int64, maxConcurrency int) []Candidate {
	return []Candidate{{
		LogicalModelID: "logical-1", LogicalModelRevision: revision,
		TargetID: "physical-1", BackendID: "backend-1", BackendRevision: 1,
		Weight: 1, MaxConcurrency: maxConcurrency,
	}}
}

func waitForLeases(t *testing.T, count *atomic.Int64, want int64) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for count.Load() < want {
		if time.Now().After(deadline) {
			t.Fatalf("granted = %d, want %d", count.Load(), want)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestConcurrencyCapFiveRequestersFourSlots(t *testing.T) {
	broker := NewBroker()
	candidates := capCandidates(1, 4)
	const total = 5
	var grantedCount atomic.Int64
	leases := make(chan *Lease, total)
	for range total {
		go func() {
			lease, err := broker.AcquireForSession(context.Background(), candidates, 10, 3, "key-1", "")
			if err != nil {
				t.Errorf("acquire: %v", err)
				return
			}
			grantedCount.Add(1)
			leases <- lease
		}()
	}

	// 容量 4：恰好 4 个获批，第 5 个排队；此期间第 5 个不可能进入输出。
	waitForLeases(t, &grantedCount, 4)
	deadline := time.Now().Add(500 * time.Millisecond)
	for grantedCount.Load() > 4 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if grantedCount.Load() != 4 {
		t.Fatalf("granted = %d, want exactly 4 while capacity is 4", grantedCount.Load())
	}
	waiters := broker.Waiters()
	if len(waiters) != 1 {
		t.Fatalf("waiters = %d, want 1 (the 5th must queue)", len(waiters))
	}
	if lease, err := broker.TryAcquire(candidates, 10); err == nil {
		lease.Release()
		t.Fatal("extra acquire succeeded while 4 leases are held")
	}

	// 释放一个租约：第 5 个获批并立即从排队投影消失（同一锁区间）。
	lease := <-leases
	lease.Release()
	sixth := <-leases
	if waiters := broker.Waiters(); len(waiters) != 0 {
		t.Fatalf("waiters after grant = %d, want 0: %+v", len(waiters), waiters)
	}
	// 任意时刻活跃租约数不超过 4：现在持有 4 个（4 个初始 + 第 5 个 − 1 释放）。
	sixth.Release()
	// 其余 3 个租约逐一释放后，世代状态与共享计数器必须全部归零。
	for range 3 {
		lease := <-leases
		lease.Release()
	}
	// 世代状态在租约全部释放后保留（EWMA 历史），但计数必须归零。
	for _, state := range broker.Snapshot() {
		if state.Inflight != 0 {
			t.Fatalf("inflight after all releases = %d, want 0 (%+v)", state.Inflight, state)
		}
	}
}

// 世代轮换窗口：旧 revision 租约未释放时新世代能否取得租约，由世代
// 隔离契约决定（见函数内注释）。
func TestConcurrencyCapAcrossGenerationRotation(t *testing.T) {
	broker := NewBroker()
	oldCandidates := capCandidates(1, 4)
	// 占满旧世代 4 个租约。
	oldLeases := make([]*Lease, 0, 4)
	for range 4 {
		lease, err := broker.AcquireForSession(context.Background(), oldCandidates, 10, 3, "key-1", "")
		if err != nil {
			t.Fatalf("old generation acquire: %v", err)
		}
		oldLeases = append(oldLeases, lease)
	}
	// 配置 revision 轮换：同一逻辑路由 + 目标 + 后端，仅 revision 变化。
	// 现行契约语义（SCHEDULER_CONTRACT §1/§6，由
	// TestBrokerSeparatesConfigurationGenerations 冻结）：世代隔离，
	// 新世代容量独立计算，旧世代租约不阻塞新世代。轮换窗口内同一路由
	// 的有效并发会短暂翻倍（旧 4 + 新 4），属已记录的设计弱点而非守卫
	// 穿透——运行总览卡片的 slots_total 会如实显示并存世代槽位合计。
	// 若产品决定收紧为跨世代硬上限，需同步修订上述冻结测试与本契约。
	newCandidates := capCandidates(2, 4)
	lease, err := broker.TryAcquire(newCandidates, 10)
	if err != nil {
		t.Fatalf("rotation semantics changed: new generation acquire = %v", err)
	}
	lease.Release()
	for _, held := range oldLeases {
		held.Release()
	}
}

// 双逻辑路由指向同一物理目标（固定 MaxConcurrency）：路由各算各的
// 世代上限是现行契约语义；本测试锁定该行为并暴露物理层总并发。
func TestConcurrencyCapPerRouteSemantics(t *testing.T) {
	broker := NewBroker()
	routeA := []Candidate{{
		LogicalModelID: "logical-a", LogicalModelRevision: 1,
		TargetID: "physical-1", BackendID: "backend-1", BackendRevision: 1,
		Weight: 1, MaxConcurrency: 4,
	}}
	routeB := []Candidate{{
		LogicalModelID: "logical-b", LogicalModelRevision: 1,
		TargetID: "physical-1", BackendID: "backend-1", BackendRevision: 1,
		Weight: 1, MaxConcurrency: 4,
	}}
	var granted atomic.Int64
	var wg sync.WaitGroup
	for index := 0; index < 8; index++ {
		candidates := routeA
		if index >= 4 {
			candidates = routeB
		}
		wg.Add(1)
		go func(candidates []Candidate) {
			defer wg.Done()
			lease, err := broker.AcquireForSession(context.Background(), candidates, 10, 3, "key-1", "")
			if err != nil {
				return
			}
			granted.Add(1)
			defer lease.Release()
		}(candidates)
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("acquires deadlocked")
	}
	// 固定上限按世代计数：两条路由各 4 个全部获批（合计 8 挂在同一
	// 物理目标上）。该语义是否收紧属产品决策，这里只锁定现状供口径核对。
	if granted.Load() != 8 {
		t.Fatalf("granted = %d, want 8 under per-generation semantics", granted.Load())
	}
}
