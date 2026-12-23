package admin

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	"github.com/AkaseToshiyuki/TokenManager/internal/inference"
	"github.com/AkaseToshiyuki/TokenManager/internal/scheduler"
)

func TestPerformanceAttributesRollingUsageToBothResources(t *testing.T) {
	f := newUsageHTTPFixture(t)
	defer f.database.Close()
	repo, err := catalog.NewRepository(f.database.DB(), make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	monitor := NewPerformanceMonitor(repo, scheduler.NewBroker(), nil)
	var recorded int64
	if err := f.database.DB().QueryRow("select recorded_at from usage_records").Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		offset        int64
		input, output int64
	}{{-1, 0, 0}, {0, 5, 2}, {59999, 5, 2}, {60000, 0, 0}} {
		frame, err := monitor.collect(context.Background(), time.UnixMilli(recorded+tc.offset))
		if err != nil || len(frame.Resources) != 2 {
			t.Fatalf("frame: %v %v", frame, err)
		}
		for _, v := range frame.Resources {
			if v.InputTokens != tc.input || v.OutputTokens != tc.output {
				t.Errorf("%s at %d has %d/%d", v.Kind, tc.offset, v.InputTokens, v.OutputTokens)
			}
		}
	}
}

func TestPerformanceHistoryAlignsGapsAndResourceIdentity(t *testing.T) {
	m := new(PerformanceMonitor)
	now := time.Unix(1700000000, 0)
	a := resourcePerformance{PerformanceResource: catalog.PerformanceResource{Kind: "route", ID: "same", RPM: 3}}
	b := resourcePerformance{PerformanceResource: catalog.PerformanceResource{Kind: "backend", ID: "same", RPM: 7}}
	for _, offset := range []int64{-61, -59, -2, 0} {
		sec := now.Unix() + offset
		rows := []resourcePerformance{a}
		if offset == 0 {
			rows = []resourcePerformance{b, a}
		}
		m.frames[sec%60] = &performanceFrame{At: sec * 1000, Waiting: 1, Inflight: 2, Resources: rows}
	}
	data := performanceSeries(m.recent(now))
	if len(data.Times) != 3 || data.Times[0] != now.Add(-59*time.Second).UnixMilli() || len(data.WaitingHistory) != 3 {
		t.Fatal(data.Times)
	}
	if data.Resources[0].History.RPM[0] != nil || *data.Resources[0].History.RPM[2] != 7 || *data.Resources[1].History.RPM[0] != 3 || data.Resources[1].History.TTFT[2] != nil {
		t.Fatal("misaligned history")
	}
}

func TestMinuteReadBeforeNextSampleIncludesOldestFractionalSecond(t *testing.T) {
	m := new(PerformanceMonitor)
	now := time.Unix(1700000000, 100*int64(time.Millisecond))
	for i := int64(1); i <= 60; i++ {
		sec := now.Unix() - i
		m.frames[sec%60] = &performanceFrame{At: sec*1000 + 800}
	}
	if n := len(m.recent(now)); n != 60 {
		t.Fatalf("got %d samples", n)
	}
}

