package admin

// runtime.go 提供运行总览「在途与排队」卡片的数据与操作端点：
//   - GET/POST /api/admin/v1/runtime/inflight：一次返回在途请求（按逻辑
//     路由分组的槽位占用）与等待队列（含可重排标志）。
//   - POST /api/admin/v1/runtime/queue/reorder：同一优先级层内相邻交换。
//
// 字段口径：在途行的输入 Token 在 usage 观测前是派发前估算值
// （input_observed=false），输出 Token 为流式累计读数；首 Token 延迟与
// 输出速度按交付时刻口径实时推进，与完成时的 TTFT/TPS 观测一致。

import (
	"context"
	"errors"
	"math"
	"net/http"
	"sort"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/inference"
	"github.com/AkaseToshiyuki/TokenManager/internal/scheduler"
)

type runtimeInflightRequest struct {
	RequestID      string `json:"request_id"`
	APIKeyID       string `json:"api_key_id"`
	APIKeyName     string `json:"api_key_name"`
	BackendID      string `json:"backend_id"`
	StartedAt      int64  `json:"started_at"`
	ElapsedMS      int64  `json:"elapsed_ms"`
	Priority       int    `json:"priority"`
	InputTokens    int64  `json:"input_tokens"`
	InputObserved  bool   `json:"input_observed"`
	OutputTokens   int64  `json:"output_tokens"`
	FirstTokenMS   *int64 `json:"first_token_ms"`
	OutputTPSMilli *int64 `json:"output_tps_milli"`
}

type runtimeRouteInflight struct {
	LogicalModelID string                   `json:"logical_model_id"`
	RouteName      string                   `json:"route_name"`
	SlotsTotal     int                      `json:"slots_total"`
	SlotsUsed      int                      `json:"slots_used"`
	Requests       []runtimeInflightRequest `json:"requests"`
}

type runtimeQueueItem struct {
	RequestID      string `json:"request_id"`
	APIKeyID       string `json:"api_key_id"`
	APIKeyName     string `json:"api_key_name"`
	LogicalModelID string `json:"logical_model_id"`
	RouteName      string `json:"route_name"`
	Priority       int    `json:"priority"`
	WaitedMS       int64  `json:"waited_ms"`
	CanMoveUp      bool   `json:"can_move_up"`
	CanMoveDown    bool   `json:"can_move_down"`
}

type runtimeQueue struct {
	Items []runtimeQueueItem `json:"items"`
}

type runtimeInflightResponse struct {
	GeneratedAt int64                  `json:"generated_at"`
	Routes      []runtimeRouteInflight `json:"routes"`
	Queue       runtimeQueue           `json:"queue"`
}

func (handler *handler) registerRuntimeRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/v1/runtime/inflight", handler.getRuntimeInflight)
	mux.HandleFunc("POST /api/admin/v1/runtime/inflight", handler.getRuntimeInflight)
	mux.HandleFunc("POST /api/admin/v1/runtime/queue/reorder", handler.postRuntimeQueueReorder)
	registerBackendMethodFallbacks(mux, "/api/admin/v1/runtime/inflight", "GET", http.MethodGet, http.MethodPost)
	registerBackendMethodFallbacks(mux, "/api/admin/v1/runtime/queue/reorder", "POST", http.MethodPost)
}

func (handler *handler) getRuntimeInflight(response http.ResponseWriter, request *http.Request) {
	if _, err := handler.authorizeOwnerRead(request); err != nil {
		handler.writeAPIKeyAuthError(response, err)
		return
	}
	if len(request.URL.Query()) != 0 {
		writeError(response, http.StatusBadRequest, "validation_failed", "请求参数不符合在途快照契约")
		return
	}
	snapshot, err := handler.runtimeSnapshot(request.Context(), time.Now())
	if err != nil {
		writeError(response, http.StatusInternalServerError, "internal_error", "无法读取在途与排队状态")
		return
	}
	writeJSON(response, http.StatusOK, snapshot)
}

