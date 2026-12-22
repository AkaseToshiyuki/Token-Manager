package inference

import (
	"sort"
	"strconv"
	"sync"
	"time"
)

// InflightTracker 记录每个正在执行的推理请求的实时进度，供管理端
// 「在途与排队」运行总览展示。它只保存标识符与计数，不保存 Prompt、
// 响应正文或凭据。所有方法都可以在 nil 接收者上调用：测试里直接以
// 结构体字面量构造 Service 时，在途观测自动退化为空操作。
type InflightTracker struct {
	mu        sync.Mutex
	next      uint64
	failovers []*FailoverStatus
	records   map[string]*InflightRecord
	outputMu  sync.Mutex
	output    [100]outputBucket
}

// InflightRecord 是单个在途请求的可变进度快照。计数字段由各协议的流式
// 转发路径在收到内容时推进，读取方通过 Snapshot 拿到一致的拷贝。
type InflightRecord struct {
	observeProgress func(int64)
	tracker         *InflightTracker
	id              string
	keyID           string
	routeID         string
	priority        int
	startedAt       time.Time

	mu            sync.Mutex
	backendID     string
	inputTokens   int64
	inputObserved bool
	outputTokens  int64
	firstTokenAt  int64 // unix nano；0 表示尚未收到首个内容帧
	lastTokenAt   int64
}

// NewInflightTracker returns an empty tracker.
func NewInflightTracker() *InflightTracker {
	return &InflightTracker{records: map[string]*InflightRecord{}}
}

// Start registers one request right after it obtained a capacity lease. The
// returned handle feeds streaming progress; Finish removes it from the
// dashboard. Input tokens start as the pre-dispatch estimate and are replaced
// once upstream usage is observed.
func (tracker *InflightTracker) Start(keyID, routeID string, priority int, inputEstimate int64, now time.Time) *InflightRecord {
	if tracker == nil {
		return nil
	}
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	tracker.next++
	record := &InflightRecord{
		tracker: tracker, id: "r" + strconv.FormatUint(tracker.next, 16),
		keyID:       keyID,
		routeID:     routeID,
		priority:    priority,
		startedAt:   now,
		inputTokens: inputEstimate,
	}
	tracker.records[record.id] = record
	return record
}

// Finish removes a completed, failed or canceled request from the tracker.
func (tracker *InflightTracker) Finish(id string) {
	if tracker == nil || id == "" {
		return
	}
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	delete(tracker.records, id)
}

// observeProgress 把一次流式转发进度喂给在途记录。track 允许为空切片或
// 含 nil（测试直接调用转发函数时不携带记录），此时为空操作。
func observeProgress(track []*InflightRecord, observation responseObservation, at time.Time) {
	if len(track) == 0 || track[0] == nil || at.IsZero() {
		return
	}
	track[0].Observe(observation.OutputTokens, observation.InputTokens, observation.UsageObserved, at)
}

// ID returns the stable dashboard identifier of the record.
func (record *InflightRecord) ID() string {
	if record == nil {
		return ""
	}
	return record.id
}

// ObserveTarget updates the backend of the current attempt after a retry.
func (record *InflightRecord) ObserveTarget(backendID string) {
	if record == nil || backendID == "" {
		return
	}
	record.mu.Lock()
	record.backendID = backendID
	record.mu.Unlock()
}

// Observe records one streaming progress point. outputTokens is the
// cumulative output token count so far (not a delta), mirroring how the
// completion observation accumulates. inputObserved marks that upstream usage
// already revealed the real input token count. The first call fixes the
// first-token timestamp with the same delivery-time口径 the final TTFT
// observation uses.
func (record *InflightRecord) Observe(outputTokens, inputTokens int64, inputObserved bool, at time.Time) {
	record.observe(outputTokens, inputTokens, inputObserved, at, true)
}

// Usage-only frames can precede the first token or follow the last content.
func (record *InflightRecord) observeUsage(output, input int64, at time.Time) {
	record.observe(output, input, true, at, false)
}

func (record *InflightRecord) observe(outputTokens, inputTokens int64, inputObserved bool, at time.Time, content bool) {
	if record == nil || at.IsZero() {
		return
	}
	stamp := at.UnixNano()
	record.mu.Lock()
	defer record.mu.Unlock()
	if outputTokens > record.outputTokens {
		record.tracker.addOutput(OutputResource{record.routeID, record.backendID}, outputTokens-record.outputTokens, at)
		record.outputTokens = outputTokens
		if record.observeProgress != nil {
			record.observeProgress(outputTokens)
		}
	}
	if inputObserved {
		record.inputTokens = inputTokens
		record.inputObserved = true
	}
	if !content {
		return
	}
	if record.firstTokenAt == 0 {
		record.firstTokenAt = stamp
	}
	record.lastTokenAt = stamp
}

// InflightSnapshot is a consistent copy of one in-flight request.
type InflightSnapshot struct {
	ID            string
	KeyID         string
	RouteID       string
	BackendID     string
	Priority      int
	StartedAt     time.Time
	InputTokens   int64
	InputObserved bool
	OutputTokens  int64
	FirstTokenAt  time.Time // zero 表示首 Token 尚未到达
	OutputTPS     float64   // 0 表示不可得（尚无输出或窗口为空）
}

