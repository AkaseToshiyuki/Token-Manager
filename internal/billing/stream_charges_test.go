package billing

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	"github.com/AkaseToshiyuki/TokenManager/internal/inference"
	"github.com/AkaseToshiyuki/TokenManager/internal/metering"
	"github.com/AkaseToshiyuki/TokenManager/internal/scheduler"
)

type localCatalog struct{ url string }

func (c localCatalog) GetDispatchModel(context.Context, string, []string) (catalog.DispatchModel, error) {
	return catalog.DispatchModel{ID: "logical-1", Name: "logical/chat", Revision: 1, Targets: []catalog.DispatchTarget{
		{PhysicalModelID: "physical-1", BackendID: "backend-1", BackendRevision: 1, BaseURL: c.url, UpstreamModelID: "unit", Weight: 1, MaxConcurrency: 1}}}, nil
}
func (c localCatalog) WithEnabledCredentialAtRevision(_ context.Context, _ string, _ int64, f func(catalog.CredentialType, []byte) error) error {
	return f(catalog.CredentialNone, nil)
}
func assignStreamPrice(t *testing.T, f billingFixture) {
	t.Helper()
	plan, err := f.repository.CreatePlan(f.ctx, CreatePlanInput{Name: "Audit", Currency: "CNY", Version: VersionInput{DefaultInputRate: 1000000, DefaultOutputRate: 2000000}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.repository.SetAssignment(f.ctx, "key-1", "", plan.Versions[0].ID); err != nil {
		t.Fatal(err)
	}
}
func TestStreamCustomerCharges(t *testing.T) {
	cases := []struct {
		name, wire string
		code       int
		amount     int64
	}{
		{"partial-after-complete", "data: {\"choices\":[{\"delta\":{\"content\":\"x\"}}],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":2}}\n\ndata: {\"choices\":[],\"usage\":{\"completion_tokens\":7}}\n\ndata: [DONE]\n\n", 200, 9},
		{"failure-before-content", "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":2}}\n\ndata: {\"error\":{\"type\":\"server_error\"}}\n\n", 502, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newBillingFixture(t)
			assignStreamPrice(t, f)
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, tc.wire)
			}))
			defer up.Close()
			meter, err := metering.NewRepository(f.database.DB())
			if err != nil {
				t.Fatal(err)
			}
			s, err := inference.NewService(localCatalog{up.URL}, scheduler.NewBroker(), inference.Options{Meter: meter})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"logical/chat","messages":[{"role":"user","content":"x"}],"stream":true}`))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			s.ServeChat(w, req, apikey.Principal{APIKeyID: "key-1", Revision: 1, ModelGrants: []string{"logical-1"}})
			var status string
			var first sql.NullInt64
			var amount int64
			var n int64
			var in, out sql.NullInt64
			err = f.database.DB().QueryRow("SELECT status, first_token_at, (SELECT COUNT(*) FROM billing_ledger), COALESCE((SELECT SUM(total_amount) FROM billing_ledger),0),input_tokens,output_tokens FROM logical_requests").Scan(&status, &first, &n, &amount, &in, &out)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("http=%d status=%s first_token=%t persisted_usage=(%d,%d) ledger_rows=%d ledger_amount=%d expected=%d", w.Code, status, first.Valid, in.Int64, out.Int64, n, amount, tc.amount)
			if w.Code != tc.code || amount != tc.amount {
				t.Error("client outcome and customer charge do not satisfy priced stream contract")
			}
		})
	}
}

func TestInvoiceWaitsForSettlement(t *testing.T) {
	f := newBillingFixture(t)
	assignStreamPrice(t, f)
	m, err := metering.NewRepository(f.database.DB(), metering.WithClock(func() time.Time { return *f.now }))
	if err != nil {
		t.Fatal(err)
	}
	start := *f.now
	*f.now = start.Add(time.Second)
	req, err := m.BeginRequest(f.ctx, metering.BeginRequestInput{APIKeyID: "key-1", APIKeyRevision: 1, Protocol: metering.ProtocolOpenAI, Endpoint: metering.EndpointChatCompletions, LogicalModelID: "logical-1", AcceptedAt: *f.now})
	if err != nil {
		t.Fatal(err)
	}
	att, err := m.BeginAttempt(f.ctx, metering.BeginAttemptInput{RequestID: req.ID, BackendID: "backend-1", BackendRevision: 1, PhysicalModelID: "physical-1"})
	if err != nil {
		t.Fatal(err)
	}
	completed := start.Add(2 * time.Second)
	*f.now = completed.Add(2 * time.Millisecond)
	period := GenerateInvoiceInput{APIKeyID: "key-1", Currency: "CNY", PeriodStart: start.UnixMilli(), PeriodEnd: completed.Add(time.Millisecond).UnixMilli()}
	if _, err := f.repository.GenerateInvoice(f.ctx, period); !errors.Is(err, ErrSettlementPending) {
		t.Fatalf("first invoice: %v", err)
	}
	if err = m.Finalize(f.ctx, metering.FinalizeInput{RequestID: req.ID, AttemptID: att.ID, Status: metering.StatusSucceeded, HTTPStatus: 200, CompletedAt: completed, Usage: &metering.Usage{InputTokens: 5, OutputTokens: 2, Source: metering.UsageUpstream, Accuracy: metering.UsageExact}, TimingAccuracy: metering.TimingUnknown}); err != nil {
		t.Fatal(err)
	}
	invoice, err := f.repository.GenerateInvoice(f.ctx, period)
	if err != nil {
		t.Fatal(err)
	}
	repeated, err := f.repository.GenerateInvoice(f.ctx, period)
	if err != nil || repeated.ID != invoice.ID || invoice.TotalAmount != 9 || invoice.RequestCount != 1 {
		t.Fatalf("invoice=%+v repeated=%+v err=%v", invoice, repeated, err)
	}
}

type pairedCatalog struct {
	localCatalog
	alternate string
}

func (c pairedCatalog) GetDispatchModel(ctx context.Context, name string, grants []string) (catalog.DispatchModel, error) {
	m, err := c.localCatalog.GetDispatchModel(ctx, name, grants)
	b := m.Targets[0]
	b.BackendID = "b2"
	b.PhysicalModelID = "p2"
	b.BaseURL = c.alternate
	m.Targets = append(m.Targets, b)
	return m, err
}
func TestFailoverSettlesOneLogicalRequest(t *testing.T) {
	for _, started := range []bool{false, true} {
		t.Run(fmt.Sprintf("response_started_%t", started), func(t *testing.T) {
			f := newBillingFixture(t)
			assignStreamPrice(t, f)
			_, err := f.database.DB().Exec(`INSERT INTO backends(id,name,base_url,configured_provider,enabled,revision,created_at,updated_at) VALUES('b2','Second','http://localhost:8001','auto',0,1,1,1);
 INSERT INTO physical_models(id,backend_id,upstream_model_id,availability,first_seen_at,last_seen_at) VALUES('p2','b2','unit','available',1,1)`)
			if err != nil {
				t.Fatal(err)
			}
			first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !started {
					w.WriteHeader(503)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"x\"}}]}\n\n")
			}))
			defer first.Close()
			second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"y\"}}],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":2}}\n\ndata: [DONE]\n\n")
			}))
			defer second.Close()
			m, err := metering.NewRepository(f.database.DB())
			if err != nil {
				t.Fatal(err)
			}
			svc, err := inference.NewService(pairedCatalog{localCatalog{first.URL}, second.URL}, scheduler.NewBroker(), inference.Options{Meter: m})
			if err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"logical/chat","messages":[{"role":"user","content":"x"}],"stream":true}`))
			request.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			svc.ServeChat(w, request, apikey.Principal{APIKeyID: "key-1", Revision: 1, ModelGrants: []string{"logical-1"}})
			var count, attempts, failed, amount int
			err = f.database.DB().QueryRow(`SELECT (SELECT count(*) FROM logical_requests),(SELECT count(*) FROM backend_attempts),(SELECT count(*) FROM backend_attempts WHERE status='failed'),COALESCE((SELECT sum(total_amount) FROM billing_ledger),0)`).Scan(&count, &attempts, &failed, &amount)
			if err != nil || count != 1 || failed != 1 || (!started && (attempts != 2 || amount != 9 || !strings.Contains(w.Body.String(), "[DONE]"))) || (started && (attempts != 1 || amount != 0 || strings.Contains(w.Body.String(), "[DONE]"))) {
				t.Fatalf("rows=%d attempts=%d failed=%d amount=%d code=%d err=%v", count, attempts, failed, amount, w.Code, err)
			}
		})
	}
}