// runtimeSnapshot joins the live scheduler queue, the in-flight tracker and
// the catalog/key names into one dashboard payload.
func (handler *handler) runtimeSnapshot(ctx context.Context, now time.Time) (runtimeInflightResponse, error) {
	keyNames, err := handler.apiKeyNames(ctx)
	if err != nil {
		return runtimeInflightResponse{}, err
	}
	routeNames, err := handler.routeNames(ctx)
	if err != nil {
		return runtimeInflightResponse{}, err
	}

	type routeSlots struct {
		total, used int
	}
	slots := map[string]*routeSlots{}
	for _, target := range handler.runtimePressure.Snapshot() {
		route := slots[target.Candidate.LogicalModelID]
		if route == nil {
			route = &routeSlots{}
			slots[target.Candidate.LogicalModelID] = route
		}
		route.total += target.Candidate.MaxConcurrency
		route.used += target.Inflight
	}

	generated := now.UTC().UnixMilli()
	response := runtimeInflightResponse{
		GeneratedAt: generated,
		Routes:      []runtimeRouteInflight{},
		Queue:       runtimeQueue{Items: []runtimeQueueItem{}},
	}
	// 槽位占用以调度器为准（持有租约即在途）；在途记录只提供行数据，
	// 不重复计入占用，避免与 broker 计数双算。
	requests := handler.options.Inflight.Snapshot()
	for _, snapshot := range requests {
		if _, ok := slots[snapshot.RouteID]; !ok {
			slots[snapshot.RouteID] = &routeSlots{}
		}
	}
	for routeID, slot := range slots {
		if slot.total == 0 && slot.used == 0 {
			continue
		}
		entry := runtimeRouteInflight{
			LogicalModelID: routeID, RouteName: routeNames[routeID],
			SlotsTotal: slot.total, SlotsUsed: slot.used,
			Requests: []runtimeInflightRequest{},
		}
		for _, snapshot := range requests {
			if snapshot.RouteID != routeID {
				continue
			}
			entry.Requests = append(entry.Requests, runtimeRequestRow(snapshot, keyNames, now))
		}
		response.Routes = append(response.Routes, entry)
	}
	sort.Slice(response.Routes, func(left, right int) bool {
		return response.Routes[left].LogicalModelID < response.Routes[right].LogicalModelID
	})

	for _, waiting := range handler.runtimePressure.Waiters() {
		response.Queue.Items = append(response.Queue.Items, runtimeQueueItem{
			RequestID:      waiting.ID,
			APIKeyID:       waiting.APIKeyID,
			APIKeyName:     keyNames[waiting.APIKeyID],
			LogicalModelID: waiting.LogicalModelID,
			RouteName:      routeNames[waiting.LogicalModelID],
			Priority:       waiting.Priority,
			WaitedMS:       waiting.Waited.Milliseconds(),
			CanMoveUp:      waiting.CanMoveUp,
			CanMoveDown:    waiting.CanMoveDown,
		})
	}
	return response, nil
}

func runtimeRequestRow(snapshot inference.InflightSnapshot, keyNames map[string]string, now time.Time) runtimeInflightRequest {
	row := runtimeInflightRequest{
		RequestID:     snapshot.ID,
		APIKeyID:      snapshot.KeyID,
		APIKeyName:    keyNames[snapshot.KeyID],
		BackendID:     snapshot.BackendID,
		StartedAt:     snapshot.StartedAt.UnixMilli(),
		ElapsedMS:     now.Sub(snapshot.StartedAt).Milliseconds(),
		Priority:      snapshot.Priority,
		InputTokens:   snapshot.InputTokens,
		InputObserved: snapshot.InputObserved,
		OutputTokens:  snapshot.OutputTokens,
	}
	if !snapshot.FirstTokenAt.IsZero() {
		// 首 Token 延迟 = 首帧交付时刻 − 请求开始时刻，与完成时 TTFT
		// 观测同口径；绝对时间戳绝不出接口（曾误发 epoch ms 被当时长渲染）。
		first := snapshot.FirstTokenAt.Sub(snapshot.StartedAt).Milliseconds()
		if first < 0 {
			first = 0
		}
		row.FirstTokenMS = &first
	}
	if snapshot.OutputTPS > 0 {
		tps := boundedMilli(snapshot.OutputTPS)
		row.OutputTPSMilli = &tps
	}
	return row
}

