package billing

import (
	"context"
	"database/sql"
	"errors"
)

type MoneyBudget struct {
	APIKeyID string `json:"api_key_id"`
	Currency string `json:"currency"`
	Revision int64  `json:"revision"`
	Limit    *int64 `json:"limit_micros"`
	Spent    int64  `json:"spent_micros"`
	Held     int64  `json:"held_micros"`
}

func (r *Repository) MoneyBudget(ctx context.Context, key, currency string) (MoneyBudget, error) {
	b := MoneyBudget{APIKeyID: key, Currency: currency}
	if !validID(key) || !validCurrency(currency) {
		return b, ErrInvalidInput
	}
	month := r.now().UTC().Format("2006-01")
	err := r.db.QueryRowContext(ctx, `SELECT COALESCE(b.revision,0),b.limit_micros,COALESCE(u.spent,0),(SELECT COALESCE(SUM(amount),0) FROM money_holds WHERE api_key_id=k.id AND currency=? AND month=?) FROM api_keys k LEFT JOIN money_budgets b ON b.api_key_id=k.id AND b.currency=? LEFT JOIN money_month_usage u ON u.api_key_id=k.id AND u.currency=? AND u.month=? WHERE k.id=?`, currency, month, currency, currency, month, key).Scan(&b.Revision, &b.Limit, &b.Spent, &b.Held)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return b, err
}
func (r *Repository) SaveMoneyBudget(ctx context.Context, b MoneyBudget) (MoneyBudget, error) {
	m, err := requiredAuditMetadata(ctx)
	if err != nil {
		return b, err
	}
	if !validID(b.APIKeyID) || !validCurrency(b.Currency) || b.Revision < 0 || b.Limit != nil && (*b.Limit < 0 || *b.Limit > 9_000_000_000_000_000) {
		return b, ErrInvalidInput
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return b, err
	}
	defer tx.Rollback()
	var change sql.Result
	if b.Revision == 0 {
		change, err = tx.ExecContext(ctx, `INSERT INTO money_budgets SELECT id,?,?,1 FROM api_keys WHERE id=? ON CONFLICT DO NOTHING`, b.Currency, b.Limit, b.APIKeyID)
	} else {
		change, err = tx.ExecContext(ctx, `UPDATE money_budgets SET limit_micros=?,revision=revision+1 WHERE api_key_id=? AND currency=? AND revision=?`, b.Limit, b.APIKeyID, b.Currency, b.Revision)
	}
	if err != nil {
		return b, err
	}
	if n, _ := change.RowsAffected(); n != 1 {
		return b, ErrRevisionConflict
	}
	if b.Limit != nil {
		var active bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM logical_requests WHERE api_key_id=? AND status IN ('queued','dispatched','streaming') AND NOT EXISTS(SELECT 1 FROM money_holds WHERE request_id=logical_requests.id))`, b.APIKeyID).Scan(&active)
		if err != nil {
			return b, err
		}
		if active {
			return b, ErrConflict
		}
	}
	if err = appendAudit(ctx, tx, m, "budget.update", "api_key", b.APIKeyID, r.now().UnixMilli(), map[string]any{"currency": b.Currency, "limit_micros": b.Limit, "revision": b.Revision + 1}); err != nil {
		return b, err
	}
	if err = tx.Commit(); err != nil {
		return b, err
	}
	return r.MoneyBudget(ctx, b.APIKeyID, b.Currency)
}
