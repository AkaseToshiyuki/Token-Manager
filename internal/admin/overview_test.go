package admin

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/AkaseToshiyuki/TokenManager/internal/metering"
)

func TestOverviewRequiresOwnerAndExposesOnlyAggregates(t *testing.T) {
	f := newUsageHTTPFixture(t)
	defer f.database.Close()
	path := "/api/admin/v1/overview"
	unauthorized := serve(t, f.handler, http.MethodGet, path, "", nil)
	assertErrorCode(t, unauthorized, http.StatusUnauthorized, "unauthorized")
	keyOnly := serve(t, f.handler, http.MethodGet, path, "", map[string]string{"Authorization": "Bearer test-inference-credential"})
	assertErrorCode(t, keyOnly, http.StatusUnauthorized, "unauthorized")
	response := serve(t, f.handler, http.MethodGet, path, "", nil, f.session)
	if response.Code != 200 || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("status/headers: %d %v", response.Code, response.Header())
	}
	var result metering.Overview
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Backends != 1 || result.HealthyBackends != 0 || result.LogicalModels != 1 || result.ActiveKeys != 1 || result.UnresolvedIncidents != 0 || result.Usage.TotalTokens != 7 || result.Usage.Requests != 1 {
		t.Fatalf("unexpected overview: %+v", result)
	}
	for _, secret := range []string{"AbCdEfGhIjKlMnOp", "http://127.0.0.1:8000", "backend-usage", "key-usage", "Internal Backend"} {
		if strings.Contains(response.Body.String(), secret) {
			t.Fatalf("overview leaked %q", secret)
		}
	}
	invalid := serve(t, f.handler, http.MethodGet, path+"?from=1", "", nil, f.session)
	assertErrorCode(t, invalid, http.StatusBadRequest, "validation_failed")
	wrongMethod := serve(t, f.handler, http.MethodPost, path, "", nil, f.session)
	assertErrorCode(t, wrongMethod, http.StatusMethodNotAllowed, "method_not_allowed")
}
