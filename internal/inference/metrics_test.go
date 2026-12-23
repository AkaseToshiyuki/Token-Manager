package inference

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	"github.com/AkaseToshiyuki/TokenManager/internal/server"
)

type metricsFixture struct{ *fakeInferenceCatalog }

func (f metricsFixture) MetricsTargets(_ context.Context, grants, shared []string, selected string) ([]catalog.DispatchTarget, error) {
	if len(grants) == 1 && grants[0] == "logical-1" && len(shared) == 1 && shared[0] == "backend-1" && selected != "other" {
		return f.dispatch.Targets, nil
	}
	return nil, nil
}
func TestMetricsListenersRelayExporter(t *testing.T) {
	const body = "# TYPE vllm:example counter\nvllm:example 17\n"
	u := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RequestURI() != "/metrics" || r.Header.Get("Authorization") == "Bearer fixture" || r.Header.Get("X-Api-Key") != "" {
			t.Error("unexpected scrape path or client credential")
		}
		w.Header().Set("Content-Type", "text/plain; version=1.0.0")
		w.Header().Set("Set-Cookie", "private=1")
		w.Write([]byte(body))
	}))
	defer u.Close()
	f := metricsFixture{inferenceCatalogForURL(u.URL)}
	s := &Service{catalog: f, metricsBackendIDs: []string{"backend-1"}}
	for _, h := range []http.Handler{server.NewOpenAIHandler(fixtureAuth{}, nil, s), server.NewAnthropicHandler(fixtureAuth{}, nil, s)} {
		for _, tc := range []struct {
			path, token string
			status      int
		}{{"/metrics", "", 401}, {"/metrics?backend=other", "fixture", 403}, {"/metrics?backend=x&backend=y", "fixture", 400}, {"/metrics", "fixture", 200}} {
			req := httptest.NewRequest("GET", tc.path, nil)
			if tc.token != "" {
				req.Header.Set("Authorization", "Bearer "+tc.token)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != tc.status {
				t.Fatalf("%s %d %s", tc.path, w.Code, w.Body)
			}
			if w.Code == 200 && (w.Body.String() != body || w.Header().Get("Set-Cookie") != "" || w.Header().Get("Content-Type") != "text/plain; version=1.0.0") {
				t.Error("incorrect response")
			}
		}
	}
}
