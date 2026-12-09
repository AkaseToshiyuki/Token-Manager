// Package admin exposes the JSON-only management authentication API.
package admin

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"math"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/alerts"
	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
	"github.com/AkaseToshiyuki/TokenManager/internal/auth"
	"github.com/AkaseToshiyuki/TokenManager/internal/backendservice"
	"github.com/AkaseToshiyuki/TokenManager/internal/billing"
	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	"github.com/AkaseToshiyuki/TokenManager/internal/inference"
	"github.com/AkaseToshiyuki/TokenManager/internal/metering"
	"github.com/AkaseToshiyuki/TokenManager/internal/scheduler"
	"github.com/AkaseToshiyuki/TokenManager/internal/server"
)

const (
	SessionCookieName = "tm_admin_session"
	CSRFCookieName    = "tm_admin_csrf"
	CSRFHeaderName    = "X-CSRF-Token"
)

// Options controls HTTP-only security policy; identity policy lives in auth.
type Options struct {
	InferenceAddresses func() map[string]string
	CookieSecure       bool
	MaxJSONBodyBytes   int64
	Backends           *backendservice.ManagementService
	APIKeys            *apikey.Repository
	Catalog            *catalog.Repository
	Metering           *metering.Repository
	Billing            *billing.Repository
	Alerts             *alerts.Repository
	RuntimePressure    *scheduler.Broker
	Performance        *PerformanceMonitor
	Inflight           *inference.InflightTracker
}