func (handler *handler) postRuntimeQueueReorder(response http.ResponseWriter, request *http.Request) {
	user, _, err := handler.authorizeMutation(request)
	if err != nil {
		handler.writeAuthError(response, err)
		return
	}
	var body struct {
		RequestID string `json:"request_id"`
		Direction string `json:"direction"`
	}
	if !handler.decodeJSON(response, request, &body) {
		return
	}
	if body.RequestID == "" || len(body.RequestID) > 128 ||
		body.Direction != "up" && body.Direction != "down" {
		writeError(response, http.StatusBadRequest, "validation_failed", "请求参数不符合队列重排契约")
		return
	}
	meta := requestMeta(request)
	details := map[string]any{"request_id": body.RequestID, "direction": body.Direction}
	reorderErr := handler.runtimePressure.ReorderWaiter(body.RequestID, body.Direction == "up")
	if handler.auth != nil {
		outcome, resourceID := "success", body.RequestID
		if reorderErr != nil {
			outcome = "denied"
		}
		if auditErr := handler.auth.RecordEvent(context.WithoutCancel(request.Context()), user.ID, "runtime.queue_reorder", outcome, "runtime_queue", resourceID, meta, details); auditErr != nil && reorderErr == nil {
			writeError(response, http.StatusInternalServerError, "audit_write_failed", "队列已重排但审计写入失败，请刷新后重试")
			return
		}
	}
	if reorderErr != nil {
		switch {
		case errors.Is(reorderErr, scheduler.ErrUnknownWaiter):
			writeError(response, http.StatusNotFound, "queue_request_not_found", "排队请求不存在或已开始执行")
		case errors.Is(reorderErr, scheduler.ErrNotSwappable):
			writeError(response, http.StatusConflict, "queue_reorder_conflict", "不能跨越优先级层或队列边界重排")
		default:
			writeError(response, http.StatusInternalServerError, "internal_error", "队列重排失败")
		}
		return
	}
	snapshot, err := handler.runtimeSnapshot(request.Context(), time.Now())
	if err != nil {
		writeError(response, http.StatusInternalServerError, "internal_error", "队列已重排但读取等待列表失败")
		return
	}
	writeJSON(response, http.StatusOK, map[string]any{
		"generated_at": snapshot.GeneratedAt,
		"queue":        snapshot.Queue,
	})
}

func (handler *handler) apiKeyNames(ctx context.Context) (map[string]string, error) {
	names := map[string]string{}
	if handler.apiKeys == nil {
		return names, nil
	}
	keys, err := handler.apiKeys.List(ctx)
	if err != nil {
		return nil, err
	}
	for _, key := range keys {
		names[key.ID] = key.Name
	}
	return names, nil
}

func (handler *handler) routeNames(ctx context.Context) (map[string]string, error) {
	names := map[string]string{}
	if handler.catalog == nil {
		return names, nil
	}
	models, err := handler.catalog.ListLogicalModels(ctx)
	if err != nil {
		return nil, err
	}
	for _, model := range models {
		names[model.ID] = model.Name
	}
	return names, nil
}

func boundedSafeInteger(value uint64) int64 {
	const maximumJSONSafeInteger = uint64(9_007_199_254_740_991)
	if value > maximumJSONSafeInteger {
		return int64(maximumJSONSafeInteger)
	}
	return int64(value)
}

func boundedMilli(value float64) int64 {
	if math.IsNaN(value) || math.IsInf(value, 0) || value <= 0 {
		return 0
	}
	maximum := float64(math.MaxInt64) / 1000
	if value >= maximum {
		return math.MaxInt64
	}
	return int64(math.Round(value * 1000))
}
