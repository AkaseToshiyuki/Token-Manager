package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
	"github.com/AkaseToshiyuki/TokenManager/internal/auth"
	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	"github.com/AkaseToshiyuki/TokenManager/internal/inference"
	"github.com/AkaseToshiyuki/TokenManager/internal/scheduler"
	"github.com/AkaseToshiyuki/TokenManager/internal/store"
)

type runtimeHTTPFixture struct {
	handler    http.Handler
	store      *store.Store
	apiKeys    *apikey.Repository
	catalog    *catalog.Repository
	broker     *scheduler.Broker
	inflight   *inference.InflightTracker
	session    *http.Cookie
	csrf       *http.Cookie
	ownerID    string
	apiKeyID   string
	apiKeyName string
}

func newRuntimeHTTPFixture(t testing.TB) runtimeHTTPFixture {
	t.Helper()
	directory := t.TempDir()
	database, err := store.Open(context.Background(), filepath.Join(directory, "tokenmanager.db"))
	if err != nil {
		t.Fatal(err)
	}
	tokenPath := filepath.Join(directory, "setup-token")
	authService, err := auth.New(context.Background(), database.DB(), auth.Config{
		SetupTokenPath: tokenPath, SessionAbsoluteTTL: 2 * time.Hour,
		SessionIdleTTL: 15 * time.Minute, LoginMaxFails: 3, Lockout: time.Minute,
	})
	if err != nil {
		database.Close()
		t.Fatal(err)
	}
	token, err := os.ReadFile(tokenPath)
	if err != nil {
		database.Close()
		t.Fatal(err)
	}
	setup, err := authService.SetupOwner(context.Background(), auth.SetupInput{
		Token: strings.TrimSpace(string(token)), Username: "owner", DisplayName: "Owner",
		Password: "correct horse battery staple",
	}, auth.RequestMeta{})
	if err != nil {
		database.Close()
		t.Fatal(err)
	}
	if _, err := database.DB().Exec(`
INSERT INTO logical_models (
    id, name, description, enabled, revision, created_at, updated_at
) VALUES ('logical-runtime', 'runtime-route', '', 1, 1, 1, 1)`); err != nil {
		database.Close()
		t.Fatal(err)
	}
	apiKeys, err := apikey.NewRepository(database.DB(), bytes32('a'))
	if err != nil {
		database.Close()
		t.Fatal(err)
	}
	catalogRepository, err := catalog.NewRepository(database.DB(), bytes32('c'))
	if err != nil {
		database.Close()
		t.Fatal(err)
	}
	created, err := apiKeys.Create(context.Background(), apikey.CreateInput{
		Name: "team-key", Priority: 4, Scopes: []apikey.Scope{apikey.ScopeOpenAI},
	})
	if err != nil {
		database.Close()
		t.Fatal(err)
	}
	tracker := inference.NewInflightTracker()
	broker := scheduler.NewBroker()
	handler := NewHandler(authService, Options{
		MaxJSONBodyBytes: 64 << 10, APIKeys: apiKeys, Catalog: catalogRepository,
		RuntimePressure: broker, Inflight: tracker,
	})
	t.Cleanup(func() { database.Close() })
	return runtimeHTTPFixture{
		handler: handler, store: database, apiKeys: apiKeys, catalog: catalogRepository,
		broker: broker, inflight: tracker, ownerID: setup.User.ID,
		session:  &http.Cookie{Name: SessionCookieName, Value: setup.Session.Token},
		csrf:     &http.Cookie{Name: CSRFCookieName, Value: setup.Session.CSRFToken},
		apiKeyID: created.Resource.ID, apiKeyName: "team-key",
	}
}

func bytes32(value byte) []byte {
	key := make([]byte, 32)
	for index := range key {
		key[index] = value
	}
	return key
}

type runtimeInflightPayload struct {
	GeneratedAt int64 `json:"generated_at"`
	Routes      []struct {
		LogicalModelID string `json:"logical_model_id"`
		RouteName      string `json:"route_name"`
		SlotsTotal     int    `json:"slots_total"`
		SlotsUsed      int    `json:"slots_used"`
		Requests       []struct {
			RequestID      string `json:"request_id"`
			APIKeyID       string `json:"api_key_id"`
			APIKeyName     string `json:"api_key_name"`
			StartedAt      int64  `json:"started_at"`
			ElapsedMS      int64  `json:"elapsed_ms"`
			Priority       int    `json:"priority"`
			InputTokens    int64  `json:"input_tokens"`
			InputObserved  bool   `json:"input_observed"`
			OutputTokens   int64  `json:"output_tokens"`
			FirstTokenMS   *int64 `json:"first_token_ms"`
			OutputTPSMilli *int64 `json:"output_tps_milli"`
		} `json:"requests"`
	} `json:"routes"`
	Queue struct {
		Items []struct {
			RequestID      string `json:"request_id"`
			APIKeyName     string `json:"api_key_name"`
			LogicalModelID string `json:"logical_model_id"`
			Priority       int    `json:"priority"`
			WaitedMS       int64  `json:"waited_ms"`
			CanMoveUp      bool   `json:"can_move_up"`
			CanMoveDown    bool   `json:"can_move_down"`
		} `json:"items"`
	} `json:"queue"`
}

