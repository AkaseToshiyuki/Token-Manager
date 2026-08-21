package inference

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	"github.com/AkaseToshiyuki/TokenManager/internal/scheduler"
)

type fakeInferenceCatalog struct {
	dispatch      catalog.DispatchModel
	dispatchErr   error
	credentialErr error
	credential    []byte

	mu       sync.Mutex
	grants   []string
	model    string
	callback int
}

func (fake *fakeInferenceCatalog) GetDispatchModel(
	_ context.Context,
	model string,
	grants []string,
) (catalog.DispatchModel, error) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	fake.model = model
	fake.grants = append(fake.grants[:0], grants...)
	return fake.dispatch, fake.dispatchErr
}

func (fake *fakeInferenceCatalog) WithEnabledCredentialAtRevision(
	_ context.Context,
	backendID string,
	revision int64,
	callback func(catalog.CredentialType, []byte) error,
) error {
	fake.mu.Lock()
	fake.callback++
	fake.mu.Unlock()
	if fake.credentialErr != nil {
		return fake.credentialErr
	}
	if backendID != "backend-1" || revision != 1 {
		return catalog.ErrStaleProbeResult
	}
	kind := catalog.CredentialNone
	if len(fake.credential) > 0 {
		kind = catalog.CredentialBearer
	}
	return callback(kind, fake.credential)
}

func TestServiceProxiesChatWithPhysicalRequestAndLogicalResponse(t *testing.T) {
	var upstreamBody map[string]any
	var upstreamAuthorization string
	upstream := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		upstreamAuthorization = request.Header.Get("Authorization")
		if request.Method != http.MethodPost || request.URL.RequestURI() != "/v1/chat/completions" {
			t.Errorf("upstream request = %s %s", request.Method, request.URL.RequestURI())
		}
		if err := json.NewDecoder(request.Body).Decode(&upstreamBody); err != nil {
			t.Error(err)
		}
		response.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(response, `{"id":"chatcmpl-1","model":"physical-secret","choices":[{"message":{"role":"assistant","content":"hello"}}],"usage":{"completion_tokens":2}}`)
	}))
	defer upstream.Close()

	fake := inferenceCatalogForURL(upstream.URL)
	fake.credential = []byte("upstream-test-token")
	service, err := NewService(fake, scheduler.NewBroker(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	principal := apikey.Principal{APIKeyID: "key-1", ModelGrants: []string{"logical-1"}}
	response := serveChat(service, principal, `{"model":"logical/chat","messages":[{"role":"user","content":"hello"}]}`)

	if response.Code != http.StatusOK || upstreamAuthorization != "Bearer upstream-test-token" {
		t.Fatalf("response=%d %s auth=%q", response.Code, response.Body.String(), upstreamAuthorization)
	}
	if upstreamBody["model"] != "physical/model" || strings.Contains(response.Body.String(), "physical-secret") ||
		!strings.Contains(response.Body.String(), `"model":"logical/chat"`) {
		t.Fatalf("upstream=%v response=%s", upstreamBody, response.Body.String())
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.model != "logical/chat" || !reflect.DeepEqual(fake.grants, []string{"logical-1"}) || fake.callback != 1 {
		t.Fatalf("catalog model/grants/callback = %q/%v/%d", fake.model, fake.grants, fake.callback)
	}
}

func TestServiceProxiesBoundedSSEAndHidesTopology(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(response, "data: {\"model\":\"physical-secret\",\"choices\":[{\"delta\":{\"content\":\"hello\"}}]}\n\n")
		_, _ = io.WriteString(response, "data: [DONE]\n\n")
	}))
	defer upstream.Close()
	service, err := NewService(inferenceCatalogForURL(upstream.URL), scheduler.NewBroker(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	response := serveChat(service, apikey.Principal{ModelGrants: []string{"logical-1"}},
		`{"model":"logical/chat","messages":[{"role":"user","content":"hello"}],"stream":true}`)
	if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "text/event-stream" ||
		!strings.Contains(response.Body.String(), `"model":"logical/chat"`) ||
		strings.Contains(response.Body.String(), "physical-secret") || !strings.HasSuffix(response.Body.String(), "data: [DONE]\n\n") {
		t.Fatalf("response=%d headers=%v body=%q", response.Code, response.Header(), response.Body.String())
	}
}

func TestServiceMapsCatalogAndUpstreamFailuresWithoutLeaks(t *testing.T) {
	tests := map[string]struct {
		dispatchErr   error
		credentialErr error
		status        int
		wantCode      int
	}{
		"not granted":           {dispatchErr: catalog.ErrLogicalModelNotFound, wantCode: http.StatusNotFound},
		"no live target":        {dispatchErr: catalog.ErrLogicalModelUnavailable, wantCode: http.StatusServiceUnavailable},
		"stale credential view": {credentialErr: catalog.ErrBackendNotEnabled, wantCode: http.StatusServiceUnavailable},
		"upstream secret error": {status: http.StatusInternalServerError, wantCode: http.StatusBadGateway},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
				response.Header().Set("Content-Type", "application/json")
				response.WriteHeader(test.status)
				_, _ = io.WriteString(response, `{"error":"upstream-secret-detail"}`)
			}))
			defer upstream.Close()
			fake := inferenceCatalogForURL(upstream.URL)
			fake.dispatchErr = test.dispatchErr
			fake.credentialErr = test.credentialErr
			service, err := NewService(fake, scheduler.NewBroker(), Options{})
			if err != nil {
				t.Fatal(err)
			}
			response := serveChat(service, apikey.Principal{ModelGrants: []string{"logical-1"}},
				`{"model":"logical/chat","messages":[{"role":"user","content":"never-log-this"}]}`)
			if response.Code != test.wantCode || strings.Contains(response.Body.String(), "secret") ||
				strings.Contains(response.Body.String(), "never-log") || strings.Contains(response.Body.String(), upstream.URL) {
				t.Fatalf("response=%d body=%s", response.Code, response.Body.String())
			}
		})
	}
}

