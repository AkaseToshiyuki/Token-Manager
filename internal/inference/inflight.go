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
	mu      sync.Mutex
	next    uint64
	records map[string]*InflightRecord
}

// InflightRecord 是单个在途请求的可变进度快照。计数字段由各协议的流式
// 转发路径在收到内容时推进，读取方通过 Snapshot 拿到一致的拷贝。
type InflightRecord struct {
	id        string
	keyID     string
	routeID   string
	priority  int
	startedAt time.Time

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
		id:          "r" + strconv.FormatUint(tracker.next, 16),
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
	if record == nil || at.IsZero() {
		return
	}
	stamp := at.UnixNano()
	record.mu.Lock()
	defer record.mu.Unlock()
	if outputTokens > record.outputTokens {
		record.outputTokens = outputTokens
	}
	if inputObserved {
		record.inputTokens = inputTokens
		record.inputObserved = true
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
			window := time.Duration(record.lastTokenAt - record.firstTokenAt)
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
