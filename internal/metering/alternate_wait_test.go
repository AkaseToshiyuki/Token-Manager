package metering

import (
	"errors"
	"testing"
	"time"
)

func TestAlternateWaitPreservesPrimaryFailure(t *testing.T) {
	f := newMeteringFixture(t)
	req, first := beginPricedAttempt(t, f, *f.clock)
	upstream := 503
	prev := RetryAttempt{ID: first.ID, ErrorCode: "upstream_error", UpstreamStatus: &upstream, CompletedAt: f.clock.Add(time.Second)}
	final := FinalizeInput{RequestID: req.ID, AttemptID: first.ID, Previous: &prev, Status: StatusFailed, HTTPStatus: 504, ErrorCode: "queue_timeout", CompletedAt: f.clock.Add(time.Minute), TimingAccuracy: TimingUnknown}
	for range 2 {
		if err := f.repository.Finalize(t.Context(), final); err != nil {
			t.Fatal(err)
		}
	}
	var reqCode, attemptCode, attemptStatus string
	var reqEnd, attemptEnd int64
	var attempts, status int
	if err := f.database.DB().QueryRow(`SELECT lr.error_code,lr.completed_at,lr.attempt_count,ba.status,ba.error_code,ba.completed_at,ba.upstream_status
 FROM logical_requests lr JOIN backend_attempts ba ON lr.id=ba.request_id WHERE lr.id=?`, req.ID).Scan(&reqCode, &reqEnd, &attempts, &attemptStatus, &attemptCode, &attemptEnd, &status); err != nil {
		t.Fatal(err)
	}
	if reqCode != "queue_timeout" || reqEnd != final.CompletedAt.UnixMilli() || attempts != 1 || attemptStatus != "failed" || attemptCode != "upstream_error" || attemptEnd != prev.CompletedAt.UnixMilli() || status != 503 {
		t.Fatalf("request=%s/%d attempts=%d primary=%s/%s/%d/%d", reqCode, reqEnd, attempts, attemptStatus, attemptCode, attemptEnd, status)
	}
	prev.CompletedAt = prev.CompletedAt.Add(time.Second)
	if err := f.repository.Finalize(t.Context(), final); !errors.Is(err, ErrFinalizationConflict) {
		t.Fatalf("conflicting completion: %v", err)
	}
}
