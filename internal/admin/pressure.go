package admin

import (
	"math"
	"net/http"
	"time"
)

type pressureQueueResponse struct {
	Waiting            int     `json:"waiting"`
	EstimatedWorkMilli int64   `json:"estimated_work_milli"`
	ByPriority         [11]int `json:"by_priority"`
}

type pressureTargetResponse struct {
	LogicalModelID       string `json:"logical_model_id"`
	LogicalModelRevision int64  `json:"logical_model_revision"`
	PhysicalModelID      string `json:"physical_model_id"`
	BackendID            string `json:"backend_id"`
	BackendRevision      int64  `json:"backend_revision"`
	Weight               int    `json:"weight"`
	MaxConcurrency       int    `json:"max_concurrency"`
	Inflight             int    `json:"inflight"`
	InflightWorkMilli    int64  `json:"inflight_work_milli"`
	Samples              int64  `json:"samples"`
	EWMATTFTMicroseconds int64  `json:"ewma_ttft_us"`
	EWMAOutputTPSMilli   int64  `json:"ewma_output_tps_milli"`
	ErrorPenaltyUS       int64  `json:"error_penalty_us"`
}

func (handler *handler) registerPressureRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/v1/runtime/pressure", handler.getRuntimePressure)
	registerBackendMethodFallbacks(mux, "/api/admin/v1/runtime/pressure", "GET", http.MethodGet)
}

func (handler *handler) getRuntimePressure(response http.ResponseWriter, request *http.Request) {
	if _, _, err := handler.authenticateRequest(request); err != nil {
		handler.writeAuthError(response, err)
		return
	}
	if len(request.URL.Query()) != 0 {
		writeError(response, http.StatusBadRequest, "validation_failed", "请求参数不符合压力快照契约")
		return
	}
	queue := handler.runtimePressure.QueueSnapshot()
	targets := handler.runtimePressure.Snapshot()
	items := make([]pressureTargetResponse, len(targets))
	for index, target := range targets {
		candidate := target.Candidate
		items[index] = pressureTargetResponse{
			LogicalModelID: candidate.LogicalModelID, LogicalModelRevision: candidate.LogicalModelRevision,
			PhysicalModelID: candidate.TargetID, BackendID: candidate.BackendID,
			BackendRevision: candidate.BackendRevision, Weight: candidate.Weight,
			MaxConcurrency: candidate.MaxConcurrency, Inflight: target.Inflight,
			InflightWorkMilli: boundedMilli(target.InflightWork), Samples: boundedSafeInteger(target.Samples),
			EWMATTFTMicroseconds: target.EWMATTFT.Microseconds(),
			EWMAOutputTPSMilli:   boundedMilli(target.EWMAOutputTPS),
			ErrorPenaltyUS:       target.ErrorPenalty.Microseconds(),
		}
	}
	writeJSON(response, http.StatusOK, map[string]any{
		"generated_at": time.Now().UTC().UnixMilli(),
		"queue": pressureQueueResponse{
			Waiting: queue.Waiting, EstimatedWorkMilli: boundedMilli(queue.EstimatedWork),
			ByPriority: queue.ByPriority,
		},
		"targets": items,
	})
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
