package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
	"net/http"
	"strings"
	"testing"
)

func TestAPIKeyGroupsHTTPAuthorizationAndBulkLimits(t *testing.T) {
	f := newAPIKeyHTTPFixture(t)
	defer f.store.Close()
	root := "/api/admin/v1/api-key-groups"
	headers := map[string]string{"Content-Type": "application/json", CSRFHeaderName: f.csrf.Value, "Origin": "http://tokenmanager.test", "Sec-Fetch-Site": "same-origin"}
	issued, err := f.repository.Create(context.Background(), apikey.CreateInput{Name: "group-key", Priority: 5, Scopes: []apikey.Scope{apikey.ScopeOpenAI}})
	if err != nil {
		t.Fatal(err)
	}
	defer apikey.Clear(issued.Raw)
	response := serve(t, f.handler, http.MethodGet, root, "", nil)
	assertErrorCode(t, response, 401, "unauthorized")
	response = serve(t, f.handler, http.MethodPost, root, `{"name":"team"}`, map[string]string{"Content-Type": "application/json"}, f.session, f.csrf)
	assertErrorCode(t, response, 403, "csrf_invalid")
	response = serve(t, f.handler, http.MethodPost, root, `{"name":"team"}`, headers, f.session, f.csrf)
	if response.Code != 201 {
		t.Fatalf("create: %d %s", response.Code, response.Body.String())
	}
	var group apikey.Group
	if err = json.Unmarshal(response.Body.Bytes(), &group); err != nil {
		t.Fatal(err)
	}
	for _, route := range []struct{ method, path string }{{"PATCH", root + "/" + group.ID}, {"DELETE", root + "/" + group.ID}, {"PUT", root + "/" + group.ID + "/members"}, {"PATCH", root + "/" + group.ID + "/limits"}} {
		res := serve(t, f.handler, route.method, route.path, `{}`, map[string]string{"Content-Type": "application/json"}, f.session, f.csrf)
		assertErrorCode(t, res, 403, "csrf_invalid")
	}
	response = serve(t, f.handler, "PUT", root+"/"+group.ID+"/members", fmt.Sprintf(`{"revision":1,"member_ids":[%q]}`, issued.Resource.ID), headers, f.session, f.csrf)
	if response.Code != 200 {
		t.Fatalf("members: %d %s", response.Code, response.Body.String())
	}
	response = serve(t, f.handler, "PATCH", root+"/"+group.ID+"/limits", `{"revision":2,"limits":{"max_concurrency":3,"requests_per_minute":60}}`, headers, f.session, f.csrf)
	if response.Code != 200 || !strings.Contains(response.Body.String(), `"updated_keys":1`) {
		t.Fatalf("limits: %d %s", response.Code, response.Body.String())
	}
	got, err := f.repository.Get(context.Background(), issued.Resource.ID)
	if err != nil || got.Limits.MaxConcurrency == nil || *got.Limits.MaxConcurrency != 3 || *got.Limits.RequestsPerMinute != 60 {
		t.Fatal("batch not applied")
	}
	response = serve(t, f.handler, "GET", root, "", nil, f.session)
	if response.Code != 200 || strings.Contains(response.Body.String(), string(issued.Raw)) || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("unsafe list response")
	}
	response = serve(t, f.handler, "PATCH", root+"/"+group.ID+"/limits", `{"revision":2,"limits":{"max_concurrency":9}}`, headers, f.session, f.csrf)
	assertErrorCode(t, response, 409, "revision_conflict")
	response = serve(t, f.handler, "PATCH", root+"/"+group.ID+"/limits", `{"revision":3,"limits":{"unexpected":9}}`, headers, f.session, f.csrf)
	assertErrorCode(t, response, 400, "validation_failed")
}
