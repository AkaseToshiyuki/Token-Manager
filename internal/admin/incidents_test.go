package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/alerts"
	"github.com/AkaseToshiyuki/TokenManager/internal/auth"
	"github.com/AkaseToshiyuki/TokenManager/internal/store"
)

func TestIncidentManagementAPIListsAndAcknowledges(t *testing.T) {
	directory := t.TempDir()
	database, err := store.Open(context.Background(), filepath.Join(directory, "incidents.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	tokenPath := filepath.Join(directory, "setup-token")
	authService, err := auth.New(context.Background(), database.DB(), auth.Config{
		SetupTokenPath: tokenPath, SessionAbsoluteTTL: time.Hour,
		SessionIdleTTL: 15 * time.Minute, LoginMaxFails: 3, Lockout: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	token, err := os.ReadFile(tokenPath)
	if err != nil {
		t.Fatal(err)
	}
	setup, err := authService.SetupOwner(context.Background(), auth.SetupInput{
		Token: strings.TrimSpace(string(token)), Username: "owner", DisplayName: "Owner",
		Password: "correct horse battery staple",
	}, auth.RequestMeta{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.DB().Exec(`
INSERT INTO backends(id, name, base_url, configured_provider, enabled, revision, created_at, updated_at)
VALUES ('backend-alert', 'Alert Backend', 'http://127.0.0.1:8000', 'auto', 0, 1, 1, 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.DB().Exec(`
INSERT INTO backend_health_events(
    backend_id, previous_health_state, health_state,
    previous_circuit_state, circuit_state, reason_code, observed_at, backend_revision
) VALUES ('backend-alert', 'unknown', 'unhealthy', 'closed', 'open', 'circuit_opened', 100, 1)`); err != nil {
		t.Fatal(err)
	}
	repository, err := alerts.NewRepository(database.DB(),
		alerts.WithClock(func() time.Time { return time.UnixMilli(200) }),
		alerts.WithMasterKey([]byte("0123456789abcdef0123456789abcdef")),
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repository.ReconcileHealthEvents(context.Background(), 100); err != nil {
		t.Fatal(err)
	}
	handler := NewHandler(authService, Options{MaxJSONBodyBytes: 64 << 10, Alerts: repository})
	session := &http.Cookie{Name: SessionCookieName, Value: setup.Session.Token}
	csrf := &http.Cookie{Name: CSRFCookieName, Value: setup.Session.CSRFToken}

	unauthorized := serve(t, handler, http.MethodGet, "/api/admin/v1/incidents", "", nil)
	assertErrorCode(t, unauthorized, http.StatusUnauthorized, "unauthorized")
	listed := serve(t, handler, http.MethodGet, "/api/admin/v1/incidents", "", nil, session)
	if listed.Code != http.StatusOK || listed.Header().Get("Cache-Control") != "no-store" ||
		!strings.Contains(listed.Body.String(), "Alert Backend") || strings.Contains(listed.Body.String(), "127.0.0.1") {
		t.Fatalf("list incidents=%d body=%s", listed.Code, listed.Body.String())
	}
	var envelope struct {
		Items []alerts.Incident `json:"items"`
	}
	if err := json.Unmarshal(listed.Body.Bytes(), &envelope); err != nil || len(envelope.Items) != 1 {
		t.Fatalf("incident envelope=%+v err=%v", envelope, err)
	}
	incident := envelope.Items[0]
	headers := map[string]string{
		"Content-Type": "application/json", CSRFHeaderName: csrf.Value,
		"Origin": "http://tokenmanager.test", "Sec-Fetch-Site": "same-origin",
	}
	missingCSRF := serve(t, handler, http.MethodPost, "/api/admin/v1/incidents/"+incident.ID+"/acknowledge",
		`{"revision":1}`, map[string]string{"Content-Type": "application/json"}, session, csrf)
	assertErrorCode(t, missingCSRF, http.StatusForbidden, "csrf_invalid")
	acknowledged := serve(t, handler, http.MethodPost, "/api/admin/v1/incidents/"+incident.ID+"/acknowledge",
		`{"revision":1}`, headers, session, csrf)
	if acknowledged.Code != http.StatusOK || !strings.Contains(acknowledged.Body.String(), `"status":"acknowledged"`) {
		t.Fatalf("acknowledge incident=%d body=%s", acknowledged.Code, acknowledged.Body.String())
	}
	stale := serve(t, handler, http.MethodPost, "/api/admin/v1/incidents/"+incident.ID+"/acknowledge",
		`{"revision":1}`, headers, session, csrf)
	assertErrorCode(t, stale, http.StatusConflict, "revision_conflict")
	wrongMethod := serve(t, handler, http.MethodDelete, "/api/admin/v1/incidents/"+incident.ID+"/acknowledge", "", headers, session, csrf)
	assertErrorCode(t, wrongMethod, http.StatusMethodNotAllowed, "method_not_allowed")

	unconfigured := serve(t, handler, http.MethodGet, "/api/admin/v1/notification-settings/smtp", "", nil, session)
	if unconfigured.Code != http.StatusOK || !strings.Contains(unconfigured.Body.String(), `"configured":false`) {
		t.Fatalf("unconfigured SMTP=%d body=%s", unconfigured.Code, unconfigured.Body.String())
	}
	configured := serve(t, handler, http.MethodPut, "/api/admin/v1/notification-settings/smtp", `{
        "revision":0,"enabled":true,"host":"smtp.example.test","port":587,
        "tls_mode":"starttls","username":"mailer@example.test","password":"smtp-secret-value",
        "from_address":"mailer@example.test","recipients":["owner@example.test"]
    }`, headers, session, csrf)
	if configured.Code != http.StatusOK || strings.Contains(configured.Body.String(), "smtp-secret-value") ||
		!strings.Contains(configured.Body.String(), `"password_configured":true`) {
		t.Fatalf("configured SMTP=%d body=%s", configured.Code, configured.Body.String())
	}
	var ciphertext []byte
	moved := serve(t, handler, http.MethodPut, "/api/admin/v1/notification-settings/smtp", `{
        "revision":1,"enabled":false,"host":"other.example.test","port":587,
        "tls_mode":"starttls","username":"mailer@example.test",
        "from_address":"mailer@example.test","recipients":["owner@example.test"]
    }`, headers, session, csrf)
	assertErrorCode(t, moved, http.StatusBadRequest, "validation_failed")
	if !strings.Contains(moved.Body.String(), "重新输入密码") {
		t.Fatal("SMTP destination rejection should explain how to update the password")
	}
	if err := database.DB().QueryRow(`SELECT password_ciphertext FROM notification_channel_versions WHERE version = 1`).Scan(&ciphertext); err != nil ||
		strings.Contains(string(ciphertext), "smtp-secret-value") {
		t.Fatalf("SMTP ciphertext err=%v value=%q", err, ciphertext)
	}
	testDelivery := serve(t, handler, http.MethodPost, "/api/admin/v1/notification-settings/smtp/test", `{}`, headers, session, csrf)
	if testDelivery.Code != http.StatusAccepted || !strings.Contains(testDelivery.Body.String(), `"status":"pending"`) {
		t.Fatalf("SMTP test delivery=%d body=%s", testDelivery.Code, testDelivery.Body.String())
	}
	deliveries := serve(t, handler, http.MethodGet, "/api/admin/v1/notification-deliveries", "", nil, session)
	if deliveries.Code != http.StatusOK || !strings.Contains(deliveries.Body.String(), `"event_type":"test"`) ||
		strings.Contains(deliveries.Body.String(), "smtp-secret-value") {
		t.Fatalf("notification deliveries=%d body=%s", deliveries.Code, deliveries.Body.String())
	}
}
