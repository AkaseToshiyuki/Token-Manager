package admin

import (
	"encoding/json"
	"github.com/AkaseToshiyuki/TokenManager/internal/auth"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

func TestAuditOwnerPaginationAndProjection(t *testing.T) {
	f := newUsageHTTPFixture(t)
	defer f.database.Close()
	const path = "/api/admin/v1/audit-logs"
	assertErrorCode(t, serve(t, f.handler, http.MethodGet, path, "", nil), http.StatusUnauthorized, "unauthorized")
	for i := 0; i < 52; i++ {
		_, err := f.database.DB().Exec(`INSERT INTO audit_logs(event_type,outcome,resource_type,details_json,created_at) VALUES('fixture','denied','test','{"x":"private-detail"}',1234567)`)
		if err != nil {
			t.Fatal(err)
		}
	}
	read := func(url string) auth.AuditPage {
		t.Helper()
		r := serve(t, f.handler, http.MethodGet, url, "", nil, f.session)
		if r.Code != 200 || r.Header().Get("Cache-Control") != "no-store" || strings.Contains(r.Body.String(), "private-detail") {
			t.Fatalf("unexpected audit response %d", r.Code)
		}
		var p auth.AuditPage
		if err := json.Unmarshal(r.Body.Bytes(), &p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	first := read(path + "?outcome=denied")
	if len(first.Items) != 50 || first.Next != first.Items[49].ID {
		t.Fatal("invalid first page")
	}
	rest := read(path + "?outcome=denied&before=" + strconv.FormatInt(first.Next, 10))
	if len(rest.Items) != 2 || rest.Next != 0 || rest.Items[0].ID >= first.Next {
		t.Fatal("invalid continuation")
	}
	assertErrorCode(t, serve(t, f.handler, http.MethodGet, path+"?before=-3", "", nil, f.session), 400, "validation_failed")
}
