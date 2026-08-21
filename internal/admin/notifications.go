package admin

import (
	"bytes"
	"encoding/json"
	"net/http"

	"github.com/AkaseToshiyuki/TokenManager/internal/alerts"
)

type updateSMTPRequest struct {
	Revision    int64           `json:"revision"`
	Enabled     bool            `json:"enabled"`
	Host        string          `json:"host"`
	Port        int             `json:"port"`
	TLSMode     alerts.TLSMode  `json:"tls_mode"`
	Username    string          `json:"username"`
	Password    json.RawMessage `json:"password"`
	FromAddress string          `json:"from_address"`
	Recipients  []string        `json:"recipients"`
}

func (handler *handler) getSMTPSettings(response http.ResponseWriter, request *http.Request) {
	if _, err := handler.authorizeOwnerRead(request); err != nil {
		handler.writeAPIKeyAuthError(response, err)
		return
	}
	if len(request.URL.Query()) != 0 {
		handler.writeIncidentError(response, alerts.ErrInvalidInput)
		return
	}
	settings, err := handler.alerts.GetSMTPSettings(request.Context())
	if err != nil {
		handler.writeIncidentError(response, err)
		return
	}
	response.Header().Set("Cache-Control", "no-store")
	writeJSON(response, http.StatusOK, settings)
}

func (handler *handler) updateSMTPSettings(response http.ResponseWriter, request *http.Request) {
	user, err := handler.authorizeOwnerMutation(request)
	if err != nil {
		handler.writeAPIKeyAuthError(response, err)
		return
	}
	if len(request.URL.Query()) != 0 {
		handler.writeIncidentError(response, alerts.ErrInvalidInput)
		return
	}
	var body updateSMTPRequest
	if !handler.decodeJSON(response, request, &body) {
		return
	}
	action, password, ok := smtpPasswordInput(body.Password)
	if !ok {
		handler.writeIncidentError(response, alerts.ErrInvalidInput)
		return
	}
	defer clear(password)
	settings, err := handler.alerts.UpdateSMTPSettings(alertAuditContext(request, user), alerts.UpdateSMTPInput{
		ExpectedRevision: body.Revision, Enabled: body.Enabled, Host: body.Host, Port: body.Port,
		TLSMode: body.TLSMode, Username: body.Username, PasswordAction: action, Password: password,
		FromAddress: body.FromAddress, Recipients: append([]string(nil), body.Recipients...),
	})
	if err != nil {
		handler.writeIncidentError(response, err)
		return
	}
	response.Header().Set("Cache-Control", "no-store")
	writeJSON(response, http.StatusOK, settings)
}

func (handler *handler) testSMTPSettings(response http.ResponseWriter, request *http.Request) {
	user, err := handler.authorizeOwnerMutation(request)
	if err != nil {
		handler.writeAPIKeyAuthError(response, err)
		return
	}
	if len(request.URL.Query()) != 0 {
		handler.writeIncidentError(response, alerts.ErrInvalidInput)
		return
	}
	var body struct{}
	if !handler.decodeJSON(response, request, &body) {
		return
	}
	delivery, err := handler.alerts.EnqueueTestNotification(alertAuditContext(request, user))
	if err != nil {
		handler.writeIncidentError(response, err)
		return
	}
	response.Header().Set("Cache-Control", "no-store")
	writeJSON(response, http.StatusAccepted, delivery)
}

func (handler *handler) listNotificationDeliveries(response http.ResponseWriter, request *http.Request) {
	if _, err := handler.authorizeOwnerRead(request); err != nil {
		handler.writeAPIKeyAuthError(response, err)
		return
	}
	if len(request.URL.Query()) != 0 {
		handler.writeIncidentError(response, alerts.ErrInvalidInput)
		return
	}
	deliveries, err := handler.alerts.ListDeliveries(request.Context())
	if err != nil {
		handler.writeIncidentError(response, err)
		return
	}
	response.Header().Set("Cache-Control", "no-store")
	writeJSON(response, http.StatusOK, map[string]any{"items": deliveries})
}

func smtpPasswordInput(raw json.RawMessage) (alerts.PasswordAction, []byte, bool) {
	if len(raw) == 0 {
		return alerts.PasswordRetain, nil, true
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return alerts.PasswordClear, nil, true
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil || value == "" {
		return "", nil, false
	}
	return alerts.PasswordSet, []byte(value), true
}
