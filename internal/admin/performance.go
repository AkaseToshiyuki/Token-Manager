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
	// 时刻口径逐请求推进后求和）的最近 10 秒滑动窗口均值（0.2.10，
	// 平滑轮询间隙与单点闪跳）。OutputTPS 则是调度器对单流速率的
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
	sampleMu sync.Mutex // 串行化定时采样和管理端补采。
	mu       sync.RWMutex
	frames   [60]*performanceFrame
	// tpsWindows 维护每个资源「总输出速度」的最近 10 秒滑动窗口样本，
	// sampleMu 保护写入，HTTP 历史读取只访问已发布的不可变帧。
	tpsWindows map[identity][]tpsSample
}

const (
	// 采样频率 1Hz：16 个样本 ≥ 10 秒窗口 + 时钟抖动余量。
	tpsWindowCapacity = 16
	tpsWindowDuration = 10 * time.Second
)

type tpsSample struct {
	at    int64
	value float64
}

// pruneTPSWindow 丢弃滚出窗口的旧样本，并在超容量时丢弃最旧样本。
func pruneTPSWindow(window []tpsSample, nowMillis int64) []tpsSample {
	cutoff := nowMillis - tpsWindowDuration.Milliseconds()
	start := 0
	for start < len(window) && window[start].at <= cutoff {
		start++
	}
	window = window[start:]
	if len(window) > tpsWindowCapacity {
		window = window[len(window)-tpsWindowCapacity:]
	}
	return window
}

// tpsWindowMean 返回窗口内样本均值；窗口为空或均值 ≤0 返回 nil
// （语义与旧瞬时口径一致：真无流量时展示为空/零）。
func tpsWindowMean(window []tpsSample) *float64 {
	if len(window) == 0 {
		return nil
	}
	var sum float64
	for _, sample := range window {
		sum += sample.value
	}
	mean := sum / float64(len(window))
	if mean <= 0 {
		return nil
	}
	return &mean
}

func NewPerformanceMonitor(c *catalog.Repository, b *scheduler.Broker, inflight *inference.InflightTracker) *PerformanceMonitor {
	return &PerformanceMonitor{catalog: c, broker: b, inflight: inflight, tpsWindows: make(map[identity][]tpsSample)}
}
func (m *PerformanceMonitor) Run(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		sampleCtx, cancel := context.WithTimeout(ctx, time.Second)
		_, _ = m.sample(sampleCtx)
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// sample publishes at most one frame per second, including when readers
// request a fresh frame during startup or after a missed tick.
func (m *PerformanceMonitor) sample(ctx context.Context) (*performanceFrame, error) {
	m.sampleMu.Lock()
	defer m.sampleMu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	now := time.Now()
	slot := now.Unix() % int64(len(m.frames))
	m.mu.RLock()
	current := m.frames[slot]
	m.mu.RUnlock()
	if current != nil && current.At/1000 == now.Unix() {
		return current, nil
	}
	frame, err := m.collect(ctx, now)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	m.frames[slot] = &frame
	m.mu.Unlock()
	return &frame, nil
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
	nextWindows := make(map[identity][]tpsSample, len(resources))
	result := make([]resourcePerformance, 0, len(resources))
	for _, res := range resources {
		id := identity{res.Kind, res.ID}
		v := values[id]
		// 每秒为目录内每个资源记录一个样本（含 0），窗口均值随流量
		// 退潮自然衰减；10 秒前的样本滚出窗口。
		nextWindows[id] = pruneTPSWindow(append(m.tpsWindows[id], tpsSample{now.UnixMilli(), v.tpsTotal}), now.UnixMilli())
		tpsTotal := tpsWindowMean(nextWindows[id])
		result = append(result, resourcePerformance{res, v.inflight, measuredAverage(v.ttftSum, v.ttftWeight), measuredAverage(v.tpsSum, v.tpsWeight), tpsTotal})
	}
	m.tpsWindows = nextWindows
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
		f, err := monitor.sample(r.Context())
		if err != nil {
			writeError(w, 500, "internal_error", "无法读取性能监测")
			return
		}
		frames = monitor.recent(time.UnixMilli(f.At))
		if len(frames) == 0 {
			frames = []*performanceFrame{f}
		}
	}
	writeJSON(w, http.StatusOK, performanceSeries(frames))
}
