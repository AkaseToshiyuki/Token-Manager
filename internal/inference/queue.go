package inference

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
	"github.com/AkaseToshiyuki/TokenManager/internal/metering"
	"github.com/AkaseToshiyuki/TokenManager/internal/scheduler"
)

func (s *Service) ServeQueue(w http.ResponseWriter, p apikey.Principal, protocol string) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"items": s.broker.QueueFor(p.APIKeyID, protocol)})
}

// Comments never become assistant messages, usage frames or first tokens.
type queueWriter struct {
	http.ResponseWriter
	committed bool
}

func (q *queueWriter) Unwrap() http.ResponseWriter { return q.ResponseWriter }
func (q *queueWriter) WriteHeader(status int) {
	if !q.committed {
		q.ResponseWriter.WriteHeader(status)
	}
}
func (q *queueWriter) admission(r *http.Request, stream bool, protocol metering.Protocol, limit int, policy scheduler.QueuePolicy) scheduler.Admission {
	a := scheduler.Admission{Limit: limit, Protocol: string(protocol)}
	if !stream {
		return a
	}
	detailed := r.Header.Get("X-TokenManager-Queue") == "status"
	a.Immediate = detailed
	seconds := policy.HeartbeatSeconds
	if detailed {
		seconds = min(seconds, policy.UpdateSeconds)
	}
	a.Interval = time.Duration(seconds) * time.Second
	a.Notify = func(s scheduler.QueueStatus) error {
		if !q.committed {
			q.Header().Set("Content-Type", "text/event-stream")
			q.Header().Set("Cache-Control", "no-store")
			q.Header().Set("X-Accel-Buffering", "no")
			q.WriteHeader(http.StatusOK)
			q.committed = true
		}
		frame := ": keep-alive\n\n"
		if detailed {
			data, _ := json.Marshal(s)
			frame = ": tm_queue " + string(data) + "\n\n"
		}
		w := clientResponseWriter{q}
		if _, err := w.Write([]byte(frame)); err != nil {
			return err
		}
		return w.FlushError()
	}
	return a
}

// After a heartbeat we cannot send an HTTP error or append a JSON document.
// Terminate in the selected streaming protocol without a success marker.
func (q *queueWriter) fail(endpoint metering.Endpoint, code, message string) {
	problem := map[string]any{"type": "server_error", "message": message, "code": code}
	frame := map[string]any{"error": problem}
	event := ""
	switch endpoint {
	case metering.EndpointMessages:
		event = "event: error\n"
		problem["type"] = "api_error"
		frame["type"] = "error"
	case metering.EndpointResponses:
		event = "event: error\n"
		frame = map[string]any{"type": "error", "code": code, "message": message, "param": nil, "sequence_number": 0}
	}
	if code == "request_too_large" || code == "image_limit_exceeded" {
		problem["type"] = "invalid_request_error"
	}
	data, _ := json.Marshal(frame)
	_, _ = fmt.Fprintf(q, "%sdata: %s\n\n", event, data)
	_ = http.NewResponseController(q).Flush()
}
