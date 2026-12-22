package admin

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/billing"
	"github.com/AkaseToshiyuki/TokenManager/internal/metering"
)

func TestInvoiceManagementAPIGeneratesListsAndExportsCSV(t *testing.T) {
	fixture := newPricingHTTPFixture(t)
	defer fixture.database.Close()
	headers := map[string]string{
		"Content-Type": "application/json", CSRFHeaderName: fixture.csrf.Value,
		"Origin": "http://tokenmanager.test", "Sec-Fetch-Site": "same-origin",
	}
	periodEnd := time.Now().UTC().Add(-time.Second).UnixMilli()
	periodStart := periodEnd - int64(time.Hour/time.Millisecond)
	body := `{"api_key_id":"key-1","currency":"CNY","period_start":` +
		strconv.FormatInt(periodStart, 10) + `,"period_end":` + strconv.FormatInt(periodEnd, 10) + `}`

	unauthorized := serve(t, fixture.handler, http.MethodGet, "/api/admin/v1/invoices", "", nil)
	assertErrorCode(t, unauthorized, http.StatusUnauthorized, "unauthorized")
	missingCSRF := serve(t, fixture.handler, http.MethodPost, "/api/admin/v1/invoices", body,
		map[string]string{"Content-Type": "application/json"}, fixture.session, fixture.csrf)
	assertErrorCode(t, missingCSRF, http.StatusForbidden, "csrf_invalid")

	generated := serve(t, fixture.handler, http.MethodPost, "/api/admin/v1/invoices", body, headers, fixture.session, fixture.csrf)
	if generated.Code != http.StatusOK || generated.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("generate invoice=%d headers=%v body=%s", generated.Code, generated.Header(), generated.Body.String())
	}
	var invoice billing.Invoice
	if err := json.Unmarshal(generated.Body.Bytes(), &invoice); err != nil {
		t.Fatal(err)
	}
	if invoice.ID == "" || invoice.Status != billing.InvoiceStatusFinalized || invoice.RequestCount != 0 || len(invoice.Lines) != 0 {
		t.Fatalf("generated invoice=%+v", invoice)
	}

	repeated := serve(t, fixture.handler, http.MethodPost, "/api/admin/v1/invoices", body, headers, fixture.session, fixture.csrf)
	var repeatedInvoice billing.Invoice
	if repeated.Code != http.StatusOK || json.Unmarshal(repeated.Body.Bytes(), &repeatedInvoice) != nil || repeatedInvoice.ID != invoice.ID {
		t.Fatalf("repeated invoice=%d body=%s", repeated.Code, repeated.Body.String())
	}
	listed := serve(t, fixture.handler, http.MethodGet, "/api/admin/v1/invoices", "", nil, fixture.session)
	if listed.Code != http.StatusOK || !strings.Contains(listed.Body.String(), invoice.ID) || strings.Contains(listed.Body.String(), `"lines"`) {
		t.Fatalf("list invoices=%d body=%s", listed.Code, listed.Body.String())
	}
	detail := serve(t, fixture.handler, http.MethodGet, "/api/admin/v1/invoices/"+invoice.ID, "", nil, fixture.session)
	if detail.Code != http.StatusOK || !strings.Contains(detail.Body.String(), `"status":"finalized"`) {
		t.Fatalf("get invoice=%d body=%s", detail.Code, detail.Body.String())
	}
	csvResponse := serve(t, fixture.handler, http.MethodGet, "/api/admin/v1/invoices/"+invoice.ID+"/csv", "", nil, fixture.session)
	if csvResponse.Code != http.StatusOK || csvResponse.Header().Get("Content-Type") != "text/csv; charset=utf-8" ||
		!strings.Contains(csvResponse.Header().Get("Content-Disposition"), invoice.ID) ||
		!strings.Contains(csvResponse.Body.String(), "total_amount_decimal") ||
		!strings.Contains(csvResponse.Body.String(), "0.000000") {
		t.Fatalf("invoice csv=%d headers=%v body=%s", csvResponse.Code, csvResponse.Header(), csvResponse.Body.String())
	}

	invalidFuture := serve(t, fixture.handler, http.MethodPost, "/api/admin/v1/invoices",
		`{"api_key_id":"key-1","currency":"CNY","period_start":1,"period_end":`+strconv.FormatInt(time.Now().Add(time.Hour).UnixMilli(), 10)+`}`,
		headers, fixture.session, fixture.csrf)
	assertErrorCode(t, invalidFuture, http.StatusBadRequest, "validation_failed")
	missing := serve(t, fixture.handler, http.MethodGet, "/api/admin/v1/invoices/missing", "", nil, fixture.session)
	assertErrorCode(t, missing, http.StatusNotFound, "pricing_not_found")
	wrongMethod := serve(t, fixture.handler, http.MethodDelete, "/api/admin/v1/invoices/"+invoice.ID, "", headers, fixture.session, fixture.csrf)
	assertErrorCode(t, wrongMethod, http.StatusMethodNotAllowed, "method_not_allowed")
}

