package server

import (
	"context"
	"net/http"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
)

type queueAuthKey struct{}

// RecheckQueued reuses only the credential on the original inbound request.
// The broker never holds the credential. Policy changes require a fresh request.
func RecheckQueued(ctx context.Context, r *http.Request, original apikey.Principal) bool {
	auth, ok := r.Context().Value(queueAuthKey{}).(InferenceAuthenticator)
	if !ok {
		return original.AuthenticatedAt == 0
	}
	raw, ok := openAIBearerCredential(r.Header)
	if !ok {
		raw = []byte(r.Header.Get("x-api-key"))
	}
	defer clear(raw)
	p, err := auth.Authenticate(ctx, raw)
	return err == nil && p.APIKeyID == original.APIKeyID && p.Revision == original.Revision
}

type queueReader interface {
	ServeQueue(http.ResponseWriter, apikey.Principal, string)
}

func queueHandler(service any, protocol string, key any) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		q, ok := service.(queueReader)
		p, authenticated := r.Context().Value(key).(apikey.Principal)
		if !ok || !authenticated {
			http.Error(w, "Queue unavailable", 503)
			return
		}
		q.ServeQueue(w, p, protocol)
	})
}
