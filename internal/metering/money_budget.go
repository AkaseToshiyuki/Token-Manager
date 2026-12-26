package metering

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

var ErrMoneyBudget = errors.New("monthly monetary budget exceeded")

func reserveMoney(ctx context.Context, tx *sql.Tx, input BeginRequestInput, id string, accepted time.Time) error {
	var configured bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM money_budgets WHERE api_key_id=? AND limit_micros IS NOT NULL)`, input.APIKeyID).Scan(&configured); err != nil || !configured {
		return err
	}
	p, found, err := billingPriceAt(ctx, tx, input.APIKeyID, input.LogicalModelID, accepted.UnixMilli())
	if err != nil || !found {
		return err
	}
	rate := max(p.InputRate, p.OutputRate, p.CachedInputRate)
	if rate == 0 {
		return nil
	}
	month := accepted.Format("2006-01")
	var limit, spent, held int64
	err = tx.QueryRowContext(ctx, `SELECT limit_micros,COALESCE((SELECT spent FROM money_month_usage WHERE api_key_id=b.api_key_id AND currency=b.currency AND month=?),0), (SELECT COALESCE(SUM(amount),0) FROM money_holds WHERE api_key_id=b.api_key_id AND currency=b.currency AND month=?) FROM money_budgets b WHERE api_key_id=? AND currency=? AND limit_micros IS NOT NULL`, month, month, input.APIKeyID, p.Currency).Scan(&limit, &spent, &held)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	// hold 与结算金额同为 microunits：费率现为“纳单位/Token”，除以 1000 换算。
	amount, err := roundedTokenAmount(max(input.QuotaReservedTokens, 1), rate)
	if err != nil {
		return ErrMoneyBudget
	}
	amount = max(amount, 1)
	if amount > limit-spent-held {
		return ErrMoneyBudget
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO money_holds VALUES(?,?,?,?,?)`, id, input.APIKeyID, p.Currency, month, amount)
	return err
}
