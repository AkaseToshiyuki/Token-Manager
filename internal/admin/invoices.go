package admin

import (
	"encoding/csv"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/billing"
)

type generateInvoiceRequest struct {
	APIKeyID    string `json:"api_key_id"`
	Currency    string `json:"currency"`
	PeriodStart int64  `json:"period_start"`
	PeriodEnd   int64  `json:"period_end"`
}

func (handler *handler) listInvoices(response http.ResponseWriter, request *http.Request) {
	if _, err := handler.authorizeOwnerRead(request); err != nil {
		handler.writeAPIKeyAuthError(response, err)
		return
	}
	if len(request.URL.Query()) != 0 {
		handler.writePricingError(response, billing.ErrInvalidInput)
		return
	}
	invoices, err := handler.billing.ListInvoices(request.Context())
	if err != nil {
		handler.writePricingError(response, err)
		return
	}
	response.Header().Set("Cache-Control", "no-store")
	writeJSON(response, http.StatusOK, map[string]any{"items": invoices})
}

func (handler *handler) getInvoice(response http.ResponseWriter, request *http.Request) {
	if _, err := handler.authorizeOwnerRead(request); err != nil {
		handler.writeAPIKeyAuthError(response, err)
		return
	}
	if len(request.URL.Query()) != 0 {
		handler.writePricingError(response, billing.ErrInvalidInput)
		return
	}
	invoice, err := handler.billing.GetInvoice(request.Context(), request.PathValue("id"))
	if err != nil {
		handler.writePricingError(response, err)
		return
	}
	response.Header().Set("Cache-Control", "no-store")
	writeJSON(response, http.StatusOK, invoice)
}

func (handler *handler) generateInvoice(response http.ResponseWriter, request *http.Request) {
	user, err := handler.authorizeOwnerMutation(request)
	if err != nil {
		handler.writeAPIKeyAuthError(response, err)
		return
	}
	if len(request.URL.Query()) != 0 {
		handler.writePricingError(response, billing.ErrInvalidInput)
		return
	}
	var body generateInvoiceRequest
	if !handler.decodeJSON(response, request, &body) {
		return
	}
	invoice, err := handler.billing.GenerateInvoice(billingAuditContext(request, user), billing.GenerateInvoiceInput{
		APIKeyID: body.APIKeyID, Currency: body.Currency,
		PeriodStart: body.PeriodStart, PeriodEnd: body.PeriodEnd,
	})
	if err != nil {
		handler.writePricingError(response, err)
		return
	}
	response.Header().Set("Cache-Control", "no-store")
	writeJSON(response, http.StatusOK, invoice)
}

func (handler *handler) exportInvoiceCSV(response http.ResponseWriter, request *http.Request) {
	if _, err := handler.authorizeOwnerRead(request); err != nil {
		handler.writeAPIKeyAuthError(response, err)
		return
	}
	if len(request.URL.Query()) != 0 {
		handler.writePricingError(response, billing.ErrInvalidInput)
		return
	}
	invoice, err := handler.billing.GetInvoice(request.Context(), request.PathValue("id"))
	if err != nil {
		handler.writePricingError(response, err)
		return
	}

	response.Header().Set("Cache-Control", "no-store")
	response.Header().Set("Content-Type", "text/csv; charset=utf-8")
	response.Header().Set("X-Content-Type-Options", "nosniff")
	response.Header().Set("Content-Disposition", `attachment; filename="tokenmanager-invoice-`+invoice.ID+`.csv"`)
	writer := csv.NewWriter(response)
	_ = writer.Write([]string{
		"invoice_id", "api_key_id", "api_key_name", "api_key_prefix", "currency",
		"period_start_utc", "period_end_utc", "status",
		"logical_model_id", "logical_model_name", "pricing_version_id", "pricing_plan_name",
		"pricing_plan_version", "usage_accuracy", "request_count",
		"input_tokens", "output_tokens", "total_tokens",
		"input_rate_microunits_per_million", "output_rate_microunits_per_million",
		"input_amount_decimal", "output_amount_decimal", "total_amount_decimal",
	})
	if len(invoice.Lines) == 0 {
		_ = writer.Write(invoiceCSVRow(invoice, nil))
	} else {
		for index := range invoice.Lines {
			_ = writer.Write(invoiceCSVRow(invoice, &invoice.Lines[index]))
		}
	}
	writer.Flush()
}

func invoiceCSVRow(invoice billing.Invoice, line *billing.InvoiceLine) []string {
	row := []string{
		invoice.ID, invoice.APIKeyID, csvSafeCell(invoice.APIKeyName), invoice.APIKeyPrefix, invoice.Currency,
		formatInvoiceTime(invoice.PeriodStart), formatInvoiceTime(invoice.PeriodEnd), string(invoice.Status),
	}
	if line == nil {
		return append(row,
			"", "", "", "", "", "", strconv.FormatInt(invoice.RequestCount, 10),
			strconv.FormatInt(invoice.InputTokens, 10), strconv.FormatInt(invoice.OutputTokens, 10), strconv.FormatInt(invoice.TotalTokens, 10),
			"", "", formatMicrounits(invoice.InputAmount), formatMicrounits(invoice.OutputAmount), formatMicrounits(invoice.TotalAmount),
		)
	}
	return append(row,
		line.LogicalModelID, line.LogicalModelName, line.PricingVersionID, csvSafeCell(line.PricingPlanName),
		strconv.FormatInt(line.PricingPlanVersion, 10), line.UsageAccuracy, strconv.FormatInt(line.RequestCount, 10),
		strconv.FormatInt(line.InputTokens, 10), strconv.FormatInt(line.OutputTokens, 10), strconv.FormatInt(line.TotalTokens, 10),
		strconv.FormatInt(line.InputRate, 10), strconv.FormatInt(line.OutputRate, 10),
		formatMicrounits(line.InputAmount), formatMicrounits(line.OutputAmount), formatMicrounits(line.TotalAmount),
	)
}

func formatInvoiceTime(milliseconds int64) string {
	return time.UnixMilli(milliseconds).UTC().Format(time.RFC3339Nano)
}

func formatMicrounits(value int64) string {
	return strconv.FormatInt(value/1_000_000, 10) + "." + leftPadSix(strconv.FormatInt(value%1_000_000, 10))
}

func leftPadSix(value string) string {
	if len(value) >= 6 {
		return value
	}
	return strings.Repeat("0", 6-len(value)) + value
}

func csvSafeCell(value string) string {
	if value == "" || !strings.ContainsRune("=+-@", rune(value[0])) {
		return value
	}
	return "'" + value
}
