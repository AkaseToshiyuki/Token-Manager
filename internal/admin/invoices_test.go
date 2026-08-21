package admin

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/billing"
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