func parseRuntimeInflight(t *testing.T, body string) runtimeInflightPayload {
	t.Helper()
	var payload runtimeInflightPayload
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		t.Fatalf("payload = %q err=%v", body, err)
	}
	return payload
}

func runtimeCandidate() scheduler.Candidate {
	return scheduler.Candidate{
		LogicalModelID: "logical-runtime", LogicalModelRevision: 1,
		TargetID: "physical-runtime", BackendID: "backend-runtime", BackendRevision: 1,
		Weight: 100, MaxConcurrency: 4,
	}
}

func TestRuntimeInflightEndpointReturnsSlotsRequestsAndQueue(t *testing.T) {
	f := newRuntimeHTTPFixture(t)
	candidate := runtimeCandidate()
	lease, err := f.broker.TryAcquire([]scheduler.Candidate{candidate}, 10)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lease.Release)
	record := f.inflight.Start(f.apiKeyID, candidate.LogicalModelID, 4, 100, time.Now())
	t.Cleanup(func() { f.inflight.Finish(record.ID()) })
	record.ObserveTarget(candidate.BackendID)
	base := time.Now()
	record.Observe(40, 120, true, base.Add(2*time.Second))
	record.Observe(80, 0, false, base.Add(3*time.Second))

	unauthorized := serve(t, f.handler, http.MethodGet, "/api/admin/v1/runtime/inflight", "", nil)
	assertErrorCode(t, unauthorized, http.StatusUnauthorized, "unauthorized")
	badQuery := serve(t, f.handler, http.MethodGet, "/api/admin/v1/runtime/inflight?x=1", "", nil, f.session)
	assertErrorCode(t, badQuery, http.StatusBadRequest, "validation_failed")
	response := serve(t, f.handler, http.MethodGet, "/api/admin/v1/runtime/inflight", "", nil, f.session)
	if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("inflight response = %d body=%s", response.Code, response.Body.String())
	}
	payload := parseRuntimeInflight(t, response.Body.String())
	if payload.GeneratedAt <= 0 || len(payload.Routes) != 1 {
		t.Fatalf("payload = %+v", payload)
	}
	route := payload.Routes[0]
	if route.LogicalModelID != "logical-runtime" || route.RouteName != "runtime-route" ||
		route.SlotsTotal != 4 || route.SlotsUsed != 1 || len(route.Requests) != 1 {
		t.Fatalf("route = %+v", route)
	}
	row := route.Requests[0]
	if row.RequestID != record.ID() || row.APIKeyID != f.apiKeyID || row.APIKeyName != "team-key" ||
		row.Priority != 4 || row.InputTokens != 120 || !row.InputObserved || row.OutputTokens != 80 ||
		row.FirstTokenMS == nil || row.OutputTPSMilli == nil || *row.OutputTPSMilli <= 0 {
		t.Fatalf("inflight row = %+v", row)
	}
	// 首 Token 延迟必须是相对请求开始的时长（首帧在开始 2 秒后），
	// 绝对时间戳口径（epoch ms 量级）是回归缺陷，这里锁死。
	if *row.FirstTokenMS < 2000 || *row.FirstTokenMS > 60000 {
		t.Fatalf("first_token_ms = %d, want elapsed duration in [2000, 60000]", *row.FirstTokenMS)
	}
	if len(payload.Queue.Items) != 0 {
		t.Fatalf("queue = %+v", payload.Queue.Items)
	}
	for _, forbidden := range []string{"prompt", "Bearer ", "http://"} {
		if strings.Contains(response.Body.String(), forbidden) {
			t.Fatalf("inflight response leaked %q", forbidden)
		}
	}
}

