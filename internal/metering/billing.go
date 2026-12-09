package metering

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/big"
)

// rateDenominator 把费率换算为 microunits 金额：rate 语义为“纳单位/Token”，
// 1000 纳单位 = 1 微单位。
const rateDenominator = int64(1_000)

type billingPrice struct {
	AssignmentID     string
	PricingVersionID string
	Currency         string
	AllowEstimated   bool
	InputRate        int64
	OutputRate       int64
	// CachedInputRate 是缓存命中输入的有效费率（已按
	// pmr.cached_input_rate → pv.default_cached_input_rate → input_rate 回落）。
	CachedInputRate int64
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
	cached := min(usage.CachedInputTokens, usage.InputTokens)
	miss := usage.InputTokens - cached
	inputAmount, err := blendedInputAmount(miss, price.InputRate, cached, price.CachedInputRate)
	if err != nil {
		return err
	}
	cachedAmount, err := roundedTokenAmount(cached, price.CachedInputRate)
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
    input_rate, output_rate, input_amount, output_amount, total_amount, priced_at,
    cached_input_tokens, cached_input_rate, cached_input_amount
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		requestID, request.apiKeyID, request.logicalModelID, price.PricingVersionID, price.AssignmentID,
		price.Currency, usage.Accuracy, usage.InputTokens, usage.OutputTokens, usage.InputTokens+usage.OutputTokens,
		price.InputRate, price.OutputRate, inputAmount, outputAmount, inputAmount+outputAmount, pricedAt,
		cached, price.CachedInputRate, cachedAmount,
	)
	if err != nil {
		return fmt.Errorf("insert billing ledger: %w", err)
	}
	return nil
}

const maximumBillingAmount = int64(9_000_000_000_000_000)

// maximumRate 为费率 CHECK 上界（纳单位/Token），新口径下等价 1000 元/Token。
const maximumRate = int64(1_000_000_000_000)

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
       COALESCE(pmr.output_rate, pv.default_output_rate),
       COALESCE(pmr.cached_input_rate, pv.default_cached_input_rate,
                COALESCE(pmr.input_rate, pv.default_input_rate))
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
		&value.InputRate, &value.OutputRate, &value.CachedInputRate,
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

// roundedTokenAmount 计算 round_half_up(tokens*rate/rateDenominator) 的
// microunits 金额，保持整数运算与溢出防护。
func roundedTokenAmount(tokens, rate int64) (int64, error) {
	if tokens < 0 || tokens > MaximumMeteredTokens || rate < 0 || rate > maximumRate {
		return 0, ErrInvalidInput
	}
	return roundedAmount(new(big.Int).Mul(big.NewInt(tokens), big.NewInt(rate)))
}

// roundedAmount 把合成的分子（tokens*rate 累加和）按 half-up 除以
// rateDenominator，得到 microunits 金额；越界返回 ErrInvalidInput。
func roundedAmount(numerator *big.Int) (int64, error) {
	numerator.Add(numerator, big.NewInt(rateDenominator/2))
	numerator.Quo(numerator, big.NewInt(rateDenominator))
	if !numerator.IsInt64() || numerator.Sign() < 0 || numerator.Int64() > maximumBillingAmount {
		return 0, ErrInvalidInput
	}
	return numerator.Int64(), nil
}

// blendedInputAmount 对“未命中×输入价 + 命中×缓存价”的合成分子做单次
// half-up 取整（单次取整口径：不先分别取整再相加）。
func blendedInputAmount(missTokens, inputRate, cachedTokens, cachedRate int64) (int64, error) {
	if missTokens < 0 || missTokens > MaximumMeteredTokens ||
		cachedTokens < 0 || cachedTokens > MaximumMeteredTokens ||
		inputRate < 0 || inputRate > maximumRate ||
		cachedRate < 0 || cachedRate > maximumRate {
		return 0, ErrInvalidInput
	}
	numerator := new(big.Int).Mul(big.NewInt(missTokens), big.NewInt(inputRate))
	numerator.Add(numerator, new(big.Int).Mul(big.NewInt(cachedTokens), big.NewInt(cachedRate)))
	return roundedAmount(numerator)
}
