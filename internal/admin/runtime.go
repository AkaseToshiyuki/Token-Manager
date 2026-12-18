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
	Position         int    `json:"position"`
	Reason           string `json:"reason"`
	EstimatedStartAt *int64 `json:"estimated_start_at"`
	RequestID        string `json:"request_id"`
	APIKeyID         string `json:"api_key_id"`
	APIKeyName       string `json:"api_key_name"`
	LogicalModelID   string `json:"logical_model_id"`
	RouteName        string `json:"route_name"`
	Priority         int    `json:"priority"`
	WaitedMS         int64  `json:"waited_ms"`
	CanMoveUp        bool   `json:"can_move_up"`
	CanMoveDown      bool   `json:"can_move_down"`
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
	targets := handler.runtimePressure.Snapshot()
	requests := handler.options.Inflight.SnapshotAt(now)
	waiters := handler.runtimePressure.Waiters()
	var keyNames, routeNames map[string]string
	var err error
	if handler.apiKeys != nil {
		ids := make([]string, 0, len(requests)+len(waiters))
		for _, r := range requests {
			ids = append(ids, r.KeyID)
		}
		for _, w := range waiters {
			ids = append(ids, w.APIKeyID)
		}
		keyNames, err = handler.apiKeys.ActiveKeyNames(ctx, ids)
		if err != nil {
			return runtimeInflightResponse{}, err
		}
	}

	routes := make(map[string]*runtimeRouteInflight)
	for i, target := range targets {
		id := target.Candidate.LogicalModelID
		route := routes[id]
		if route == nil {
			route = &runtimeRouteInflight{
				LogicalModelID: id,
				Requests:       []runtimeInflightRequest{},
			}
			routes[id] = route
		}
		// Snapshot sorts by route, physical target and ascending revisions.
		// Draining leases still occupy slots, but do not add capacity.
		route.SlotsUsed += target.Inflight
		if i+1 < len(targets) {
			next := targets[i+1].Candidate
			if next.LogicalModelID == id && next.TargetID == target.Candidate.TargetID {
				continue
			}
		}
		route.SlotsTotal += target.Candidate.MaxConcurrency
	}
	if handler.catalog != nil {
		ids := make([]string, 0, len(routes)+len(waiters))
		for id := range routes {
			ids = append(ids, id)
		}
		for _, w := range waiters {
			ids = append(ids, w.LogicalModelID)
		}
		routeNames, err = handler.catalog.LogicalModelNames(ctx, ids)
		if err != nil {
			return runtimeInflightResponse{}, err
		}
	}

	for _, request := range requests {
		if route := routes[request.RouteID]; route != nil {
			route.Requests = append(route.Requests, runtimeRequestRow(request, keyNames, now))
		}
	}
	response := runtimeInflightResponse{
		GeneratedAt: now.UTC().UnixMilli(),
		Routes:      make([]runtimeRouteInflight, 0, len(routes)),
		Queue:       runtimeQueue{Items: []runtimeQueueItem{}},
	}
	for _, route := range routes {
		if route.SlotsTotal != 0 || route.SlotsUsed != 0 {
			route.RouteName = routeNames[route.LogicalModelID]
			response.Routes = append(response.Routes, *route)
		}
	}
	sort.Slice(response.Routes, func(left, right int) bool {
		return response.Routes[left].LogicalModelID < response.Routes[right].LogicalModelID
	})

	for _, waiting := range waiters {
		response.Queue.Items = append(response.Queue.Items, runtimeQueueItem{
			Position: waiting.Status.Position, Reason: waiting.Status.Reason, EstimatedStartAt: waiting.Status.EstimatedStartAt,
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
