package server

import (
	"net/http"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
)

type metricsHandler interface {
	ServeMetrics(http.ResponseWriter, *http.Request, apikey.Principal)
}

func registerMetrics(mux *http.ServeMux, auth InferenceAuthenticator, scope apikey.Scope, service any) {
	handler := requireBearerScope(auth, scope, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reader, ok := service.(metricsHandler)
		if !ok {
			http.Error(w, "Metrics unavailable", http.StatusServiceUnavailable)
			return
		}
		reader.ServeMetrics(w, r, r.Context().Value(inferencePrincipalKey{}).(apikey.Principal))
	}))
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if keys := r.Header.Values("X-Api-Key"); len(keys) > 0 {
			if scope != apikey.ScopeClaude || len(keys) != 1 || len(r.Header.Values("Authorization")) != 0 {
				writeInvalidAPIKey(w)
				return
			}
			r = r.Clone(r.Context())
			r.Header.Set("Authorization", "Bearer "+keys[0])
			r.Header.Del("X-Api-Key")
		}
		handler.ServeHTTP(w, r)
	})
}
