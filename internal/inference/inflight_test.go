package inference

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestInflightTrackerObservesProgressAndFinish(t *testing.T) {
	tracker := NewInflightTracker()
	start := time.Unix(1_700_000_000, 0)
	record := tracker.Start("key-1", "route-1", 3, 100, start)
	if record == nil || record.ID() == "" {
		t.Fatal("record missing")
	}
	record.ObserveTarget("backend-1")

	// usage 观测到达：输入由估算切换为实测，输出累计 40。
	record.Observe(40, 120, true, start.Add(time.Second))
	snapshot := tracker.Snapshot()
	if len(snapshot) != 1 {
		t.Fatal(snapshot)
	}
	state := snapshot[0]
	if state.KeyID != "key-1" || state.RouteID != "route-1" || state.BackendID != "backend-1" || state.Priority != 3 {
		t.Fatalf("snapshot identity = %+v", state)
	}
	if state.InputTokens != 120 || !state.InputObserved {
		t.Fatalf("input usage = %+v", state)
	}
	if state.OutputTokens != 40 || state.FirstTokenAt.IsZero() {
		t.Fatalf("output progress = %+v", state)
	}
	// 单个观测点首末时刻重合，瞬时速率还不可得。
	if state.OutputTPS != 0 {
		t.Fatalf("early output tps = %v", state.OutputTPS)
	}

	// 输出累计读数不回退；观测窗口推进后速率为 累计/窗口 = 80/1s。
	record.Observe(30, 0, false, start.Add(2*time.Second))
	record.Observe(80, 0, false, start.Add(2*time.Second))
	state = tracker.SnapshotAt(start.Add(2 * time.Second))[0]
	if state.OutputTokens != 80 {
		t.Fatalf("output tokens = %d", state.OutputTokens)
	}
	if state.OutputTPS < 79.9 || state.OutputTPS > 80.1 {
		t.Fatalf("windowed tps = %v", state.OutputTPS)
	}

	tracker.Finish(record.ID())
	if got := tracker.Snapshot(); len(got) != 0 {
		t.Fatalf("records after finish = %+v", got)
	}
}

func TestInflightTrackerNilSafetyAndEmptySnapshot(t *testing.T) {
	var tracker *InflightTracker
	if got := tracker.Snapshot(); len(got) != 0 {
		t.Fatalf("nil tracker snapshot = %+v", got)
	}
	tracker.Finish("r1")
	if record := tracker.Start("k", "r", 1, 1, time.Now()); record != nil {
		t.Fatal("nil tracker returned a record")
	}
	record := NewInflightTracker().Start("k", "r", 1, 1, time.Now())
	record.ObserveTarget("")
	record.Observe(0, 0, false, time.Time{})
	if got := record.ID(); got == "" {
		t.Fatal("record id missing")
	}
}

func TestForwardChatSSEFeedsInflightRecord(t *testing.T) {
	tracker := NewInflightTracker()
	record := tracker.Start("key-sse", "route-sse", 2, 50, time.Unix(1_700_000_000, 0))
	body := "data: {\"id\":\"x\",\"model\":\"physical-secret\",\"choices\":[{\"delta\":{\"content\":\"hello\"}}]}\n\n" +
		"data: {\"id\":\"x\",\"model\":\"physical-secret\",\"choices\":[{\"delta\":{\"content\":\" world\"}}],\"usage\":{\"prompt_tokens\":77,\"completion_tokens\":9}}\n\n" +
		"data: [DONE]\n\n"
	response := httptest.NewRecorder()
	observation, err := forwardChatSSE(response, strings.NewReader(body), true, "logical/sse", time.Now, record)
	if err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusOK || !observation.Completed {
		t.Fatalf("observation = %+v code=%d", observation, response.Code)
	}
	snapshot := tracker.Snapshot()
	if len(snapshot) != 1 {
		t.Fatal(snapshot)
	}
	state := snapshot[0]
	if state.OutputTokens != 9 {
		t.Fatalf("output tokens = %d", state.OutputTokens)
	}
	if !state.InputObserved || state.InputTokens != 77 {
		t.Fatalf("input usage = %+v", state)
	}
	if state.OutputTPS <= 0 {
		t.Fatalf("output tps = %v", state.OutputTPS)
	}
	tracker.Finish(record.ID())
}
