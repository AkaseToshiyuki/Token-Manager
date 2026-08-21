package webui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHandlerServesIndexAndSPAFallback(t *testing.T) {
	for _, requestPath := range []string{"/", "/models/not-yet-a-real-route"} {
		response := httptest.NewRecorder()
		Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, requestPath, nil))
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", requestPath, response.Code)
		}
		if !strings.Contains(response.Body.String(), "TokenManager") {
			t.Fatalf("GET %s did not serve the management shell", requestPath)
		}
		if got := response.Header().Get("Content-Security-Policy"); got == "" {
			t.Fatalf("GET %s missing CSP", requestPath)
		}
	}
}

func TestHandlerDoesNotHideMissingAdminAPI(t *testing.T) {
	response := httptest.NewRecorder()
	Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/admin/v1/missing", nil))
	if response.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", response.Code)
	}
}

func TestHandlerRejectsWrites(t *testing.T) {
	response := httptest.NewRecorder()
	Handler().ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/", nil))
	if response.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", response.Code)
	}
}