// NewHandler returns the stage-one management API.
func NewHandler(service *auth.Service, options Options) http.Handler {
	handler := &handler{
		auth: service, options: options, backends: options.Backends,
		apiKeys: options.APIKeys, catalog: options.Catalog, metering: options.Metering, billing: options.Billing,
		alerts: options.Alerts, runtimePressure: options.RuntimePressure,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/admin/v1/setup/status", handler.setupStatus)
	mux.HandleFunc("POST /api/admin/v1/setup/admin", handler.setupOwner)
	mux.HandleFunc("POST /api/admin/v1/auth/login", handler.login)
	mux.HandleFunc("POST /api/admin/v1/auth/logout", handler.logout)
	mux.HandleFunc("GET /api/admin/v1/auth/session", handler.session)
	mux.HandleFunc("GET /api/admin/v1/audit-logs", handler.auditLogs)
	mux.HandleFunc("GET /api/admin/v1/inference-listeners", handler.inferenceListeners)
	if options.Backends != nil {
		handler.registerBackendRoutes(mux)
	}
	if options.APIKeys != nil {
		handler.registerAPIKeyRoutes(mux)
	}
	if options.Catalog != nil && options.APIKeys != nil {
		mux.HandleFunc("POST /api/admin/v1/logical-models/{id}/explain", handler.explainRouting)
	}
	if options.Catalog != nil {
		handler.registerLogicalModelRoutes(mux)
	}
	if options.Metering != nil {
		handler.registerUsageRoutes(mux)
	}
	if options.Billing != nil {
		handler.registerPricingRoutes(mux)
	}
	if options.Alerts != nil {
		handler.registerIncidentRoutes(mux)
	}
	if options.RuntimePressure != nil && options.Catalog != nil {
		mux.HandleFunc("GET /api/admin/v1/runtime/performance", handler.performance)
		mux.HandleFunc("GET /api/admin/v1/settings/scheduler", handler.schedulerSettings)
		mux.HandleFunc("PUT /api/admin/v1/settings/scheduler", handler.schedulerSettings)
	}
	if options.RuntimePressure != nil {
		handler.registerPressureRoutes(mux)
		handler.registerRuntimeRoutes(mux)
	}
	for _, path := range []string{
		"/api/admin/v1/setup/status", "/api/admin/v1/setup/admin",
		"/api/admin/v1/auth/login", "/api/admin/v1/auth/logout",
		"/api/admin/v1/auth/session",
	} {
		mux.HandleFunc(path, func(response http.ResponseWriter, _ *http.Request) {
			response.Header().Set("Allow", allowedMethod(path))
			writeError(response, http.StatusMethodNotAllowed, "method_not_allowed", "请求方法不受支持")
		})
	}
	mux.HandleFunc("/api/admin/v1/", func(response http.ResponseWriter, _ *http.Request) {
		writeError(response, http.StatusNotFound, "not_found", "管理 API 路径不存在")
	})
	return mux
}

type handler struct {
	auth            *auth.Service
	options         Options
	backends        *backendservice.ManagementService
	apiKeys         *apikey.Repository
	catalog         *catalog.Repository
	metering        *metering.Repository
	billing         *billing.Repository
	alerts          *alerts.Repository
	runtimePressure *scheduler.Broker
}

type authResponse struct {
	Authenticated bool      `json:"authenticated"`
	User          auth.User `json:"user"`
}

func (handler *handler) setupStatus(response http.ResponseWriter, request *http.Request) {
	required, err := handler.auth.SetupStatus(request.Context())
	if err != nil {
		writeError(response, http.StatusInternalServerError, "internal_error", "无法读取初始化状态")
		return
	}
	state := "active"
	if required {
		state = "uninitialized"
	}
	writeJSON(response, http.StatusOK, map[string]any{"required": required, "state": state})
}

func (handler *handler) setupOwner(response http.ResponseWriter, request *http.Request) {
	if !validRequestOrigin(request, handler.options.CookieSecure) {
		writeError(response, http.StatusForbidden, "csrf_invalid", "跨站请求被拒绝")
		return
	}
	var body struct {
		SetupToken  string `json:"setup_token"`
		Username    string `json:"username"`
		DisplayName string `json:"display_name"`
		Password    string `json:"password"`
	}
	if !handler.decodeJSON(response, request, &body) {
		return
	}
	result, err := handler.auth.SetupOwner(request.Context(), auth.SetupInput{
		Token: body.SetupToken, Username: body.Username,
		DisplayName: body.DisplayName, Password: body.Password,
	}, requestMeta(request))
	if err != nil {
		handler.writeAuthError(response, err)
		return
	}
	handler.setSessionCookies(response, result.Session)
	writeJSON(response, http.StatusCreated, authResponse{Authenticated: true, User: result.User})
}

func (handler *handler) login(response http.ResponseWriter, request *http.Request) {
	if !validRequestOrigin(request, handler.options.CookieSecure) {
		writeError(response, http.StatusForbidden, "csrf_invalid", "跨站请求被拒绝")
		return
	}
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !handler.decodeJSON(response, request, &body) {
		return
	}
	result, err := handler.auth.Login(request.Context(), auth.LoginInput(body), requestMeta(request))
	if err != nil {
		handler.writeAuthError(response, err)
		return
	}
	handler.setSessionCookies(response, result.Session)
	writeJSON(response, http.StatusOK, authResponse{Authenticated: true, User: result.User})
}

func (handler *handler) session(response http.ResponseWriter, request *http.Request) {
	user, _, err := handler.authenticateRequest(request)
	if err != nil {
		handler.writeAuthError(response, err)
		return
	}
	writeJSON(response, http.StatusOK, authResponse{Authenticated: true, User: user})
}

func (handler *handler) logout(response http.ResponseWriter, request *http.Request) {
	user, rawSession, err := handler.authorizeMutation(request)
	if err != nil {
		handler.writeAuthError(response, err)
		return
	}
	if request.ContentLength != 0 {
		var body struct{}
		if !handler.decodeJSON(response, request, &body) {
			return
		}
	}
	if err := handler.auth.Logout(request.Context(), rawSession, user, requestMeta(request)); err != nil {
		handler.writeAuthError(response, err)
		return
	}
	handler.clearSessionCookies(response)
	response.Header().Set("Cache-Control", "no-store")
	response.WriteHeader(http.StatusNoContent)
}

// authenticateRequest is the single management-plane session boundary. It
// deliberately rejects duplicate cookies instead of accepting whichever one
// net/http happens to return first.
func (handler *handler) authenticateRequest(request *http.Request) (auth.User, string, error) {
	if handler == nil || handler.auth == nil || request == nil {
		return auth.User{}, "", auth.ErrUnauthorized
	}
	rawSession, ok := uniqueCookie(request, SessionCookieName)
	if !ok {
		return auth.User{}, "", auth.ErrUnauthorized
	}
	user, err := handler.auth.Authenticate(request.Context(), rawSession)
	if err != nil {
		return auth.User{}, "", err
	}
	return user, rawSession, nil
}

// authorizeMutation adds same-origin and double-submit CSRF validation to the
// authenticated session boundary. Every state-changing management route must
// call this method before invoking its service.
func (handler *handler) authorizeMutation(request *http.Request) (auth.User, string, error) {
	if handler == nil || request == nil || !validRequestOrigin(request, handler.options.CookieSecure) {
		return auth.User{}, "", auth.ErrInvalidCSRF
	}
	user, rawSession, err := handler.authenticateRequest(request)
	if err != nil {
		return auth.User{}, "", err
	}
	rawCSRF, ok := uniqueCookie(request, CSRFCookieName)
	headerCSRF := request.Header.Get(CSRFHeaderName)
	if !ok || headerCSRF == "" || len(rawCSRF) != len(headerCSRF) ||
		subtle.ConstantTimeCompare([]byte(rawCSRF), []byte(headerCSRF)) != 1 {
		return auth.User{}, "", auth.ErrInvalidCSRF
	}
	if err := handler.auth.ValidateCSRF(request.Context(), rawSession, rawCSRF); err != nil {
		return auth.User{}, "", err
	}
	return user, rawSession, nil
}

func (handler *handler) decodeJSON(response http.ResponseWriter, request *http.Request, target any) bool {
	mediaType, _, err := mime.ParseMediaType(request.Header.Get("Content-Type"))
	if err != nil || !strings.EqualFold(mediaType, "application/json") {
		writeError(response, http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type 必须为 application/json")
		return false
	}
	if request.ContentLength > handler.options.MaxJSONBodyBytes {
		writeError(response, http.StatusRequestEntityTooLarge, "body_too_large", "请求体超过大小限制")
		return false
	}
	request.Body = http.MaxBytesReader(response, request.Body, handler.options.MaxJSONBodyBytes)
	decoder := json.NewDecoder(request.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		var maxBytes *http.MaxBytesError
		if errors.As(err, &maxBytes) {
			writeError(response, http.StatusRequestEntityTooLarge, "body_too_large", "请求体超过大小限制")
		} else {
			writeError(response, http.StatusBadRequest, "invalid_json", "请求体必须是单个合法 JSON 对象且不能包含未知字段")
		}
		return false
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		writeError(response, http.StatusBadRequest, "invalid_json", "请求体只能包含一个 JSON 对象")
		return false
	}
	return true
}

func (handler *handler) writeAuthError(response http.ResponseWriter, err error) {
	var locked *auth.LockedError
	switch {
	case errors.As(err, &locked):
		retrySeconds := int(math.Ceil(locked.RetryAfter.Seconds()))
		if retrySeconds < 1 {
			retrySeconds = 1
		}
		response.Header().Set("Retry-After", strconv.Itoa(retrySeconds))
		writeError(response, http.StatusTooManyRequests, "login_locked", "登录暂时锁定，请稍后重试")
	case errors.Is(err, auth.ErrAuthenticationBusy):
		response.Header().Set("Retry-After", "1")
		writeError(response, http.StatusTooManyRequests, "authentication_busy", "登录验证繁忙，请稍后重试")
	case errors.Is(err, auth.ErrSetupComplete):
		writeError(response, http.StatusGone, "setup_complete", "首次初始化已经完成")
	case errors.Is(err, auth.ErrInvalidSetupToken):
		writeError(response, http.StatusForbidden, "invalid_setup_token", "setup token 无效")
	case errors.Is(err, auth.ErrInvalidCredentials):
		writeError(response, http.StatusUnauthorized, "invalid_credentials", "用户名或密码错误")
	case errors.Is(err, auth.ErrUnauthorized):
		writeError(response, http.StatusUnauthorized, "unauthorized", "需要管理员登录")
	case errors.Is(err, auth.ErrInvalidCSRF):
		writeError(response, http.StatusForbidden, "csrf_invalid", "CSRF 校验失败")
	case errors.Is(err, auth.ErrInvalidInput):
		writeError(response, http.StatusBadRequest, "validation_failed", "请求参数不符合安全策略")
	default:
		writeError(response, http.StatusInternalServerError, "internal_error", "管理服务处理请求失败")
	}
}

func (handler *handler) setSessionCookies(response http.ResponseWriter, session auth.Session) {
	maxAge := int(time.Until(session.ExpiresAt).Seconds())
	if maxAge < 1 {
		maxAge = 1
	}
	http.SetCookie(response, &http.Cookie{
		Name: SessionCookieName, Value: session.Token, Path: "/api/admin/v1",
		Expires: session.ExpiresAt, MaxAge: maxAge, HttpOnly: true,
		Secure: handler.options.CookieSecure, SameSite: http.SameSiteStrictMode,
	})
	http.SetCookie(response, &http.Cookie{
		Name: CSRFCookieName, Value: session.CSRFToken, Path: "/",
		Expires: session.ExpiresAt, MaxAge: maxAge, HttpOnly: false,
		Secure: handler.options.CookieSecure, SameSite: http.SameSiteStrictMode,
	})
}

func (handler *handler) clearSessionCookies(response http.ResponseWriter) {
	for _, cookie := range []*http.Cookie{
		{Name: SessionCookieName, Path: "/api/admin/v1", HttpOnly: true},
		{Name: CSRFCookieName, Path: "/", HttpOnly: false},
	} {
		cookie.Value = ""
		cookie.Expires = time.Unix(1, 0)
		cookie.MaxAge = -1
		cookie.Secure = handler.options.CookieSecure
		cookie.SameSite = http.SameSiteStrictMode
		http.SetCookie(response, cookie)
	}
}

func uniqueCookie(request *http.Request, name string) (string, bool) {
	cookies := request.CookiesNamed(name)
	if len(cookies) != 1 || cookies[0].Value == "" {
		return "", false
	}
	return cookies[0].Value, true
}

func validRequestOrigin(request *http.Request, secure bool) bool {
	site := strings.ToLower(strings.TrimSpace(request.Header.Get("Sec-Fetch-Site")))
	if site == "cross-site" || site == "same-site" {
		return false
	}
	originValue := request.Header.Get("Origin")
	if originValue == "" {
		return site == "" || site == "none" || site == "same-origin"
	}
	origin, err := url.Parse(originValue)
	if err != nil || origin.User != nil || origin.RawQuery != "" || origin.Fragment != "" || origin.Path != "" {
		return false
	}
	expectedScheme := "http"
	if secure || request.TLS != nil {
		expectedScheme = "https"
	}
	return strings.EqualFold(origin.Scheme, expectedScheme) && strings.EqualFold(origin.Host, request.Host)
}

func allowedMethod(path string) string {
	switch path {
	case "/api/admin/v1/setup/status", "/api/admin/v1/auth/session":
		return http.MethodGet
	default:
		return http.MethodPost
	}
}

func requestMeta(request *http.Request) auth.RequestMeta {
	return auth.RequestMeta{RequestID: server.RequestID(request.Context()), RemoteAddr: request.RemoteAddr}
}

func writeJSON(response http.ResponseWriter, status int, value any) {
	response.Header().Set("Content-Type", "application/json")
	response.Header().Set("Cache-Control", "no-store")
	response.WriteHeader(status)
	_ = json.NewEncoder(response).Encode(value)
}

func writeError(response http.ResponseWriter, status int, code, message string) {
	writeJSON(response, status, map[string]any{"error": map[string]string{"code": code, "message": message}})
}