func TestInvoiceCSVFormattingAvoidsFormulaInjectionAndFloatingPoint(t *testing.T) {
	for input, want := range map[string]string{
		"=SUM(A1:A2)": "'=SUM(A1:A2)",
		"+cmd":        "'+cmd",
		"-1":          "'-1",
		"@name":       "'@name",
		"ordinary":    "ordinary",
	} {
		if got := csvSafeCell(input); got != want {
			t.Fatalf("csvSafeCell(%q)=%q want %q", input, got, want)
		}
	}
	if got := formatMicrounits(12_345_678); got != "12.345678" {
		t.Fatalf("formatMicrounits=%q", got)
	}
}

func TestRevokedBillingSubjectRemainsReadOnlyAndCanSettleHistory(t *testing.T) {
	fixture := newPricingHTTPFixture(t)
	defer fixture.database.Close()
	if _, err := fixture.database.DB().Exec(`UPDATE api_keys SET status = 'revoked', revoked_at = 2, revision = revision + 1, updated_at = 2 WHERE id = 'key-1'`); err != nil {
		t.Fatal(err)
	}
	path := "/api/admin/v1/billing-subjects"
	assertErrorCode(t, serve(t, fixture.handler, http.MethodGet, path, "", nil), http.StatusUnauthorized, "unauthorized")
	listed := serve(t, fixture.handler, http.MethodGet, path, "", nil, fixture.session)
	var envelope struct {
		Items []billing.Subject `json:"items"`
	}
	if listed.Code != http.StatusOK || listed.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(listed.Body.Bytes(), &envelope) != nil ||
		len(envelope.Items) != 1 || envelope.Items[0].Status != "revoked" {
		t.Fatalf("billing subjects=%d %s", listed.Code, listed.Body.String())
	}
	for _, forbidden := range []string{"AbCdEfGhIjKlMnOp", "public_id", "scopes", "model_grants", "digest", "limits"} {
		if strings.Contains(listed.Body.String(), forbidden) {
			t.Fatalf("subject leaks %s", forbidden)
		}
	}
	headers := map[string]string{"Content-Type": "application/json", CSRFHeaderName: fixture.csrf.Value, "Origin": "http://tokenmanager.test", "Sec-Fetch-Site": "same-origin"}
	assertErrorCode(t, serve(t, fixture.handler, http.MethodPost, path, `{}`, headers, fixture.session, fixture.csrf), http.StatusMethodNotAllowed, "method_not_allowed")
	assertErrorCode(t, serve(t, fixture.handler, http.MethodGet, path+"?status=active", "", nil, fixture.session), http.StatusBadRequest, "validation_failed")
	end := time.Now().Add(-time.Second).UnixMilli()
	body := `{"api_key_id":"key-1","currency":"CNY","period_start":` + strconv.FormatInt(end-1000, 10) + `,"period_end":` + strconv.FormatInt(end, 10) + `}`
	generated := serve(t, fixture.handler, http.MethodPost, "/api/admin/v1/invoices", body, headers, fixture.session, fixture.csrf)
	if generated.Code != http.StatusOK {
		t.Fatalf("revoked invoice=%d %s", generated.Code, generated.Body.String())
	}
	var status string
	if err := fixture.database.DB().QueryRow(`SELECT status FROM api_keys WHERE id = 'key-1'`).Scan(&status); err != nil || status != "revoked" {
		t.Fatalf("billing revived key: status=%s err=%v", status, err)
	}
	denied := serve(t, fixture.handler, http.MethodPost, "/api/admin/v1/api-keys/key-1/pricing", `{"expected_assignment_id":null,"pricing_version_id":null}`, headers, fixture.session, fixture.csrf)
	if denied.Code != http.StatusNotFound {
		t.Fatalf("revoked pricing changed: %d %s", denied.Code, denied.Body.String())
	}
}

