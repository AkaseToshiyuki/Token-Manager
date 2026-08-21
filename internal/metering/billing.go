package metering

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/big"
)

const rateDenominator = int64(1_000_000)

type billingPrice struct {
	AssignmentID     string
	PricingVersionID string
	Currency         string
	AllowEstimated   bool
	InputRate        int64
	OutputRate       int64
}

func insertBillingLedger(
	ctx context.Context,
	tx *sql.Tx,
	requestID string,
	request requestState,
	usage Usage,
	pricedAt int64,
) error {
	price, found, err := billingPriceAt(ctx, tx, request.apiKeyID, request.logicalModelID, request.acceptedAt)
	if err != nil || !found {
		return err
	}
	if usage.Accuracy == UsageEstimated && !price.AllowEstimated {
		return nil
	}
	inputAmount, err := roundedTokenAmount(usage.InputTokens, price.InputRate)
	if err != nil {
		return err
	}
	outputAmount, err := roundedTokenAmount(usage.OutputTokens, price.OutputRate)
	if err != nil || inputAmount > maximumBillingAmount-outputAmount {
		return ErrInvalidInput
	}
	_, err = tx.ExecContext(ctx, `
INSERT INTO billing_ledger(
    request_id, api_key_id, logical_model_id, pricing_version_id, price_assignment_id,
    currency, usage_accuracy, input_tokens, output_tokens, total_tokens,
    input_rate, output_rate, input_amount, output_amount, total_amount, priced_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		requestID, request.apiKeyID, request.logicalModelID, price.PricingVersionID, price.AssignmentID,
		price.Currency, usage.Accuracy, usage.InputTokens, usage.OutputTokens, usage.InputTokens+usage.OutputTokens,
		price.InputRate, price.OutputRate, inputAmount, outputAmount, inputAmount+outputAmount, pricedAt,
	)
	if err != nil {
		return fmt.Errorf("insert billing ledger: %w", err)
	}
	return nil
}

const maximumBillingAmount = int64(9_000_000_000_000_000)

func billingPriceAt(
	ctx context.Context,
	tx *sql.Tx,
	apiKeyID string,
	logicalModelID string,
	acceptedAt int64,
) (billingPrice, bool, error) {
	var value billingPrice
	var allowEstimated int
	err := tx.QueryRowContext(ctx, `
SELECT pa.id, pv.id, pp.currency, pv.allow_estimated,
       COALESCE(pmr.input_rate, pv.default_input_rate),
       COALESCE(pmr.output_rate, pv.default_output_rate)
FROM price_assignments pa
JOIN pricing_versions pv ON pv.id = pa.pricing_version_id
JOIN pricing_plans pp ON pp.id = pv.plan_id
LEFT JOIN pricing_model_rates pmr
  ON pmr.pricing_version_id = pv.id AND pmr.logical_model_id = ?
WHERE pa.api_key_id = ?
  AND pa.valid_from <= ?
  AND (pa.valid_until IS NULL OR ? < pa.valid_until)
ORDER BY pa.valid_from DESC, pa.id DESC
LIMIT 1`, logicalModelID, apiKeyID, acceptedAt, acceptedAt).Scan(
		&value.AssignmentID, &value.PricingVersionID, &value.Currency, &allowEstimated,
		&value.InputRate, &value.OutputRate,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return billingPrice{}, false, nil
	}
	if err != nil {
		return billingPrice{}, false, fmt.Errorf("read billing price snapshot: %w", err)
	}
	value.AllowEstimated = allowEstimated == 1
	return value, true, nil
}

func roundedTokenAmount(tokens, rate int64) (int64, error) {
	if tokens < 0 || tokens > maximumMeteredTokens || rate < 0 || rate > 1_000_000_000_000 {
		return 0, ErrInvalidInput
	}
	product := new(big.Int).Mul(big.NewInt(tokens), big.NewInt(rate))
	product.Add(product, big.NewInt(rateDenominator/2))
	product.Quo(product, big.NewInt(rateDenominator))
	if !product.IsInt64() || product.Sign() < 0 || product.Int64() > maximumBillingAmount {
		return 0, ErrInvalidInput
	}
	return product.Int64(), nil
}