// Snapshot returns every tracked request sorted by start time.
func (tracker *InflightTracker) Snapshot() []InflightSnapshot {
	return tracker.SnapshotAt(time.Now())
}

func (tracker *InflightTracker) SnapshotAt(now time.Time) []InflightSnapshot {
	if tracker == nil {
		return []InflightSnapshot{}
	}
	tracker.mu.Lock()
	list := make([]*InflightRecord, 0, len(tracker.records))
	for _, record := range tracker.records {
		list = append(list, record)
	}
	tracker.mu.Unlock()
	out := make([]InflightSnapshot, 0, len(list))
	for _, record := range list {
		record.mu.Lock()
		snapshot := InflightSnapshot{
			ID: record.id, KeyID: record.keyID, RouteID: record.routeID,
			BackendID: record.backendID, Priority: record.priority,
			StartedAt: record.startedAt, InputTokens: record.inputTokens,
			InputObserved: record.inputObserved, OutputTokens: record.outputTokens,
		}
		if record.firstTokenAt != 0 {
			snapshot.FirstTokenAt = time.Unix(0, record.firstTokenAt)
		}
		if record.outputTokens > 0 && record.firstTokenAt != 0 && record.lastTokenAt > record.firstTokenAt {
			window := time.Duration(max(now.UnixNano(), record.lastTokenAt) - record.firstTokenAt)
			snapshot.OutputTPS = float64(record.outputTokens) / window.Seconds()
		}
		record.mu.Unlock()
		out = append(out, snapshot)
	}
	sort.Slice(out, func(left, right int) bool {
		if !out[left].StartedAt.Equal(out[right].StartedAt) {
			return out[left].StartedAt.Before(out[right].StartedAt)
		}
		return out[left].ID < out[right].ID
	})
	return out
}

// Retain deltas independently of active requests. A complete short stream may
// start and finish between two monitor ticks. No request or key identifiers.
type OutputResource struct{ RouteID, BackendID string }
type outputBucket struct {
	tick   int64
	tokens map[OutputResource]int64
}

const outputResolution = 100 * time.Millisecond

func (tracker *InflightTracker) addOutput(resource OutputResource, delta int64, at time.Time) {
	if tracker == nil || delta <= 0 {
		return
	}
	tick := at.UnixNano() / int64(outputResolution)
	tracker.outputMu.Lock()
	defer tracker.outputMu.Unlock()
	bucket := &tracker.output[uint64(tick)%uint64(len(tracker.output))]
	if bucket.tokens == nil || bucket.tick < tick {
		*bucket = outputBucket{tick, make(map[OutputResource]int64)}
	}
	if bucket.tick == tick {
		bucket.tokens[resource] += delta
	}
}

// OutputRates returns observed output tokens/s over the trailing ten seconds.
func (tracker *InflightTracker) OutputRates(now time.Time) map[OutputResource]float64 {
	if tracker == nil {
		return nil
	}
	tick := now.UnixNano() / int64(outputResolution)
	rates := make(map[OutputResource]float64)
	seconds := (time.Duration(len(tracker.output)) * outputResolution).Seconds()
	tracker.outputMu.Lock()
	defer tracker.outputMu.Unlock()
	for _, bucket := range tracker.output {
		if bucket.tick <= tick-int64(len(tracker.output)) || bucket.tick > tick {
			continue
		}
		for key, tokens := range bucket.tokens {
			rates[key] += float64(tokens) / seconds
		}
	}
	return rates
}

// FailoverStatus is an owner-only projection without request or session identifiers.
type FailoverStatus struct {
	RouteID string `json:"route_id"`
	From    string `json:"from"`
	To      string `json:"to"`
	State   string `json:"state"`
	At      int64  `json:"at"`
}

func (tracker *InflightTracker) startFailover(route, from string, now time.Time) *FailoverStatus {
	if tracker == nil {
		return nil
	}
	event := &FailoverStatus{RouteID: route, From: from, State: "waiting", At: now.UnixMilli()}
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	if len(tracker.failovers) == 32 {
		copy(tracker.failovers, tracker.failovers[1:])
		tracker.failovers = tracker.failovers[:31]
	}
	tracker.failovers = append(tracker.failovers, event)
	return event
}

func (tracker *InflightTracker) updateFailover(event *FailoverStatus, to, state string, now time.Time) {
	if event == nil {
		return
	}
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	if to != "" {
		event.To = to
	}
	event.State, event.At = state, now.UnixMilli()
}

func (tracker *InflightTracker) Failovers(now time.Time) []FailoverStatus {
	out := []FailoverStatus{}
	if tracker == nil {
		return out
	}
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	for i := len(tracker.failovers) - 1; i >= 0; i-- {
		event := tracker.failovers[i]
		if event.State == "waiting" || event.State == "switching" || event.At > now.Add(-time.Minute).UnixMilli() {
			out = append(out, *event)
		}
	}
	return out
}