func TestInvoiceAPIWaitsAndExportsSettledAmount(t *testing.T) {
	f := newPricingHTTPFixture(t)
	defer f.database.Close()
	db := f.database.DB()
	for _, statement := range []string{
		`INSERT INTO backends(id,name,base_url,configured_provider,enabled,revision,created_at,updated_at) VALUES('b','Backend','http://127.0.0.1:8000','auto',0,1,1,1)`,
		`INSERT INTO physical_models(id,backend_id,upstream_model_id,availability,first_seen_at,last_seen_at) VALUES('p','b','model','available',1,1)`,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	var owner string
	if err := db.QueryRow("SELECT id FROM admin_users WHERE role='owner'").Scan(&owner); err != nil {
		t.Fatal(err)
	}
	ctx := billing.WithAuditMetadata(context.Background(), billing.AuditMetadata{ActorAdminID: owner, RequestID: "csv-test", RemoteAddr: "local"})
	now := time.Now().UTC().Add(-time.Hour)
	prices, err := billing.NewRepository(db, billing.WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatal(err)
	}
	plan, err := prices.CreatePlan(ctx, billing.CreatePlanInput{Name: "CSV fixture", Currency: "CNY", Version: billing.VersionInput{DefaultInputRate: 1000, DefaultOutputRate: 2000}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = prices.SetAssignment(ctx, "key-1", "", plan.Versions[0].ID); err != nil {
		t.Fatal(err)
	}
	m, err := metering.NewRepository(db, metering.WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatal(err)
	}
	start := now
	now = now.Add(time.Second)
	req, err := m.BeginRequest(ctx, metering.BeginRequestInput{APIKeyID: "key-1", APIKeyRevision: 1, Protocol: metering.ProtocolOpenAI, Endpoint: metering.EndpointChatCompletions, LogicalModelID: "logical-1"})
	if err != nil {
		t.Fatal(err)
	}
	att, err := m.BeginAttempt(ctx, metering.BeginAttemptInput{RequestID: req.ID, BackendID: "b", BackendRevision: 1, PhysicalModelID: "p"})
	if err != nil {
		t.Fatal(err)
	}
	headers := map[string]string{"Content-Type": "application/json", CSRFHeaderName: f.csrf.Value, "Origin": "http://tokenmanager.test", "Sec-Fetch-Site": "same-origin"}
	body := fmt.Sprintf(`{"api_key_id":"key-1","currency":"CNY","period_start":%d,"period_end":%d}`, start.UnixMilli(), now.Add(time.Minute).UnixMilli())
	issue := func() *httptest.ResponseRecorder {
		return serve(t, f.handler, http.MethodPost, "/api/admin/v1/invoices", body, headers, f.session, f.csrf)
	}
	assertErrorCode(t, issue(), http.StatusConflict, "invoice_settlement_pending")
	err = m.Finalize(ctx, metering.FinalizeInput{RequestID: req.ID, AttemptID: att.ID, Status: metering.StatusSucceeded, HTTPStatus: 200, CompletedAt: now, TimingAccuracy: metering.TimingUnknown, Usage: &metering.Usage{InputTokens: 5, OutputTokens: 2, Source: metering.UsageUpstream, Accuracy: metering.UsageExact}})
	if err != nil {
		t.Fatal(err)
	}
	const previewPath = "/api/admin/v1/invoice-preview"
	assertErrorCode(t, serve(t, f.handler, http.MethodPost, previewPath, body, headers), 401, "unauthorized")
	noCSRF := map[string]string{"Content-Type": "application/json", "Origin": "http://tokenmanager.test", "Sec-Fetch-Site": "same-origin"}
	assertErrorCode(t, serve(t, f.handler, http.MethodPost, previewPath, body, noCSRF, f.session), 403, "csrf_invalid")
	preview := func(wantInvoices int) {
		t.Helper()
		resp := serve(t, f.handler, http.MethodPost, previewPath, body, headers, f.session, f.csrf)
		var envelope struct {
			Preview billing.Invoice
			CSV     string
		}
		if resp.Code != 200 || resp.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(resp.Body.Bytes(), &envelope) != nil {
			t.Fatalf("preview status %d", resp.Code)
		}
		v := envelope.Preview
		if v.ID != "" || v.Status != "preview" || v.TotalAmount != 9 || v.RequestCount != 1 || len(v.Lines) != 1 || v.TotalTokens != 7 {
			t.Fatalf("unexpected preview %+v", v)
		}
		rows, err := csv.NewReader(strings.NewReader(envelope.CSV)).ReadAll()
		if err != nil || len(rows) != 2 || rows[1][0] != "" || rows[1][25] != "0.000009" {
			t.Fatal("invalid preview CSV")
		}
		var invoices, items, charges int
		if err := db.QueryRow("SELECT (SELECT count(*) FROM invoices),(SELECT count(*) FROM invoice_items),(SELECT count(*) FROM billing_ledger)").Scan(&invoices, &items, &charges); err != nil || invoices != wantInvoices || items != wantInvoices || charges != 1 {
			t.Fatal("preview mutated billing state", err)
		}
	}
	preview(0)
	preview(0)
	res := issue()
	var invoice billing.Invoice
	if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &invoice) != nil || invoice.TotalAmount != 9 {
		t.Fatalf("invoice %d: %s", res.Code, res.Body)
	}
	preview(1)
	export := serve(t, f.handler, http.MethodGet, "/api/admin/v1/invoices/"+invoice.ID+"/csv", "", nil, f.session)
	rows, err := csv.NewReader(export.Body).ReadAll()
	if err != nil || export.Code != 200 || len(rows) != 2 || len(rows[1]) != len(rows[0]) {
		t.Fatalf("csv %d rows=%v err=%v", export.Code, rows, err)
	}
	fields := map[string]string{}
	for i, label := range rows[0] {
		fields[label] = rows[1][i]
	}
	for label, want := range map[string]string{
		"invoice_id": invoice.ID, "request_count": "1", "input_tokens": "5", "output_tokens": "2",
		"total_amount_decimal": "0.000009", "cached_input_tokens": "0",
		"cached_input_rate_nanounits_per_token": "1000", "cached_input_amount_decimal": "0.000000",
	} {
		if fields[label] != want {
			t.Errorf("CSV %s=%q want %q", label, fields[label], want)
		}
	}
}

func TestAdjustmentReplayRefundVoidAndCSV(t *testing.T) {
	f := newPricingHTTPFixture(t)
	defer f.database.Close()
	headers := map[string]string{"Content-Type": "application/json", CSRFHeaderName: f.csrf.Value, "Origin": "http://tokenmanager.test", "Sec-Fetch-Site": "same-origin"}
	generated := serve(t, f.handler, "POST", "/api/admin/v1/invoices", `{"api_key_id":"key-1","currency":"CNY","period_start":1,"period_end":2}`, headers, f.session, f.csrf)
	var original billing.Invoice
	if json.Unmarshal(generated.Body.Bytes(), &original) != nil || original.ID == "" {
		t.Fatal(generated.Body.String())
	}
	path := "/api/admin/v1/invoices/" + original.ID
	apply := func(payload string, status int) billing.Invoice {
		t.Helper()
		v := serve(t, f.handler, "POST", path+"/adjustments", payload, headers, f.session, f.csrf)
		if v.Code != status {
			t.Fatalf("status %d: %s", v.Code, v.Body.String())
		}
		var b billing.Invoice
		_ = json.Unmarshal(v.Body.Bytes(), &b)
		return b
	}
	add := `{"operation_id":"a","expected_count":0,"kind":"adjust","amount_micros":120,"reason":"test"}`
	if b := apply(add, 200); b.NetAmount != 120 || b.TotalAmount != 0 {
		t.Fatal(b)
	}
	if b := apply(add, 200); b.AdjustmentCount != 1 {
		t.Fatal(b)
	}
	apply(`{"operation_id":"b","expected_count":0,"kind":"adjust","amount_micros":1,"reason":"old"}`, 409)
	apply(`{"operation_id":"b","expected_count":1,"kind":"adjust","amount_micros":-30,"reason":"refund"}`, 200)
	b := apply(`{"operation_id":"c","expected_count":2,"kind":"void","reason":"cancel"}`, 200)
	if !b.Voided || b.NetAmount != 0 || b.Adjustments[2].Amount != -90 {
		t.Fatal(b)
	}
	apply(`{"operation_id":"d","expected_count":3,"kind":"adjust","amount_micros":1,"reason":"closed"}`, 409)
	csv := serve(t, f.handler, "GET", path+"/csv", "", nil, f.session).Body.String()
	if !strings.Contains(csv, "-0.000090") || !strings.Contains(csv, "adjustment_decimal") {
		t.Fatal(csv)
	}
}