func TestRuntimeQueueReorderSwapsSamePriorityAndAudits(t *testing.T) {
	f := newRuntimeHTTPFixture(t)
	candidate := runtimeCandidate()
	candidate.MaxConcurrency = 1
	lease, err := f.broker.TryAcquire([]scheduler.Candidate{candidate}, 10)
	if err != nil {
		t.Fatal(err)
	}
	var highDone chan []*scheduler.Lease
	var cancelQueue context.CancelFunc
	waitersDone := make(chan []*scheduler.Lease, 2)
	for index := 0; index < 2; index++ {
		go func() {
			waiter, err := f.broker.AcquireForKey(context.Background(), []scheduler.Candidate{candidate}, 10, 4, f.apiKeyID)
			if err != nil {
				waitersDone <- nil
				return
			}
			waitersDone <- []*scheduler.Lease{waiter}
		}()
	}
	deadline := time.Now().Add(time.Second)
	for f.broker.QueueSnapshot().Waiting != 2 && time.Now().Before(deadline) {
		runtime.Gosched()
	}
	// 单个 cleanup 保证顺序：先取消高优先级等待者，再释放初始租约让
	// 同优先级等待者拿到租约，最后回收；拆开会因 LIFO 互相等待死锁。
	t.Cleanup(func() {
		if cancelQueue != nil {
			cancelQueue()
		}
		lease.Release()
		for index := 0; index < 2; index++ {
			for _, waiter := range <-waitersDone {
				waiter.Release()
			}
		}
		if highDone != nil {
			<-highDone
		}
	})

	response := serve(t, f.handler, http.MethodGet, "/api/admin/v1/runtime/inflight", "", nil, f.session)
	payload := parseRuntimeInflight(t, response.Body.String())
	if len(payload.Queue.Items) != 2 {
		t.Fatalf("queue = %+v", payload.Queue)
	}
	first, second := payload.Queue.Items[0], payload.Queue.Items[1]
	if first.APIKeyName != "team-key" || first.Priority != 4 || first.WaitedMS < 0 {
		t.Fatalf("queue item = %+v", first)
	}
	if first.CanMoveUp || !first.CanMoveDown || !second.CanMoveUp || second.CanMoveDown {
		t.Fatalf("reorder flags = %+v / %+v", first, second)
	}

	csrfHeaders := map[string]string{"Content-Type": "application/json", CSRFHeaderName: f.csrf.Value, "Origin": "http://tokenmanager.test", "Sec-Fetch-Site": "same-origin"}
	missing := serve(t, f.handler, http.MethodPost, "/api/admin/v1/runtime/queue/reorder",
		`{"request_id":"`+second.RequestID+`","direction":"up"}`, map[string]string{"Content-Type": "application/json"}, f.session, f.csrf)
	assertErrorCode(t, missing, http.StatusForbidden, "csrf_invalid")
	invalid := serve(t, f.handler, http.MethodPost, "/api/admin/v1/runtime/queue/reorder",
		`{"request_id":"`+second.RequestID+`","direction":"sideways"}`, csrfHeaders, f.session, f.csrf)
	assertErrorCode(t, invalid, http.StatusBadRequest, "validation_failed")
	unknown := serve(t, f.handler, http.MethodPost, "/api/admin/v1/runtime/queue/reorder",
		`{"request_id":"q404","direction":"up"}`, csrfHeaders, f.session, f.csrf)
	assertErrorCode(t, unknown, http.StatusNotFound, "queue_request_not_found")

	reordered := serve(t, f.handler, http.MethodPost, "/api/admin/v1/runtime/queue/reorder",
		`{"request_id":"`+second.RequestID+`","direction":"up"}`, csrfHeaders, f.session, f.csrf)
	if reordered.Code != http.StatusOK {
		t.Fatalf("reorder = %d %s", reordered.Code, reordered.Body.String())
	}
	var body struct {
		GeneratedAt int64 `json:"generated_at"`
		Queue       struct {
			Items []struct {
				RequestID string `json:"request_id"`
				CanMoveUp bool   `json:"can_move_up"`
			} `json:"items"`
		} `json:"queue"`
	}
	if err := json.Unmarshal(reordered.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Queue.Items) != 2 || body.Queue.Items[0].RequestID != second.RequestID {
		t.Fatalf("reordered queue = %s", reordered.Body.String())
	}

	var successAudits, deniedAudits int
	if err := f.store.DB().QueryRow(
		`SELECT count(*) FROM audit_logs WHERE event_type='runtime.queue_reorder' AND outcome='success'`,
	).Scan(&successAudits); err != nil {
		t.Fatal(err)
	}
	if successAudits != 1 {
		t.Fatalf("success audits = %d", successAudits)
	}

	// 跨优先级：高优先级请求插入队首后，低优先级请求上移必须被拒绝。
	highDone = make(chan []*scheduler.Lease, 1)
	highContext, cancelQueue := context.WithCancel(context.Background())
	go func() {
		waiter, err := f.broker.AcquireForKey(highContext, []scheduler.Candidate{candidate}, 10, 1, f.apiKeyID)
		if err != nil {
			highDone <- nil
			return
		}
		highDone <- []*scheduler.Lease{waiter}
	}()
	deadline = time.Now().Add(time.Second)
	for f.broker.QueueSnapshot().Waiting != 3 && time.Now().Before(deadline) {
		runtime.Gosched()
	}
	cross := serve(t, f.handler, http.MethodPost, "/api/admin/v1/runtime/queue/reorder",
		`{"request_id":"`+second.RequestID+`","direction":"up"}`, csrfHeaders, f.session, f.csrf)
	assertErrorCode(t, cross, http.StatusConflict, "queue_reorder_conflict")
	cancelQueue()
	if err := f.store.DB().QueryRow(
		`SELECT count(*) FROM audit_logs WHERE event_type='runtime.queue_reorder' AND outcome='denied'`,
	).Scan(&deniedAudits); err != nil {
		t.Fatal(err)
	}
	// 未知 waiter 与跨优先级两次拒绝都应留 denied 审计。
	if deniedAudits != 2 {
		t.Fatalf("denied audits = %d", deniedAudits)
	}
}