func TestPerformanceAggregatesTotalOutputTPSAcrossInflightStreams(t *testing.T) {
	f := newUsageHTTPFixture(t)
	defer f.database.Close()
	repo, err := catalog.NewRepository(f.database.DB(), make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	tracker := inference.NewInflightTracker()
	monitor := NewPerformanceMonitor(repo, scheduler.NewBroker(), tracker)
	now := time.UnixMilli(1_700_000_000_000)
	first := tracker.Start("key-usage", "logical-usage", 3, 0, now.Add(-3*time.Second))
	first.ObserveTarget("backend-usage")
	first.Observe(10, 0, false, now.Add(-2*time.Second))
	first.Observe(40, 0, false, now.Add(-time.Second))
	second := tracker.Start("key-usage", "logical-usage", 3, 0, now.Add(-3*time.Second))
	second.ObserveTarget("backend-usage")
	second.Observe(20, 0, false, now.Add(-2*time.Second))
	second.Observe(60, 0, false, now.Add(-time.Second))
	t.Cleanup(func() { tracker.Finish(first.ID()); tracker.Finish(second.ID()) })

	frame, err := monitor.collect(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	for _, resource := range frame.Resources {
		if resource.OutputTPS != nil {
			t.Fatalf("broker ewma should stay empty without observations: %+v", resource)
		}
		switch resource.Kind {
		case "route":
			if resource.ID != "logical-usage" || resource.OutputTPSTotal == nil || *resource.OutputTPSTotal < 9.9 || *resource.OutputTPSTotal > 10.1 {
				t.Fatalf("route total tps = %+v", resource)
			}
		case "backend":
			if resource.ID != "backend-usage" || resource.OutputTPSTotal == nil || *resource.OutputTPSTotal < 9.9 || *resource.OutputTPSTotal > 10.1 {
				t.Fatalf("backend total tps = %+v", resource)
			}
		}
	}
	// 单流 EWMA 是调度器内部预测状态的投影：在途观测不得改写它。
	if targets := monitor.broker.Snapshot(); len(targets) != 0 {
		t.Fatalf("tracker leaked into broker state: %+v", targets)
	}
}

// 0.2.10：「总输出速度」展示值改为最近 10 秒滑动窗口均值。
func TestTotalOutputTPSUsesTenSecondSlidingWindow(t *testing.T) {
	f := newUsageHTTPFixture(t)
	defer f.database.Close()
	repo, err := catalog.NewRepository(f.database.DB(), make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	tracker := inference.NewInflightTracker()
	monitor := NewPerformanceMonitor(repo, scheduler.NewBroker(), tracker)
	base := time.UnixMilli(1_700_000_000_000)
	start := tracker.Start("key-usage", "logical-usage", 3, 0, base.Add(-3*time.Second))
	start.ObserveTarget("backend-usage")
	start.Observe(10, 0, false, base.Add(-2*time.Second))
	start.Observe(40, 0, false, base.Add(-time.Second))
	t.Cleanup(func() { tracker.Finish(start.ID()) })

	routeMean := func(frame performanceFrame) *float64 {
		for _, resource := range frame.Resources {
			if resource.Kind == "route" {
				return resource.OutputTPSTotal
			}
		}
		t.Fatal("route resource missing")
		return nil
	}
	expectMean := func(got *float64, want float64, at string) {
		t.Helper()
		if got == nil || *got < want-0.1 || *got > want+0.1 {
			t.Fatalf("%s mean = %+v, want %.2f", at, got, want)
		}
	}
	// Even a stream completed before the first sample contributes exactly once.
	tracker.Finish(start.ID())
	for _, tc := range []struct {
		offset int
		want   float64
	}{{0, 4}, {1, 4}, {7, 4}, {8, 3}, {9, 0}, {10, 0}} {
		frame, err := monitor.collect(context.Background(), base.Add(time.Duration(tc.offset)*time.Second))
		if err != nil {
			t.Fatal(err)
		}
		got := routeMean(frame)
		if tc.want == 0 {
			if got != nil {
				t.Fatalf("stale rate at %d: %v", tc.offset, *got)
			}
			continue
		}
		expectMean(got, tc.want, fmt.Sprintf("+%ds", tc.offset))
	}
}

func TestPerformanceMonitorRunConcurrentWithReaders(t *testing.T) {
	f := newUsageHTTPFixture(t)
	defer f.database.Close()
	repo, err := catalog.NewRepository(f.database.DB(), make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	monitor := NewPerformanceMonitor(repo, scheduler.NewBroker(), inference.NewInflightTracker())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		monitor.Run(ctx)
	}()
	const readers = 12
	results := make(chan *performanceFrame, readers)
	for i := 0; i < readers; i++ {
		go func() {
			frame, err := monitor.sample(ctx)
			if err != nil {
				t.Errorf("cold refresh: %v", err)
			}
			results <- frame
		}()
	}
	bySecond := make(map[int64]*performanceFrame)
	for i := 0; i < readers; i++ {
		frame := <-results
		if frame == nil {
			continue
		}
		second := frame.At / 1000
		if previous := bySecond[second]; previous != nil && frame != previous {
			t.Errorf("duplicate frame for second %d", second)
		}
		bySecond[second] = frame
	}
	cancel()
	<-done
	for _, frame := range monitor.recent(time.Now()) {
		if seen := bySecond[frame.At/1000]; seen != nil && seen != frame {
			t.Fatal("reader and background sampler published different frames")
		}
	}
}

func TestPerformanceSharedTargetSessions(t *testing.T) {
	f := newUsageHTTPFixture(t)
	defer f.database.Close()
	db := f.database.DB()
	repo, err := catalog.NewRepository(db, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	broker := scheduler.NewBroker()
	for _, id := range []string{"logical-usage", "second"} {
		lease, err := broker.AcquireForSession(t.Context(), []scheduler.Candidate{{LogicalModelID: id, LogicalModelRevision: 1, TargetID: "physical-usage", BackendID: "backend-usage", BackendRevision: 1, Weight: 100, MaxConcurrency: 1, AutoConcurrency: true}}, 1, 1, "key", id)
		if err != nil {
			t.Fatal(err)
		}
		if id == "second" {
			defer lease.Release()
		} else {
			lease.Release()
		}
	}
	m := NewPerformanceMonitor(repo, broker, nil)
	frame, err := m.collect(t.Context(), f.now.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range frame.Resources {
		if r.Kind == "backend" {
			if r.Sessions != 2 || r.Inflight != 1 || r.CacheHit == nil || *r.CacheHit != 0 {
				t.Fatalf("%+v", r)
			}
			return
		}
	}
	t.Fatal("missing backend")
}

func TestPerformanceCacheHitWeightedByInput(t *testing.T) {
	f := newUsageHTTPFixture(t)
	defer f.database.Close()
	db := f.database.DB()
	// Existing request has five uncached tokens. Add fifteen fully cached
	// tokens in another request, so the fraction is 75%, not 50%.
	for _, stmt := range []string{
		`INSERT INTO logical_requests(id,api_key_id,api_key_revision,protocol,endpoint,logical_model_id,priority,status,
 accepted_at,queued_at,completed_at,http_status,attempt_count,input_tokens,output_tokens,total_tokens,usage_source,usage_accuracy,finalization_digest)
 SELECT 'hit',api_key_id,api_key_revision,protocol,endpoint,logical_model_id,priority,status,
 accepted_at,queued_at,completed_at,http_status,0,15,0,15,usage_source,usage_accuracy,zeroblob(32) FROM logical_requests`,
		`INSERT INTO usage_records(request_id,api_key_id,logical_model_id,backend_id,physical_model_id,input_tokens,output_tokens,total_tokens,cached_input_tokens,source,accuracy,recorded_at)
 SELECT 'hit',api_key_id,logical_model_id,backend_id,physical_model_id,15,0,15,15,source,accuracy,recorded_at FROM usage_records`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	repo, err := catalog.NewRepository(db, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	m := NewPerformanceMonitor(repo, scheduler.NewBroker(), nil)
	a, err := m.collect(t.Context(), f.now.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	b, err := m.collect(t.Context(), f.now.Add(61*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	series := performanceSeries([]*performanceFrame{&a, &b})
	for _, r := range series.Resources {
		h := r.History.CacheHit
		if h[0] == nil || *h[0] != 75 || h[1] != nil {
			t.Fatal("invalid cache series", r.ID, h)
		}
	}
}
