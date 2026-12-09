package admin

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	"github.com/AkaseToshiyuki/TokenManager/internal/inference"
	"github.com/AkaseToshiyuki/TokenManager/internal/scheduler"
)

type resourcePerformance struct {
	catalog.PerformanceResource
	Inflight  int      `json:"inflight"`
	TTFT      *float64 `json:"ttft_ms"`
	OutputTPS *float64 `json:"output_tps"`
	// OutputTPSTotal 是「总输出速度」：所有在途流瞬时速率之和（按交付
	// 时刻口径逐请求推进后求和）。OutputTPS 则是调度器对单流速率的
	// EWMA 均值——两者口径不同，展示位置不得混用。
	OutputTPSTotal *float64 `json:"output_tps_total"`
}
type observedLoad struct {
	inflight                               int
	tpsTotal                               float64
	ttftSum, tpsSum, ttftWeight, tpsWeight float64
}

func (s *observedLoad) add(t scheduler.TargetSnapshot) {
	s.inflight += t.Inflight
	n := float64(t.Samples)
	s.ttftSum += float64(t.EWMATTFT) / float64(time.Millisecond) * n
	s.ttftWeight += n
	if t.EWMAOutputTPS > 0 {
		s.tpsSum += t.EWMAOutputTPS * n
		s.tpsWeight += n
	}
}
func measuredAverage(total, count float64) *float64 {
	if count == 0 {
		return nil
	}
	v := total / count
	return &v
}

type identity struct{ kind, id string }

type performanceFrame struct {
	At                int64
	Waiting, Inflight int
	Resources         []resourcePerformance
}

// One sampler serves every browser. Published frames are immutable.
type PerformanceMonitor struct {
	catalog  *catalog.Repository
	broker   *scheduler.Broker
	inflight *inference.InflightTracker
	mu       sync.RWMutex
	frames   [60]*performanceFrame
}

