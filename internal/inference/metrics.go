package inference

import (
	"context"
	"errors"
	"mime"
	"net/http"
	"net/url"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	"github.com/AkaseToshiyuki/TokenManager/internal/provider"
	"github.com/AkaseToshiyuki/TokenManager/internal/upstreamhttp"
)

type metricsCatalog interface {
	MetricsTargets(context.Context, []string, []string, string) ([]catalog.DispatchTarget, error)
}

func (s *Service) ServeMetrics(w http.ResponseWriter, r *http.Request, p apikey.Principal) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	id := q.Get("backend")
	if err != nil || len(q) > 0 && (len(q) != 1 || len(q["backend"]) != 1 || len(id) == 0 || len(id) > 128) {
		http.Error(w, "Invalid backend selector", http.StatusBadRequest)
		return
	}
	c, ok := s.catalog.(metricsCatalog)
	if !ok {
		http.Error(w, "Metrics unavailable", http.StatusServiceUnavailable)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	targets, err := c.MetricsTargets(ctx, p.ModelGrants, s.metricsBackendIDs, id)
	switch {
	case err != nil:
		http.Error(w, "Metrics unavailable", http.StatusServiceUnavailable)
		return
	case len(targets) == 0:
		http.Error(w, "No authorized exporter", http.StatusForbidden)
		return
	case len(targets) > 1:
		http.Error(w, "Select one exporter with ?backend=<backend ID>", http.StatusConflict)
		return
	}
	t := targets[0]
	var result upstreamhttp.Response
	err = s.catalog.WithEnabledCredentialAtRevision(ctx, t.BackendID, t.BackendRevision, func(kind catalog.CredentialType, key []byte) error {
		client, err := upstreamhttp.New(ctx, t.BaseURL, upstreamhttp.Options{AdditionalAllowedCIDRs: s.additional, Resolver: s.resolver, DialContext: s.dial})
		if err != nil {
			return err
		}
		defer client.CloseIdleConnections()
		if kind != catalog.CredentialBearer {
			key = nil
		}
		result, err = client.Get(ctx, upstreamhttp.Request{Path: "/metrics", BearerToken: key, MaxBodyBytes: provider.MaxModelsBodyBytes})
		return err
	})
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		http.Error(w, "Exporter timed out", http.StatusGatewayTimeout)
		return
	}
	contentType := result.Header.Get("Content-Type")
	media, _, parseErr := mime.ParseMediaType(contentType)
	if err != nil || result.StatusCode != 200 || parseErr != nil || media != "text/plain" && media != "application/openmetrics-text" {
		http.Error(w, "Exporter unavailable", http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Write(result.Body)
}
