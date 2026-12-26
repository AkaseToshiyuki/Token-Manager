package catalog

import (
	"context"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/alerts"
	"github.com/AkaseToshiyuki/TokenManager/internal/health"
)

func TestThresholdCountsOnlyCompletedObservations(t *testing.T) {
	for _, kind := range []string{"recovery", "overload", "default_after_threshold"} {
		t.Run(kind, func(t *testing.T) {
			r, db, clock, _ := newTestRepository(t)
			ctx := context.Background()
			b := createTestBackend(t, r, "alert-observations", "http://localhost:8402", NoCredential())
			a, err := alerts.NewRepository(db.DB())
			if err != nil {
				t.Fatal(err)
			}
			exec := func(q string) {
				if _, err := db.DB().Exec(q); err != nil {
					t.Fatal(err)
				}
			}
			exec("INSERT INTO alert_threshold_rules VALUES (2,1,3,2,0,0)")
			check := func(want int) {
				t.Helper()
				if _, err := a.ReconcileHealthEvents(ctx, 200); err != nil {
					t.Fatal(err)
				}
				incidents, err := a.ListIncidents(ctx)
				if err != nil {
					t.Fatal(err)
				}
				n := 0
				for _, i := range incidents {
					if i.Status == alerts.StatusOpen {
						n++
					}
				}
				if n != want {
					t.Errorf("open incidents = %d, expected %d", n, want)
				}
			}
			probe := func(observation HealthProbeObservation, complete bool) ProbeAttempt {
				clock.Advance(time.Second)
				attempt, err := r.BeginHealthProbe(ctx, b.ID, b.Revision, health.DefaultPolicy())
				if err != nil {
					t.Fatal(err)
				}
				if complete {
					if _, err = r.CompleteHealthProbe(ctx, attempt, observation); err != nil {
						t.Fatal(err)
					}
				}
				return attempt
			}
			if kind == "overload" {
				for i := 1; i <= 3; i++ {
					clock.Advance(time.Second)
					if err := r.RecordDispatchFailure(ctx, b.ID, b.Revision, ReasonOverloaded); err != nil {
						t.Fatal(err)
					}
					if i < 3 {
						check(0)
					}
				}
				check(1)
				return
			}
			if kind == "default_after_threshold" {
				exec("INSERT INTO alert_threshold_rules VALUES (3,1,5,2,0,0)")
			}
			for range 3 {
				probe(HealthProbeObservation{Signal: ProbeHardFailure, ReasonCode: ReasonTimeout, LatencyMillis: 2}, true)
			}
			if kind == "default_after_threshold" {
				check(0)
				exec("INSERT INTO alert_threshold_rules VALUES (4,0,5,2,0,0)")
				clock.Advance(time.Minute)
				probe(HealthProbeObservation{Signal: ProbeHardFailure, ReasonCode: ReasonTimeout, LatencyMillis: 2}, true)
				check(1)
				return
			}
			check(1)
			clock.Advance(time.Minute)
			probe(HealthProbeObservation{Signal: ProbeSuccess, ReasonCode: ReasonProbeOK, LatencyMillis: 2}, true)
			check(1)
			second := probe(HealthProbeObservation{}, false)
			check(1)
			if _, err := r.CompleteHealthProbe(ctx, second, HealthProbeObservation{Signal: ProbeSuccess, ReasonCode: ReasonProbeOK, LatencyMillis: 2}); err != nil {
				t.Fatal(err)
			}
			check(0)
		})
	}
}