func TestServiceEnforcesHardTargetCapacityAndReleasesLease(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
		close(started)
		<-release
		response.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(response, `{"model":"p","choices":[],"usage":{"completion_tokens":0}}`)
	}))
	defer upstream.Close()
	service, err := NewService(inferenceCatalogForURL(upstream.URL), scheduler.NewBroker(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	principal := apikey.Principal{ModelGrants: []string{"logical-1"}}
	firstDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		firstDone <- serveChat(service, principal, `{"model":"logical/chat","messages":[{"role":"user","content":"first"}]}`)
	}()
	<-started
	second := serveChat(service, principal, `{"model":"logical/chat","messages":[{"role":"user","content":"second"}]}`)
	if second.Code != http.StatusTooManyRequests || second.Header().Get("Retry-After") != "1" {
		t.Fatalf("second response=%d headers=%v body=%s", second.Code, second.Header(), second.Body.String())
	}
	close(release)
	if first := <-firstDone; first.Code != http.StatusOK {
		t.Fatalf("first response=%d body=%s", first.Code, first.Body.String())
	}
}

func TestServiceRejectsInvalidBodyBeforeCatalog(t *testing.T) {
	fake := &fakeInferenceCatalog{dispatchErr: errors.New("must not be reached")}
	service, err := NewService(fake, scheduler.NewBroker(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	response := serveChat(service, apikey.Principal{}, `{"model":"logical/chat","messages":[],"tools":[]}`)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("response=%d body=%s", response.Code, response.Body.String())
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.model != "" || fake.callback != 0 {
		t.Fatalf("invalid request reached catalog: %+v", fake)
	}
}

func inferenceCatalogForURL(baseURL string) *fakeInferenceCatalog {
	return &fakeInferenceCatalog{dispatch: catalog.DispatchModel{
		ID: "logical-1", Name: "logical/chat", Revision: 1,
		Targets: []catalog.DispatchTarget{{
			PhysicalModelID: "physical-1", BackendID: "backend-1", BackendRevision: 1,
			BaseURL: baseURL, UpstreamModelID: "physical/model", Weight: 1, MaxConcurrency: 1,
		}},
	}}
}

func serveChat(service *Service, principal apikey.Principal, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, "http://tokenmanager.test/v1/chat/completions", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	service.ServeChat(response, request, principal)
	return response
}
