package admin

import (
	"net/http"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	"github.com/AkaseToshiyuki/TokenManager/internal/scheduler"
)

type resourcePerformance struct {
	catalog.PerformanceResource
	Inflight  int      `json:"inflight"`
	TTFT      *float64 `json:"ttft_ms"`
	OutputTPS *float64 `json:"output_tps"`
}
type observedLoad struct {
	inflight                               int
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
func (h *handler) performance(w http.ResponseWriter, r *http.Request) {
	if _, err := h.authorizeOwnerRead(r); err != nil {
		h.writeAPIKeyAuthError(w, err)
		return
	}
	if r.URL.RawQuery != "" {
		writeError(w, http.StatusBadRequest, "validation_failed", "不支持该查询参数")
		return
	}
	now := time.Now().UTC()
	resources, err := h.catalog.PerformanceResources(r.Context(), now)
	if err != nil {
		writeError(w, 500, "internal_error", "无法读取性能监测")
		return
	}
	type identity struct{ kind, id string }
	values := make(map[identity]observedLoad, len(resources))
	inflight := 0
	for _, t := range h.runtimePressure.Snapshot() {
		inflight += t.Inflight
		for _, k := range []identity{{"route", t.Candidate.LogicalModelID}, {"backend", t.Candidate.BackendID}} {
			v := values[k]
			v.add(t)
			values[k] = v
		}
	}
	result := make([]resourcePerformance, 0, len(resources))
	for _, res := range resources {
		v := values[identity{res.Kind, res.ID}]
		result = append(result, resourcePerformance{res, v.inflight, measuredAverage(v.ttftSum, v.ttftWeight), measuredAverage(v.tpsSum, v.tpsWeight)})
	}
	writeJSON(w, 200, map[string]any{"generated_at": now.UnixMilli(), "waiting": h.runtimePressure.QueueSnapshot().Waiting, "inflight": inflight, "resources": result})
}
