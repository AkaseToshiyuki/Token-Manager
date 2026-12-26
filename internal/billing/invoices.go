package billing

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
)

const (
	maximumInvoicePeriod = int64((366 * 24 * time.Hour) / time.Millisecond)
	maximumInvoiceList   = 500
)

type invoiceQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func (repository *Repository) ListInvoices(ctx context.Context) ([]Invoice, error) {
	if repository == nil || repository.db == nil {
		return nil, ErrInvalidInput
	}
	rows, err := repository.db.QueryContext(ctx, invoiceSelect+`
WHERE status = 'finalized'
ORDER BY created_at DESC, id
LIMIT ?`, maximumInvoiceList)
	if err != nil {
		return nil, fmt.Errorf("list invoices: %w", err)
	}
	defer rows.Close()
	result := make([]Invoice, 0)
	for rows.Next() {
		invoice, scanErr := scanInvoice(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan invoice: %w", scanErr)
		}
		result = append(result, invoice)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate invoices: %w", err)
	}
	return result, nil
}

func (repository *Repository) GetInvoice(ctx context.Context, id string) (Invoice, error) {
	if repository == nil || repository.db == nil || !validID(id) {
		return Invoice{}, ErrInvalidInput
	}
	tx, err := repository.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Invoice{}, err
	}
	defer tx.Rollback()
	invoice, err := readInvoice(ctx, tx, `id=?`, id)
	if err != nil {
		return Invoice{}, err
	}
	return invoice, tx.Commit()
}

