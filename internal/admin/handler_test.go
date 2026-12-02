package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/auth"
	"github.com/AkaseToshiyuki/TokenManager/internal/server"
	"github.com/AkaseToshiyuki/TokenManager/internal/store"
)

func TestSetupLoginSessionAndCSRFSafeLogoutContract(t *testing.T) {
	handler, database, tokenPath := newTestHandler(t, 64<<10)
	defer database.Close()

	status := serve(t, handler, http.MethodGet, "/api/admin/v1/setup/status", "", nil)
	if status.Code != http.StatusOK || !strings.Contains(status.Body.String(), `"required":true`) || !strings.Contains(status.Body.String(), `"state":"uninitialized"`) {
		t.Fatalf("initial status = %d %s", status.Code, status.Body.String())
	}
	tokenBytes, err := os.ReadFile(tokenPath)
	if err != nil {
		t.Fatal(err)
	}
	setup := serve(t, handler, http.MethodPost, "/api/admin/v1/setup/admin", `{
        "setup_token":`+quoteJSON(strings.TrimSpace(string(tokenBytes)))+`,
        "username":"owner","display_name":"Primary Owner",
        "password":"correct horse battery staple"
    }`, map[string]string{"Content-Type": "application/json"})
	if setup.Code != http.StatusCreated {
		t.Fatalf("setup = %d %s", setup.Code, setup.Body.String())
	}
	var payload struct {
		Authenticated bool      `json:"authenticated"`
		User          auth.User `json:"user"`
	}
	if err := json.Unmarshal(setup.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if !payload.Authenticated || payload.User.Username != "owner" || payload.User.DisplayName != "Primary Owner" || payload.User.Role != "owner" || payload.User.ID == "" {
		t.Fatalf("unexpected setup payload: %+v", payload)
	}
	sessionCookie, csrfCookie := responseCredentials(t, setup.Result())
	if !sessionCookie.HttpOnly || sessionCookie.Path != "/api/admin/v1" || sessionCookie.SameSite != http.SameSiteStrictMode {
		t.Fatalf("unsafe session cookie: %+v", sessionCookie)
	}
	if csrfCookie.HttpOnly || csrfCookie.Path != "/" || csrfCookie.SameSite != http.SameSiteStrictMode {
		t.Fatalf("unsafe/unreadable CSRF cookie: %+v", csrfCookie)
	}

	active := serve(t, handler, http.MethodGet, "/api/admin/v1/setup/status", "", nil)
	if active.Code != http.StatusOK || !strings.Contains(active.Body.String(), `"required":false`) || !strings.Contains(active.Body.String(), `"state":"active"`) {
		t.Fatalf("active status = %d %s", active.Code, active.Body.String())
	}
	repeated := serve(t, handler, http.MethodPost, "/api/admin/v1/setup/admin", `{"setup_token":"invalid","username":"other","password":"another secure password"}`, map[string]string{"Content-Type": "application/json"})
	assertErrorCode(t, repeated, http.StatusGone, "setup_complete")

	session := serve(t, handler, http.MethodGet, "/api/admin/v1/auth/session", "", nil, sessionCookie)
	if session.Code != http.StatusOK || !strings.Contains(session.Body.String(), `"authenticated":true`) {
		t.Fatalf("session = %d %s", session.Code, session.Body.String())
	}
	duplicateSession := serve(t, handler, http.MethodGet, "/api/admin/v1/auth/session", "", nil,
		sessionCookie, &http.Cookie{Name: SessionCookieName, Value: "ambiguous"})
	assertErrorCode(t, duplicateSession, http.StatusUnauthorized, "unauthorized")
	missingCSRF := serve(t, handler, http.MethodPost, "/api/admin/v1/auth/logout", `{}`, map[string]string{"Content-Type": "application/json"}, sessionCookie, csrfCookie)
	assertErrorCode(t, missingCSRF, http.StatusForbidden, "csrf_invalid")
	duplicateCSRF := serve(t, handler, http.MethodPost, "/api/admin/v1/auth/logout", `{}`, map[string]string{
		"Content-Type": "application/json", CSRFHeaderName: csrfCookie.Value,
	}, sessionCookie, csrfCookie, &http.Cookie{Name: CSRFCookieName, Value: "ambiguous"})
	assertErrorCode(t, duplicateCSRF, http.StatusForbidden, "csrf_invalid")

	crossSite := serve(t, handler, http.MethodPost, "/api/admin/v1/auth/logout", `{}`, map[string]string{
		"Content-Type": "application/json", CSRFHeaderName: csrfCookie.Value,
		"Origin": "http://evil.test", "Sec-Fetch-Site": "cross-site",
	}, sessionCookie, csrfCookie)
	assertErrorCode(t, crossSite, http.StatusForbidden, "csrf_invalid")

	logout := serve(t, handler, http.MethodPost, "/api/admin/v1/auth/logout", `{}`, map[string]string{
		"Content-Type": "application/json", CSRFHeaderName: csrfCookie.Value,
		"Origin": "http://tokenmanager.test", "Sec-Fetch-Site": "same-origin",
	}, sessionCookie, csrfCookie)
	if logout.Code != http.StatusNoContent || logout.Body.Len() != 0 {
		t.Fatalf("logout = %d %q, want 204 empty", logout.Code, logout.Body.String())
	}
	revoked := serve(t, handler, http.MethodGet, "/api/admin/v1/auth/session", "", nil, sessionCookie)
	assertErrorCode(t, revoked, http.StatusUnauthorized, "unauthorized")

	login := serve(t, handler, http.MethodPost, "/api/admin/v1/auth/login", `{"username":"owner","password":"correct horse battery staple"}`, map[string]string{"Content-Type": "application/json"})
	if login.Code != http.StatusOK || !strings.Contains(login.Body.String(), `"authenticated":true`) {
		t.Fatalf("login = %d %s", login.Code, login.Body.String())
	}
}

func TestManagementJSONIsStrictAndBounded(t *testing.T) {
	handler, database, _ := newTestHandler(t, 1024)
	defer database.Close()

	unsupported := serve(t, handler, http.MethodPost, "/api/admin/v1/auth/login", `{}`, map[string]string{"Content-Type": "text/plain"})
	assertErrorCode(t, unsupported, http.StatusUnsupportedMediaType, "unsupported_media_type")
	unknown := serve(t, handler, http.MethodPost, "/api/admin/v1/auth/login", `{"username":"owner","password":"wrong-password-value","unexpected":true}`, map[string]string{"Content-Type": "application/json"})
	assertErrorCode(t, unknown, http.StatusBadRequest, "invalid_json")
	multiple := serve(t, handler, http.MethodPost, "/api/admin/v1/auth/login", `{} {}`, map[string]string{"Content-Type": "application/json"})
	assertErrorCode(t, multiple, http.StatusBadRequest, "invalid_json")
	large := serve(t, handler, http.MethodPost, "/api/admin/v1/auth/login", `{"username":"owner","password":"`+strings.Repeat("x", 1100)+`"}`, map[string]string{"Content-Type": "application/json"})
	assertErrorCode(t, large, http.StatusRequestEntityTooLarge, "body_too_large")
	unauthenticated := serve(t, handler, http.MethodGet, "/api/admin/v1/auth/session", "", nil)
	assertErrorCode(t, unauthenticated, http.StatusUnauthorized, "unauthorized")
	wrongMethod := serve(t, handler, http.MethodDelete, "/api/admin/v1/auth/session", "", nil)
	assertErrorCode(t, wrongMethod, http.StatusMethodNotAllowed, "method_not_allowed")
	missing := serve(t, handler, http.MethodGet, "/api/admin/v1/unknown", "", nil)
	assertErrorCode(t, missing, http.StatusNotFound, "not_found")
	crossSiteLogin := serve(t, handler, http.MethodPost, "/api/admin/v1/auth/login", `{"username":"owner","password":"wrong-password-value"}`, map[string]string{
		"Content-Type": "application/json", "Origin": "http://evil.test", "Sec-Fetch-Site": "cross-site",
	})
	assertErrorCode(t, crossSiteLogin, http.StatusForbidden, "csrf_invalid")
}

func TestAuthenticationBusyIsAThrottleResponse(t *testing.T) {
	response := httptest.NewRecorder()
	(&handler{}).writeAuthError(response, auth.ErrAuthenticationBusy)
	assertErrorCode(t, response, http.StatusTooManyRequests, "authentication_busy")
	if response.Header().Get("Retry-After") != "1" {
		t.Fatalf("Retry-After = %q, want 1", response.Header().Get("Retry-After"))
	}
}

func TestSlowManagementBodiesExitBeforeAuthentication(t *testing.T) {
	for _, path := range []string{"/api/admin/v1/setup/admin", "/api/admin/v1/auth/login"} {
		t.Run(path, func(t *testing.T) {
			handler, database, _ := newTestHandler(t, 64<<10)
			defer database.Close()
			finished := make(chan struct{}, 1)
			listener, err := server.New(server.Options{
				Name: "admin-test", Address: "127.0.0.1:0", ReadTimeout: 80 * time.Millisecond,
				Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
				Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					defer func() { finished <- struct{}{} }()
					handler.ServeHTTP(w, r)
				}),
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := listener.Start(context.Background()); err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			connection, err := net.Dial("tcp", listener.Address())
			if err != nil {
				t.Fatal(err)
			}
			defer connection.Close()
			// A complete JSON value without the terminating body is also bounded.
			_, _ = io.WriteString(connection, "POST "+path+" HTTP/1.1\r\nHost: localhost\r\nContent-Type: application/json\r\nTransfer-Encoding: chunked\r\n\r\n2\r\n{}\r\n")
			select {
			case <-finished:
			case <-time.After(2 * time.Second):
				t.Fatal("management decoder waited indefinitely for body EOF")
			}
			var sessions int
			if err := database.DB().QueryRow("SELECT COUNT(*) FROM admin_sessions").Scan(&sessions); err != nil || sessions != 0 {
				t.Fatalf("slow body reached authentication: sessions=%d, %v", sessions, err)
			}
		})
	}
}

func newTestHandler(t *testing.T, maximum int64) (http.Handler, *store.Store, string) {
	t.Helper()
	directory := t.TempDir()
	database, err := store.Open(context.Background(), filepath.Join(directory, "tokenmanager.db"))
	if err != nil {
		t.Fatal(err)
	}
	tokenPath := filepath.Join(directory, "setup-token")
	service, err := auth.New(context.Background(), database.DB(), auth.Config{
		SetupTokenPath: tokenPath, SessionAbsoluteTTL: 2 * time.Hour,
		SessionIdleTTL: 15 * time.Minute, LoginMaxFails: 3,
		LoginBaseDelay: 0, Lockout: time.Minute,
	})
	if err != nil {
		database.Close()
		t.Fatal(err)
	}
	return NewHandler(service, Options{MaxJSONBodyBytes: maximum}), database, tokenPath
}

func serve(t *testing.T, handler http.Handler, method, path, body string, headers map[string]string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(method, "http://tokenmanager.test"+path, bytes.NewBufferString(body))
	for key, value := range headers {
		request.Header.Set(key, value)
	}
	for _, cookie := range cookies {
		request.AddCookie(cookie)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func responseCredentials(t *testing.T, response *http.Response) (*http.Cookie, *http.Cookie) {
	t.Helper()
	var session, csrf *http.Cookie
	for _, cookie := range response.Cookies() {
		switch cookie.Name {
		case SessionCookieName:
			session = cookie
		case CSRFCookieName:
			csrf = cookie
		}
	}
	if session == nil || csrf == nil || session.Value == "" || csrf.Value == "" {
		t.Fatalf("response did not set both credentials: %v", response.Cookies())
	}
	return session, csrf
}

func assertErrorCode(t *testing.T, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if response.Code != status {
		t.Fatalf("status = %d body=%s, want %d", response.Code, response.Body.String(), status)
	}
	var payload struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode error response: %v (%s)", err, response.Body.String())
	}
	if payload.Error.Code != code || payload.Error.Message == "" {
		t.Fatalf("error = %+v, want code %q and message", payload.Error, code)
	}
}

func quoteJSON(value string) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}