func BenchmarkRuntimeSnapshot(b *testing.B) {
	f := newRuntimeHTTPFixture(b)
	if _, err := f.store.DB().Exec(`WITH RECURSIVE ids(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM ids WHERE i<128)
 INSERT INTO logical_models (id,name,description,enabled,revision,created_at,updated_at)
 SELECT 'id-'||i,'model-'||i,'',1,1,1,1 FROM ids`); err != nil {
		b.Fatal(err)
	}
	lease, err := f.broker.TryAcquire([]scheduler.Candidate{runtimeCandidate()}, 1)
	if err != nil {
		b.Fatal(err)
	}
	defer lease.Release()
	h := handler{runtimePressure: f.broker, apiKeys: f.apiKeys, catalog: f.catalog, options: Options{Inflight: f.inflight}}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		result, err := h.runtimeSnapshot(b.Context(), time.Now())
		if err != nil || len(result.Routes) != 1 || result.Routes[0].RouteName != "runtime-route" {
			b.Fatalf("unexpected runtime snapshot: %v", err)
		}
	}
}

func TestRuntimeSnapshotCountsEachTargetCapacityOnce(t *testing.T) {
	broker := scheduler.NewBroker()
	c := runtimeCandidate()
	c.AutoConcurrency = true
	for _, limit := range []int{4, 3} {
		c.MaxConcurrency = limit
		l, err := broker.TryAcquire([]scheduler.Candidate{c}, 1)
		if err != nil {
			t.Fatal(err)
		}
		defer l.Release()
		c.LogicalModelRevision++
	}
	h := handler{runtimePressure: broker}
	result, err := h.runtimeSnapshot(t.Context(), time.Now())
	if err != nil || len(result.Routes) != 1 || result.Routes[0].SlotsTotal != 3 || result.Routes[0].SlotsUsed != 2 {
		t.Fatalf("snapshot=%+v err=%v", result, err)
	}
}

func TestRuntimeNameLookupVisibility(t *testing.T) {
	f := newRuntimeHTTPFixture(t)
	ctx := t.Context()
	keys := []string{f.apiKeyID, f.apiKeyID, "unknown"}
	routes := []string{"logical-runtime", "unknown"}
	if names, err := f.apiKeys.ActiveKeyNames(ctx, keys); err != nil || len(names) != 1 || names[f.apiKeyID] != f.apiKeyName {
		t.Fatalf("key names: %v %v", names, err)
	}
	if names, err := f.catalog.LogicalModelNames(ctx, routes); err != nil || len(names) != 1 || names["logical-runtime"] != "runtime-route" {
		t.Fatalf("route names: %v %v", names, err)
	}
	if err := f.apiKeys.Revoke(ctx, f.apiKeyID, 1); err != nil {
		t.Fatal(err)
	}
	if err := f.catalog.ArchiveLogicalModel(ctx, "logical-runtime", 1); err != nil {
		t.Fatal(err)
	}
	if names, err := f.apiKeys.ActiveKeyNames(ctx, keys); err != nil || len(names) != 0 {
		t.Fatalf("revoked key: %v %v", names, err)
	}
	if names, err := f.catalog.LogicalModelNames(ctx, routes); err != nil || len(names) != 0 {
		t.Fatalf("archived route: %v %v", names, err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	h := handler{runtimePressure: f.broker, apiKeys: f.apiKeys, catalog: f.catalog, options: Options{Inflight: f.inflight}}
	if _, err := h.runtimeSnapshot(canceled, time.Now()); err != nil {
		t.Fatalf("empty snapshot should skip SQL: %v", err)
	}
}
