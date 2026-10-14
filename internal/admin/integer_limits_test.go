package admin

import (
	"encoding/json"
	"math"
	"testing"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
)

func TestLegacyManagementIntegersRemainExactOnWire(t *testing.T) {
	maximum := int64(math.MaxInt64)
	safe := apikey.MaximumManagementInteger
	resource := apikey.Resource{Limits: apikey.Limits{MaxConcurrency: &safe, MonthlyTokenLimit: &maximum}, ExpiresAt: &maximum}
	document, err := json.Marshal(apiKeyResponse(resource))
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Limits struct {
			MaxConcurrency    int64  `json:"max_concurrency"`
			MonthlyTokenLimit string `json:"monthly_token_limit"`
		} `json:"limits"`
		ExpiresAt string `json:"expires_at"`
	}
	if err := json.Unmarshal(document, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Limits.MaxConcurrency != safe || decoded.Limits.MonthlyTokenLimit != "9223372036854775807" || decoded.ExpiresAt != "9223372036854775807" {
		t.Fatal("integer lost precision")
	}
}
