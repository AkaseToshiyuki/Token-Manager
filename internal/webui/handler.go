// Package webui serves the embedded TokenManager management application.
package webui

import (
	"bytes"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"time"
)

// Handler returns an immutable-assets, SPA-aware HTTP handler.
func Handler() http.Handler {
	assets, err := fs.Sub(embeddedAssets, embeddedRoot)
	if err != nil {
		panic("webui: embedded asset root is missing: " + err.Error())
	}
	return &handler{assets: assets}
}

type handler struct {
	assets fs.FS
}

func (h *handler) ServeHTTP(response http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet && request.Method != http.MethodHead {
		response.Header().Set("Allow", "GET, HEAD")
		http.Error(response, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	setSecurityHeaders(response.Header())
	requested := strings.TrimPrefix(path.Clean("/"+request.URL.Path), "/")
	if requested == "." || requested == "" {
		requested = "index.html"
	}
	if strings.HasPrefix(requested, "api/") {
		http.NotFound(response, request)
		return
	}

	info, err := fs.Stat(h.assets, requested)
	if err != nil || info.IsDir() {
		requested = "index.html"
	}
	contents, err := fs.ReadFile(h.assets, requested)
	if err != nil {
		http.Error(response, "management UI unavailable", http.StatusServiceUnavailable)
		return
	}

	if requested == "index.html" {
		response.Header().Set("Cache-Control", "no-store")
	} else {
		response.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	}
	http.ServeContent(response, request, requested, time.Time{}, bytes.NewReader(contents))
}

func setSecurityHeaders(header http.Header) {
	header.Set("Content-Security-Policy", "default-src 'self'; connect-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; font-src 'self'; object-src 'none'; base-uri 'self'; frame-ancestors 'none'")
	header.Set("Referrer-Policy", "no-referrer")
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("X-Frame-Options", "DENY")
}
