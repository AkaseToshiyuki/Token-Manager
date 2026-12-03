package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/metering"
	"github.com/AkaseToshiyuki/TokenManager/internal/server"
	"github.com/AkaseToshiyuki/TokenManager/internal/store"
)

func TestForcedShutdownWaitsForCanceledStreamUsageAndLedger(t *testing.T) {
	cfg := testConfig(t)
	a, err := New(context.Background(), cfg, discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	for _, query := range []string{
		`INSERT INTO admin_users(id, username, display_name, role, password_hash, active, password_changed_at, created_at, updated_at) VALUES ('owner-1','owner','Owner','owner','hash',1,1,1,1)`,
		`INSERT INTO backends(id,name,base_url,configured_provider,enabled,revision,created_at,updated_at) VALUES ('backend-1','Synthetic','http://127.0.0.1:1','auto',0,1,1,1)`,
		`INSERT INTO physical_models(id,backend_id,upstream_model_id,availability,first_seen_at,last_seen_at) VALUES ('physical-1','backend-1','synthetic','available',1,1)`,
		`INSERT INTO logical_models(id,name,enabled,revision,created_at,updated_at) VALUES ('logical-1','synthetic/chat',0,1,1,1)`,
		`INSERT INTO api_keys(id,name,public_id,priority,status,revision,created_at,updated_at) VALUES ('key-1','Synthetic','AbCdEfGhIjKlMnOp',3,'active',1,1,1)`,
		`INSERT INTO pricing_plans(id,name,currency,status,revision,created_at,updated_at) VALUES ('plan-1','Synthetic','CNY','active',1,1,1)`,
		`INSERT INTO pricing_versions(id,plan_id,version,allow_estimated,default_input_rate,default_output_rate,created_at) VALUES ('version-1','plan-1',1,0,1000000,1000000,1)`,
		`INSERT INTO price_assignments(id,api_key_id,pricing_version_id,valid_from,created_at) VALUES ('assignment-1','key-1','version-1',1,1)`,
	} {
		if _, err := a.store.DB().Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	entered, finalized := make(chan struct{}), make(chan error, 1)
	listener, err := server.New(server.Options{Name: "synthetic", Address: "127.0.0.1:0", Logger: discardLogger(), Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		request, err := a.metering.BeginRequest(r.Context(), metering.BeginRequestInput{APIKeyID: "key-1", APIKeyRevision: 1, Protocol: metering.ProtocolOpenAI, Endpoint: metering.EndpointChatCompletions, LogicalModelID: "logical-1", Priority: 3, AcceptedAt: time.Now()})
		if err != nil {
			finalized <- err
			close(entered)
			return
		}
		attempt, err := a.metering.BeginAttempt(r.Context(), metering.BeginAttemptInput{RequestID: request.ID, BackendID: "backend-1", BackendRevision: 1, PhysicalModelID: "physical-1"})
		if err != nil {
			finalized <- err
			close(entered)
			return
		}
		first := time.Now()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"x\"}}],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":2}}\n\n")
		_ = http.NewResponseController(w).Flush()
		close(entered)
		<-r.Context().Done()
		// A real finalizer has an independent two-second context; deliberately
		// let HTTP Close return before this write starts to expose the old race.
		time.Sleep(150 * time.Millisecond)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		finalized <- a.metering.Finalize(ctx, metering.FinalizeInput{RequestID: request.ID, AttemptID: attempt.ID, FirstTokenAt: &first, Status: metering.StatusCanceled, HTTPStatus: 499, ErrorCode: "client_canceled", CompletedAt: time.Now(), TimingAccuracy: metering.TimingUnknown, Usage: &metering.Usage{InputTokens: 5, OutputTokens: 2, Source: metering.UsageUpstream, Accuracy: metering.UsageExact}})
	})})
	if err != nil {
		t.Fatal(err)
	}
	a.listeners = []*server.Listener{listener}
	if err := a.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Timeout: 3 * time.Second}
	response, err := client.Get("http://" + listener.Address() + "/stream")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	<-entered
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	if err := a.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("forced shutdown error=%v", err)
	}
	select {
	case err := <-finalized:
		if err != nil {
			t.Fatalf("finalization lost on shutdown: %v", err)
		}
	default:
		t.Fatal("shutdown returned before finalizer finished")
	}
	db, err := store.Open(context.Background(), cfg.Database.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var status string
	var tokens, ledgerTokens, amount int64
	if err := db.DB().QueryRow(`SELECT lr.status, lr.total_tokens, bl.total_tokens, bl.total_amount FROM logical_requests lr JOIN billing_ledger bl ON bl.request_id=lr.id`).Scan(&status, &tokens, &ledgerTokens, &amount); err != nil {
		t.Fatal(err)
	}
	if status != "canceled" || tokens != 7 || ledgerTokens != 7 || amount != 7 {
		t.Fatal(fmt.Sprintf("final state=%s/%d/%d/%d", status, tokens, ledgerTokens, amount))
	}
}