func (repository *Repository) GenerateInvoice(ctx context.Context, input GenerateInvoiceInput) (Invoice, error) {
	if repository == nil || repository.db == nil || !validInvoiceInput(input) {
		return Invoice{}, ErrInvalidInput
	}
	metadata, err := requiredAuditMetadata(ctx)
	if err != nil {
		return Invoice{}, err
	}
	now := repository.now().UTC().UnixMilli()
	if now < 0 || input.PeriodEnd > now {
		return Invoice{}, ErrInvalidInput
	}

	tx, err := repository.db.BeginTx(ctx, nil)
	if err != nil {
		return Invoice{}, fmt.Errorf("begin invoice generation: %w", err)
	}
	defer tx.Rollback()

	existing, err := readInvoice(ctx, tx, `api_key_id = ? AND currency = ? AND period_start = ? AND period_end = ?`,
		input.APIKeyID, input.Currency, input.PeriodStart, input.PeriodEnd)
	if err == nil {
		if existing.Status != InvoiceStatusFinalized {
			return Invoice{}, ErrConflict
		}
		return existing, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return Invoice{}, err
	}

	var keyName, publicID, issuedPrefix string
	if err := tx.QueryRowContext(ctx, `SELECT name, public_id,issued_prefix FROM api_keys WHERE id = ?`, input.APIKeyID).Scan(&keyName, &publicID, &issuedPrefix); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Invoice{}, ErrNotFound
		}
		return Invoice{}, fmt.Errorf("read invoice API Key: %w", err)
	}
	keyPrefix, err := apikey.DisplayPrefix(publicID, issuedPrefix)
	if err != nil {
		return Invoice{}, ErrInvalidInput
	}
	// Finalize prices by completed_at but selects the assignment at accepted_at.
	// A request accepted before the period starts can finish inside it.
	// The active-status index keeps finalized history out of this write transaction.
	var pending bool
	if err := tx.QueryRowContext(ctx, `
SELECT EXISTS (
 SELECT 1 FROM logical_requests lr INDEXED BY logical_requests_status_time_idx
 JOIN price_assignments pa ON pa.api_key_id = lr.api_key_id
   AND pa.valid_from <= lr.accepted_at AND (pa.valid_until IS NULL OR lr.accepted_at < pa.valid_until)
 JOIN pricing_versions pv ON pv.id = pa.pricing_version_id
 JOIN pricing_plans pp ON pp.id = pv.plan_id
 WHERE lr.api_key_id = ? AND lr.accepted_at < ? AND pp.currency = ?
   AND lr.status IN ('queued','dispatched','streaming')
)`, input.APIKeyID, input.PeriodEnd, input.Currency).Scan(&pending); err != nil {
		return Invoice{}, fmt.Errorf("check pending invoice settlements: %w", err)
	}
	if pending {
		return Invoice{}, ErrSettlementPending
	}
	invoiceID, err := repository.newID("invoice")
	if err != nil {
		return Invoice{}, err
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO invoices(
    id, api_key_id, api_key_name, api_key_prefix, currency,
    period_start, period_end, status, request_count,
    input_tokens, output_tokens, total_tokens,
    input_amount, output_amount, total_amount,
    created_by_admin_id, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, 'draft', 0, 0, 0, 0, 0, 0, 0, ?, ?)`,
		invoiceID, input.APIKeyID, keyName, keyPrefix, input.Currency,
		input.PeriodStart, input.PeriodEnd, metadata.ActorAdminID, now,
	); err != nil {
		return Invoice{}, fmt.Errorf("insert invoice draft: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `
INSERT INTO invoice_items(
    invoice_id, request_id, logical_model_id, logical_model_name,
    pricing_version_id, pricing_plan_name, pricing_plan_version, usage_accuracy,
    input_tokens, output_tokens, total_tokens, input_rate, output_rate,
    cached_input_tokens, cached_input_rate, cached_input_amount,
    input_amount, output_amount, total_amount, priced_at
)
SELECT ?, bl.request_id, bl.logical_model_id, lm.name,
       bl.pricing_version_id, pp.name, pv.version, bl.usage_accuracy,
       bl.input_tokens, bl.output_tokens, bl.total_tokens, bl.input_rate, bl.output_rate,
       bl.cached_input_tokens, bl.cached_input_rate, bl.cached_input_amount,
       bl.input_amount, bl.output_amount, bl.total_amount, bl.priced_at
FROM billing_ledger bl
JOIN logical_models lm ON lm.id = bl.logical_model_id
JOIN pricing_versions pv ON pv.id = bl.pricing_version_id
JOIN pricing_plans pp ON pp.id = pv.plan_id
LEFT JOIN invoice_items existing_item ON existing_item.request_id = bl.request_id
WHERE bl.api_key_id = ? AND bl.currency = ?
  AND bl.priced_at >= ? AND bl.priced_at < ?
  AND existing_item.request_id IS NULL
ORDER BY bl.priced_at, bl.request_id`,
		invoiceID, input.APIKeyID, input.Currency, input.PeriodStart, input.PeriodEnd,
	); err != nil {
		return Invoice{}, fmt.Errorf("insert invoice items: %w", err)
	}

	var requestCount, inputTokens, outputTokens, totalTokens, cachedTokens int64
	var inputAmount, outputAmount, totalAmount int64
	if err := tx.QueryRowContext(ctx, `
SELECT COUNT(*),
       COALESCE(SUM(input_tokens), 0), COALESCE(SUM(output_tokens), 0), COALESCE(SUM(total_tokens), 0),
       COALESCE(SUM(cached_input_tokens), 0),
       COALESCE(SUM(input_amount), 0), COALESCE(SUM(output_amount), 0), COALESCE(SUM(total_amount), 0)
FROM invoice_items WHERE invoice_id = ?`, invoiceID).Scan(
		&requestCount, &inputTokens, &outputTokens, &totalTokens, &cachedTokens,
		&inputAmount, &outputAmount, &totalAmount,
	); err != nil {
		return Invoice{}, fmt.Errorf("sum invoice items: %w", err)
	}
	result, err := tx.ExecContext(ctx, `
UPDATE invoices
SET status = 'finalized', request_count = ?,
    input_tokens = ?, output_tokens = ?, total_tokens = ?, cached_input_tokens = ?,
    input_amount = ?, output_amount = ?, total_amount = ?, finalized_at = ?
WHERE id = ? AND status = 'draft'`,
		requestCount, inputTokens, outputTokens, totalTokens, cachedTokens,
		inputAmount, outputAmount, totalAmount, now, invoiceID,
	)
	if err != nil {
		return Invoice{}, fmt.Errorf("finalize invoice: %w", err)
	}
	if changed, _ := result.RowsAffected(); changed != 1 {
		return Invoice{}, ErrConflict
	}
	if err := appendAudit(ctx, tx, metadata, "invoice.generate", "invoice", invoiceID, now, map[string]any{
		"api_key_id": input.APIKeyID, "currency": input.Currency,
		"period_start": input.PeriodStart, "period_end": input.PeriodEnd,
		"request_count": requestCount, "total_amount": totalAmount,
	}); err != nil {
		return Invoice{}, err
	}
	if err := tx.Commit(); err != nil {
		return Invoice{}, fmt.Errorf("commit invoice generation: %w", err)
	}
	return repository.GetInvoice(ctx, invoiceID)
}

func validInvoiceInput(input GenerateInvoiceInput) bool {
	return validID(input.APIKeyID) && validCurrency(input.Currency) &&
		input.PeriodStart >= 0 && input.PeriodEnd > input.PeriodStart &&
		input.PeriodEnd-input.PeriodStart <= maximumInvoicePeriod
}

const invoiceSelect = `
SELECT id, api_key_id, api_key_name, api_key_prefix, currency,
       period_start, period_end, status, request_count,
       input_tokens, output_tokens, total_tokens, cached_input_tokens,
       input_amount, output_amount, total_amount,
       created_by_admin_id, created_at, finalized_at,
 total_amount+COALESCE((SELECT SUM(amount) FROM invoice_adjustments WHERE invoice_id=invoices.id),0),
 (SELECT COUNT(*) FROM invoice_adjustments WHERE invoice_id=invoices.id),EXISTS(SELECT 1 FROM invoice_adjustments WHERE invoice_id=invoices.id AND kind='void')
FROM invoices`

func readInvoice(ctx context.Context, query invoiceQueryer, condition string, arguments ...any) (Invoice, error) {
	invoice, err := scanInvoice(query.QueryRowContext(ctx, invoiceSelect+` WHERE `+condition, arguments...))
	if errors.Is(err, sql.ErrNoRows) {
		return Invoice{}, ErrNotFound
	}
	if err != nil {
		return Invoice{}, fmt.Errorf("read invoice: %w", err)
	}
	invoice.Lines, err = invoiceLines(ctx, query, invoice.ID)
	if err != nil {
		return Invoice{}, err
	}
	if invoice.AdjustmentCount > 0 {
		invoice.Adjustments, err = adjustments(ctx, query, invoice.ID)
		if err != nil {
			return Invoice{}, err
		}
	}
	return invoice, nil
}

func scanInvoice(row scanner) (Invoice, error) {
	var invoice Invoice
	var finalized sql.NullInt64
	if err := row.Scan(
		&invoice.ID, &invoice.APIKeyID, &invoice.APIKeyName, &invoice.APIKeyPrefix, &invoice.Currency,
		&invoice.PeriodStart, &invoice.PeriodEnd, &invoice.Status, &invoice.RequestCount,
		&invoice.InputTokens, &invoice.OutputTokens, &invoice.TotalTokens, &invoice.CachedInputTokens,
		&invoice.InputAmount, &invoice.OutputAmount, &invoice.TotalAmount,
		&invoice.CreatedByAdminID, &invoice.CreatedAt, &finalized, &invoice.NetAmount, &invoice.AdjustmentCount, &invoice.Voided,
	); err != nil {
		return Invoice{}, err
	}
	if finalized.Valid {
		invoice.FinalizedAt = finalized.Int64
	}
	return invoice, nil
}

func invoiceLines(ctx context.Context, query invoiceQueryer, invoiceID string) ([]InvoiceLine, error) {
	// Migration 0032 rescaled ledger rates but left finalized items immutable.
	// An old ledger may also be invoiced after the migration, so require both
	// rate conversions to match before projecting ledger rates for grouping.
	rows, err := query.QueryContext(ctx, `
WITH items AS (
 SELECT i.logical_model_id, i.logical_model_name, i.pricing_version_id,
        i.pricing_plan_name, i.pricing_plan_version, i.usage_accuracy,
        i.input_tokens, i.output_tokens, i.total_tokens,
        i.cached_input_tokens, i.cached_input_rate, i.cached_input_amount,
        COALESCE(b.input_rate, i.input_rate) AS input_rate,
        COALESCE(b.output_rate, i.output_rate) AS output_rate,
        i.input_amount, i.output_amount, i.total_amount
 FROM invoice_items i
 LEFT JOIN billing_ledger b ON b.request_id = i.request_id
   AND b.pricing_version_id = i.pricing_version_id
   AND i.cached_input_rate IS NULL AND b.cached_input_rate IS NULL
   AND b.input_rate = i.input_rate * 1000 AND b.output_rate = i.output_rate * 1000
 WHERE i.invoice_id = ?
)
SELECT logical_model_id, logical_model_name, pricing_version_id,
       pricing_plan_name, pricing_plan_version, usage_accuracy,
       COUNT(*), SUM(input_tokens), SUM(output_tokens), SUM(total_tokens),
       SUM(cached_input_tokens), cached_input_rate, SUM(cached_input_amount),
       input_rate, output_rate,
       SUM(input_amount), SUM(output_amount), SUM(total_amount)
FROM items
GROUP BY logical_model_id, logical_model_name, pricing_version_id,
         pricing_plan_name, pricing_plan_version, usage_accuracy, input_rate, output_rate, cached_input_rate
ORDER BY logical_model_name COLLATE BINARY, pricing_plan_name COLLATE BINARY,
         pricing_plan_version, usage_accuracy, input_rate, output_rate, cached_input_rate`, invoiceID)
	if err != nil {
		return nil, fmt.Errorf("list invoice lines: %w", err)
	}
	return scanInvoiceLines(rows)
}

func scanInvoiceLines(rows *sql.Rows) ([]InvoiceLine, error) {
	defer rows.Close()
	lines := make([]InvoiceLine, 0)
	for rows.Next() {
		var line InvoiceLine
		var cachedRate sql.NullInt64
		if err := rows.Scan(
			&line.LogicalModelID, &line.LogicalModelName, &line.PricingVersionID,
			&line.PricingPlanName, &line.PricingPlanVersion, &line.UsageAccuracy,
			&line.RequestCount, &line.InputTokens, &line.OutputTokens, &line.TotalTokens,
			&line.CachedInputTokens, &cachedRate, &line.CachedInputAmount,
			&line.InputRate, &line.OutputRate,
			&line.InputAmount, &line.OutputAmount, &line.TotalAmount,
		); err != nil {
			return nil, fmt.Errorf("scan invoice line: %w", err)
		}
		if cachedRate.Valid {
			value := cachedRate.Int64
			line.CachedInputRate = &value
		}
		lines = append(lines, line)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate invoice lines: %w", err)
	}
	return lines, nil
}

// PreviewInvoice includes previously invoiced charges. It never reserves
// ledger rows, allocates an invoice ID, or mutates historical invoices.
func (r *Repository) PreviewInvoice(ctx context.Context, input GenerateInvoiceInput) (Invoice, error) {
	if !validInvoiceInput(input) || input.PeriodEnd > r.now().UnixMilli() {
		return Invoice{}, ErrInvalidInput
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Invoice{}, err
	}
	defer tx.Rollback()
	result := Invoice{Status: "preview", APIKeyID: input.APIKeyID, Currency: input.Currency, PeriodStart: input.PeriodStart, PeriodEnd: input.PeriodEnd}
	var publicID, prefix string
	err = tx.QueryRowContext(ctx, `SELECT name,public_id,issued_prefix FROM api_keys WHERE id=?`, input.APIKeyID).Scan(&result.APIKeyName, &publicID, &prefix)
	if errors.Is(err, sql.ErrNoRows) {
		return Invoice{}, ErrNotFound
	}
	if err != nil {
		return Invoice{}, err
	}
	result.APIKeyPrefix, err = apikey.DisplayPrefix(publicID, prefix)
	if err != nil {
		return Invoice{}, err
	}
	rows, err := tx.QueryContext(ctx, `
 SELECT b.logical_model_id,m.name,b.pricing_version_id,p.name,v.version,b.usage_accuracy,
 COUNT(*),SUM(b.input_tokens),SUM(b.output_tokens),SUM(b.total_tokens),
 SUM(b.cached_input_tokens),b.cached_input_rate,SUM(b.cached_input_amount),
 b.input_rate,b.output_rate,SUM(b.input_amount),SUM(b.output_amount),SUM(b.total_amount)
 FROM billing_ledger b
 JOIN logical_models m ON m.id=b.logical_model_id
 JOIN pricing_versions v ON v.id=b.pricing_version_id
 JOIN pricing_plans p ON p.id=v.plan_id
 WHERE b.api_key_id=? AND b.currency=? AND b.priced_at>=? AND b.priced_at<?
 GROUP BY b.logical_model_id,b.pricing_version_id,b.usage_accuracy,b.input_rate,b.output_rate,b.cached_input_rate
 ORDER BY m.name,p.name,v.version,b.usage_accuracy,b.input_rate,b.output_rate,b.cached_input_rate`,
		input.APIKeyID, input.Currency, input.PeriodStart, input.PeriodEnd)
	if err != nil {
		return Invoice{}, err
	}
	result.Lines, err = scanInvoiceLines(rows)
	if err != nil {
		return Invoice{}, err
	}
	for _, l := range result.Lines {
		// JSON consumers use safe integers for sums and monetary microunits.
		const maxSafe = 1<<53 - 1
		if l.TotalAmount > maxSafe-result.TotalAmount || l.TotalTokens > maxSafe-result.TotalTokens {
			return Invoice{}, ErrInvalidInput
		}
		result.RequestCount += l.RequestCount
		result.InputTokens += l.InputTokens
		result.CachedInputTokens += l.CachedInputTokens
		result.OutputTokens += l.OutputTokens
		result.TotalTokens += l.TotalTokens
		result.InputAmount += l.InputAmount
		result.OutputAmount += l.OutputAmount
		result.TotalAmount += l.TotalAmount
	}
	result.NetAmount = result.TotalAmount
	return result, tx.Commit()
}
