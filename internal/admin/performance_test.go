package admin

import (
	"context"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	"github.com/AkaseToshiyuki/TokenManager/internal/scheduler"
)

func TestPerformanceAttributesRollingUsageToBothResources(t *testing.T) {
	f := newUsageHTTPFixture(t)
	defer f.database.Close()
	repo, err := catalog.NewRepository(f.database.DB(), make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	monitor := NewPerformanceMonitor(repo, scheduler.NewBroker())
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
