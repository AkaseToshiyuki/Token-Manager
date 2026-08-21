package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/auth"
	"github.com/AkaseToshiyuki/TokenManager/internal/scheduler"
	"github.com/AkaseToshiyuki/TokenManager/internal/store"
)

func TestRuntimePressureAPIProjectsLiveSchedulerState(t *testing.T) {
	directory := t.TempDir()
	database, err := store.Open(context.Background(), filepath.Join(directory, "tokenmanager.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	tokenPath := filepath.Join(directory, "setup-token")
	authService, err := auth.New(context.Background(), database.DB(), auth.Config{
		SetupTokenPath: tokenPath, SessionAbsoluteTTL: time.Hour,
		SessionIdleTTL: 15 * time.Minute, LoginMaxFails: 3, Lockout: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	token, err := os.ReadFile(tokenPath)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := authService.SetupOwner(context.Background(), auth.SetupInput{
		Token: strings.TrimSpace(string(token)), Username: "owner",
		DisplayName: "Owner", Password: "correct horse battery staple",
	}, auth.RequestMeta{})
	if err != nil {
		t.Fatal(err)
	}
	session := &http.Cookie{Name: SessionCookieName, Value: owner.Session.Token}

	broker := scheduler.NewBroker()
	candidate := scheduler.Candidate{
		LogicalModelID: "logical-pressure", LogicalModelRevision: 2,
		TargetID: "physical-pressure", BackendID: "backend-pressure", BackendRevision: 3,
		Weight: 100, MaxConcurrency: 1,
	}
	sample, err := broker.TryAcquire([]scheduler.Candidate{candidate}, 20)
	if err != nil {
		t.Fatal(err)
	}
	if err := sample.Complete(scheduler.Observation{
		Success: true, TimeToFirstToken: 20 * time.Millisecond,
		OutputTokens: 20, GenerationDuration: time.Second,
	}); err != nil {
		t.Fatal(err)
	}
	active, err := broker.TryAcquire([]scheduler.Candidate{candidate}, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer active.Release()
	waitContext, cancelWait := context.WithCancel(context.Background())
	defer cancelWait()
	waitDone := make(chan error, 1)
	go func() {
		lease, acquireErr := broker.Acquire(waitContext, []scheduler.Candidate{candidate}, 50, 3)
		if lease != nil {
			lease.Release()
		}
		waitDone <- acquireErr
	}()
	deadline := time.Now().Add(time.Second)
	for broker.QueueSnapshot().Waiting != 1 && time.Now().Before(deadline) {
		runtime.Gosched()
	}
	if broker.QueueSnapshot().Waiting != 1 {
		t.Fatal("request did not enter scheduler queue")
	}

	handler := NewHandler(authService, Options{MaxJSONBodyBytes: 64 << 10, RuntimePressure: broker})
	unauthorized := serve(t, handler, http.MethodGet, "/api/admin/v1/runtime/pressure", "", nil)
	assertErrorCode(t, unauthorized, http.StatusUnauthorized, "unauthorized")
	response := serve(t, handler, http.MethodGet, "/api/admin/v1/runtime/pressure", "", nil, session)
	if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("pressure response = %d headers=%v body=%s", response.Code, response.Header(), response.Body.String())
	}
	var payload struct {
		GeneratedAt int64                    `json:"generated_at"`
		Queue       pressureQueueResponse    `json:"queue"`
		Targets     []pressureTargetResponse `json:"targets"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.GeneratedAt <= 0 || payload.Queue.Waiting != 1 ||
		payload.Queue.EstimatedWorkMilli != 50_000 || payload.Queue.ByPriority[3] != 1 ||
		len(payload.Targets) != 1 {
		t.Fatalf("pressure payload = %+v", payload)
	}
	target := payload.Targets[0]
	if target.BackendID != candidate.BackendID || target.PhysicalModelID != candidate.TargetID ||
		target.Inflight != 1 || target.MaxConcurrency != 1 || target.InflightWorkMilli != 100_000 ||
		target.Samples != 1 || target.EWMATTFTMicroseconds != 20_000 ||
		target.EWMAOutputTPSMilli != 20_000 {
		t.Fatalf("pressure target = %+v", target)
	}
	for _, forbidden := range []string{"http://", "Bearer ", "prompt", "api_key"} {
		if strings.Contains(response.Body.String(), forbidden) {
			t.Fatalf("pressure response leaked %q", forbidden)
		}
	}
	invalid := serve(t, handler, http.MethodGet, "/api/admin/v1/runtime/pressure?extra=1", "", nil, session)
	assertErrorCode(t, invalid, http.StatusBadRequest, "validation_failed")
	wrongMethod := serve(t, handler, http.MethodPost, "/api/admin/v1/runtime/pressure", `{}`, map[string]string{"Content-Type": "application/json"}, session)
	assertErrorCode(t, wrongMethod, http.StatusMethodNotAllowed, "method_not_allowed")

	cancelWait()
	select {
	case acquireErr := <-waitDone:
		if acquireErr == nil {
			t.Fatal("canceled waiter unexpectedly acquired capacity")
		}
	case <-time.After(time.Second):
		t.Fatal("canceled waiter did not exit")
	}
}
