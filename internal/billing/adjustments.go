package billing

import (
	"context"
	"strings"
	"unicode"
)

type Adjustment struct {
	OperationID string `json:"operation_id"`
	Sequence    int    `json:"sequence"`
	Kind        string `json:"kind"`
	Amount      int64  `json:"amount_micros"`
	Reason      string `json:"reason"`
	Actor       string `json:"actor_admin_id"`
	CreatedAt   int64  `json:"created_at"`
}

type AdjustmentInput struct {
	OperationID   string `json:"operation_id"`
	ExpectedCount *int   `json:"expected_count"`
	Kind          string `json:"kind"`
	Amount        int64  `json:"amount_micros"`
	Reason        string `json:"reason"`
}

func (r *Repository) AdjustInvoice(ctx context.Context, id string, in AdjustmentInput) (Invoice, error) {
	meta, err := requiredAuditMetadata(ctx)
	if err != nil {
		return Invoice{}, err
	}
	const maxAmount = int64(9_000_000_000_000_000)
	if !validID(id) || !validID(in.OperationID) || in.ExpectedCount == nil || *in.ExpectedCount < 0 || in.Amount < -maxAmount || in.Amount > maxAmount || in.Kind != "adjust" && in.Kind != "void" || (in.Kind == "void") != (in.Amount == 0) || len(in.Reason) == 0 || len(in.Reason) > 240 || strings.TrimSpace(in.Reason) != in.Reason || strings.IndexFunc(in.Reason, unicode.IsControl) >= 0 {
		return Invoice{}, ErrInvalidInput
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return Invoice{}, err
	}
	defer tx.Rollback()
	invoice, err := readInvoice(ctx, tx, "id=?", id)
	if err != nil {
		return Invoice{}, err
	}
	for _, a := range invoice.Adjustments {
		if a.OperationID == in.OperationID {
			if a.Kind == in.Kind && a.Reason == in.Reason && (in.Kind == "void" || in.Amount == a.Amount) && a.Sequence == *in.ExpectedCount+1 {
				return invoice, nil
			}
			return Invoice{}, ErrConflict
		}
	}
	if invoice.Voided || invoice.Status != InvoiceStatusFinalized {
		return Invoice{}, ErrConflict
	}
	if *in.ExpectedCount != invoice.AdjustmentCount {
		return Invoice{}, ErrRevisionConflict
	}
	amount := in.Amount
	if in.Kind == "void" {
		amount = -invoice.NetAmount
	}
	if amount < -invoice.NetAmount || amount > maxAmount-invoice.NetAmount {
		return Invoice{}, ErrInvalidInput
	}
	now := r.now().UnixMilli()
	_, err = tx.ExecContext(ctx, `INSERT INTO invoice_adjustments(invoice_id,operation_id,sequence,kind,amount,reason,actor_admin_id,created_at) VALUES(?,?,?,?,?,?,?,?)`, id, in.OperationID, *in.ExpectedCount+1, in.Kind, amount, in.Reason, meta.ActorAdminID, now)
	if err != nil {
		return Invoice{}, err
	}
	if err = appendAudit(ctx, tx, meta, "invoice."+in.Kind, "invoice", id, now, map[string]any{"operation_id": in.OperationID, "amount_micros": amount}); err != nil {
		return Invoice{}, err
	}
	invoice, err = readInvoice(ctx, tx, "id=?", id)
	if err != nil {
		return Invoice{}, err
	}
	return invoice, tx.Commit()
}

func adjustments(ctx context.Context, q invoiceQueryer, id string) ([]Adjustment, error) {
	rows, err := q.QueryContext(ctx, `SELECT operation_id,sequence,kind,amount,reason,actor_admin_id,created_at FROM invoice_adjustments WHERE invoice_id=? ORDER BY sequence`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []Adjustment
	for rows.Next() {
		var a Adjustment
		if err = rows.Scan(&a.OperationID, &a.Sequence, &a.Kind, &a.Amount, &a.Reason, &a.Actor, &a.CreatedAt); err != nil {
			return nil, err
		}
		result = append(result, a)
	}
	return result, rows.Err()
}