func NewPerformanceMonitor(c *catalog.Repository, b *scheduler.Broker, inflight *inference.InflightTracker) *PerformanceMonitor {
	return &PerformanceMonitor{catalog: c, broker: b, inflight: inflight}
}
func (m *PerformanceMonitor) Run(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		now := time.Now()
		sampleCtx, cancel := context.WithTimeout(ctx, time.Second)
		f, err := m.collect(sampleCtx, now)
		cancel()
		if err == nil {
			m.mu.Lock()
			m.frames[(f.At/1000)%60] = &f
			m.mu.Unlock()
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
func (m *PerformanceMonitor) collect(ctx context.Context, now time.Time) (performanceFrame, error) {
	resources, err := m.catalog.PerformanceResources(ctx, now)
	if err != nil {
		return performanceFrame{}, err
	}

	values := make(map[identity]observedLoad, len(resources))
	inflight := 0
	for _, t := range m.broker.Snapshot() {
		inflight += t.Inflight
		for _, k := range []identity{{"route", t.Candidate.LogicalModelID}, {"backend", t.Candidate.BackendID}} {
			v := values[k]
			v.add(t)
			values[k] = v
		}
	}
	// 总输出速度 = 所有在途流瞬时速率之和。调度器内部的 EWMA 只描述
	// 单流均值并参与打分，这里只读聚合、不改写内部状态。
	for _, s := range m.inflight.Snapshot() {
		if s.OutputTPS <= 0 {
			continue
		}
		for _, k := range []identity{{"route", s.RouteID}, {"backend", s.BackendID}} {
			v := values[k]
			v.tpsTotal += s.OutputTPS
			values[k] = v
		}
	}
	result := make([]resourcePerformance, 0, len(resources))
	for _, res := range resources {
		v := values[identity{res.Kind, res.ID}]
		var tpsTotal *float64
		if v.tpsTotal > 0 {
			total := v.tpsTotal
			tpsTotal = &total
		}
		result = append(result, resourcePerformance{res, v.inflight, measuredAverage(v.ttftSum, v.ttftWeight), measuredAverage(v.tpsSum, v.tpsWeight), tpsTotal})
	}
	return performanceFrame{now.UnixMilli(), m.broker.QueueSnapshot().Waiting, inflight, result}, nil
}

type performanceTrend struct {
	Inflight []*int     `json:"inflight"`
	RPM      []*int64   `json:"rpm"`
	Input    []*int64   `json:"input_tokens"`
	Output   []*int64   `json:"output_tokens"`
	TTFT     []*float64 `json:"ttft_ms"`
	TPS      []*float64 `json:"output_tps"`
	TPSTotal []*float64 `json:"output_tps_total"`
}
type trendResource struct {
	resourcePerformance
	History performanceTrend `json:"history"`
}
type performanceResponse struct {
	At              int64           `json:"generated_at"`
	Waiting         int             `json:"waiting"`
	Inflight        int             `json:"inflight"`
	Times           []int64         `json:"times"`
	WaitingHistory  []int           `json:"waiting_history"`
	InflightHistory []int           `json:"inflight_history"`
	Resources       []trendResource `json:"resources"`
}

func (m *PerformanceMonitor) recent(now time.Time) []*performanceFrame {
	m.mu.RLock()
	defer m.mu.RUnlock()
	frames := make([]*performanceFrame, 0, 60)
	earliest := now.Add(-time.Minute).UnixMilli()
	for second := now.Unix() - 60; second <= now.Unix(); second++ {
		f := m.frames[second%60]
		if f != nil && f.At/1000 == second && f.At > earliest && f.At <= now.UnixMilli() {
			frames = append(frames, f)
		}
	}
	return frames
}
func performanceSeries(frames []*performanceFrame) performanceResponse {
	last := frames[len(frames)-1]
	n := len(frames)
	out := performanceResponse{At: last.At, Waiting: last.Waiting, Inflight: last.Inflight, Resources: make([]trendResource, len(last.Resources))}
	index := make(map[identity]int, len(last.Resources))
	for i, v := range last.Resources {
		index[identity{v.Kind, v.ID}] = i
		out.Resources[i] = trendResource{v, performanceTrend{make([]*int, n), make([]*int64, n), make([]*int64, n), make([]*int64, n), make([]*float64, n), make([]*float64, n), make([]*float64, n)}}
	}
	for j, f := range frames {
		out.Times = append(out.Times, f.At)
		out.WaitingHistory = append(out.WaitingHistory, f.Waiting)
		out.InflightHistory = append(out.InflightHistory, f.Inflight)
		for i := range f.Resources {
			v := &f.Resources[i]
			row, ok := index[identity{v.Kind, v.ID}]
			if !ok {
				continue
			}
			h := &out.Resources[row].History
			h.Inflight[j], h.RPM[j], h.Input[j], h.Output[j] = &v.Inflight, &v.RPM, &v.InputTokens, &v.OutputTokens
			h.TTFT[j], h.TPS[j], h.TPSTotal[j] = v.TTFT, v.OutputTPS, v.OutputTPSTotal
		}
	}
	return out
}
func (h *handler) performance(w http.ResponseWriter, r *http.Request) {
	if _, err := h.authorizeOwnerRead(r); err != nil {
		h.writeAPIKeyAuthError(w, err)
		return
	}
	if r.URL.RawQuery != "" {
		writeError(w, http.StatusBadRequest, "validation_failed", "不支持该查询参数")
		return
	}
	now := time.Now()
	monitor := h.options.Performance
	if monitor == nil {
		monitor = NewPerformanceMonitor(h.catalog, h.runtimePressure, h.options.Inflight)
	}
	frames := monitor.recent(now)
	if len(frames) == 0 || now.UnixMilli()-frames[len(frames)-1].At > 2500 {
		f, err := monitor.collect(r.Context(), now)
		if err != nil {
			writeError(w, 500, "internal_error", "无法读取性能监测")
			return
		}
		frames = append(frames, &f)
	}
	writeJSON(w, http.StatusOK, performanceSeries(frames))
}
