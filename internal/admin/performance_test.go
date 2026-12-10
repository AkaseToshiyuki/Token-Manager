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
			if resource.ID != "logical-usage" || resource.OutputTPSTotal == nil || *resource.OutputTPSTotal < 99.9 || *resource.OutputTPSTotal > 100.1 {
				t.Fatalf("route total tps = %+v", resource)
			}
		case "backend":
			if resource.ID != "backend-usage" || resource.OutputTPSTotal == nil || *resource.OutputTPSTotal < 99.9 || *resource.OutputTPSTotal > 100.1 {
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
	// 秒 0/1：单流瞬时速率 40 tok/s（40 Token 交付于 1 秒内）。
	if _, err := monitor.collect(context.Background(), base); err != nil {
		t.Fatal(err)
	}
	if _, err := monitor.collect(context.Background(), base.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	tracker.Finish(start.ID()) // 流结束：后续秒的瞬时和为 0
	// 窗口衰减：[40,40,0,0,0] → 均值随零样本进入线性下降。
	for _, tc := range []struct {
		offset int64
		want   float64
	}{{2, 26.67}, {3, 20}, {4, 16}} {
		frame, err := monitor.collect(context.Background(), base.Add(time.Duration(tc.offset)*time.Second))
		if err != nil {
			t.Fatal(err)
		}
		expectMean(routeMean(frame), tc.want, fmt.Sprintf("+%ds", tc.offset))
	}
	// 旧样本滚出窗口：+1s 样本在 +11s 起离开 10 秒半开窗口，
	// 全零窗口均值归零（展示位为 nil）。
	for offset := int64(5); offset <= 12; offset++ {
		frame, err := monitor.collect(context.Background(), base.Add(time.Duration(offset)*time.Second))
		if err != nil {
			t.Fatal(err)
		}
		mean := routeMean(frame)
		if offset == 10 {
			expectMean(mean, 4, "+10s")
		}
		if offset < 11 && mean == nil {
			t.Fatalf("+%ds mean unexpectedly nil", offset)
		}
		if offset >= 11 && mean != nil {
			t.Fatalf("+%ds mean = %v, want nil", offset, *mean)
		}
	}
}

// 单次采样（窗口仅 1 样本）均值等于瞬时值：行为与 0.2.9 兼容。
func TestTotalOutputTPSSingleSampleMatchesInstantaneous(t *testing.T) {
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
	t.Cleanup(func() { tracker.Finish(first.ID()) })
	frame, err := monitor.collect(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	for _, resource := range frame.Resources {
		if resource.Kind == "route" && (resource.OutputTPSTotal == nil || *resource.OutputTPSTotal < 39.9 || *resource.OutputTPSTotal > 40.1) {
			t.Fatalf("route single-sample mean = %+v", resource.OutputTPSTotal)
		}
	}
}

// 同时触发定时采样与多个读端的冷启动补采；同一秒只能写入一个样本。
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
