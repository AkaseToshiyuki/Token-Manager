package catalog

import (
	"context"
	"reflect"
	"testing"
)

func TestAutoRouteRefreshManualOverrideAndExpiredCapacity(t *testing.T) {
	repo, _, _, _ := newTestRepository(t)
	ctx := context.Background()
	backend, models := createBackendModels(t, repo, "serving", "http://localhost:8928", "served")
	id := models[0].ID
	m, err := repo.CreateLogicalModel(ctx, CreateLogicalModelInput{Name: "route", Enabled: true, Targets: []RouteTargetInput{{PhysicalModelID: id, Enabled: true}}})
	if err != nil {
		t.Fatal(err)
	}
	check := func(auto bool, want, detected int) {
		t.Helper()
		page, err := repo.ListModelsPage(ctx, backend.ID, 20, nil)
		if err != nil || len(page.Items) != 1 || page.Items[0].DetectedConcurrency != detected {
			t.Fatalf("physical %+v %v, want detected=%d", page, err, detected)
		}
		admin, err := repo.GetLogicalModel(ctx, m.ID)
		if err != nil || len(admin.Targets) != 1 || admin.Targets[0].AutoConcurrency != auto || admin.Targets[0].MaxConcurrency != want {
			t.Fatalf("admin %+v %v, want auto=%v limit=%d", admin, err, auto, want)
		}
		dispatch, err := repo.GetDispatchModel(ctx, m.Name, []string{m.ID})
		if err != nil || len(dispatch.Targets) != 1 || dispatch.Targets[0].AutoConcurrency != auto || dispatch.Targets[0].MaxConcurrency != want {
			t.Fatalf("dispatch %+v %v", dispatch, err)
		}
	}
	publish := func(source string, offset int) {
		t.Helper()
		_, err := repo.db.ExecContext(ctx, `UPDATE physical_models SET last_seen_at=CAST(unixepoch('subsec')*1000 AS INTEGER)+?, metadata_json=json_object('reported_concurrency',json_object('value',23,'source',?,'confidence','high')) WHERE id=?`, offset, source, id)
		if err != nil {
			t.Fatal(err)
		}
	}
	check(true, 1, 0)
	publish("vllm_kv_cache_max_concurrency", 0)
	check(true, 23, 23)
	publish("llama_total_slots", 0)
	check(true, 1, 0)
	publish("vllm_kv_cache_max_concurrency", -301000)
	check(true, 1, 0)
	_, err = repo.UpdateLogicalModel(ctx, m.ID, m.Revision, UpdateLogicalModelInput{Name: m.Name, Enabled: true, Targets: []RouteTargetInput{{PhysicalModelID: id, Enabled: true, MaxConcurrency: 22}}})
	if err != nil {
		t.Fatal(err)
	}
	publish("vllm_kv_cache_max_concurrency", 0)
	check(false, 22, 23)
	manual, err := repo.GetLogicalModel(ctx, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = repo.UpdateLogicalModel(ctx, m.ID, manual.Revision, UpdateLogicalModelInput{Name: m.Name, Enabled: true, Targets: []RouteTargetInput{{PhysicalModelID: id, Enabled: true, AutoConcurrency: true}}})
	if err != nil {
		t.Fatal(err)
	}
	check(true, 23, 23)
}

func TestSchedulerSettingsCASAndDurableRead(t *testing.T) {
	repo, _, _, _ := newTestRepository(t)
	ctx := context.Background()
	s, err := repo.GetSchedulerSettings(ctx)
	if err != nil || s.MaxQueued != 4096 || s.MaxQueueWork != 1048576 {
		t.Fatal(s, err)
	}
	if s.Policy == nil || !s.Policy.QueueOnKeyLimit || s.Policy.TimeoutSeconds != 1800 || s.Policy.MaxPerKey != 16 || !s.Policy.ShowETA {
		t.Fatal("policy defaults")
	}
	s.Policy.MaxPerKey = 0
	if _, err = repo.SaveSchedulerSettings(ctx, s); err != ErrInvalidInput {
		t.Fatal(err)
	}
	s.Policy.MaxPerKey = 3
	s.Policy.ShowETA = false
	s.MaxQueued = 20
	s.MaxQueueWork = 200
	next, err := repo.SaveSchedulerSettings(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = repo.SaveSchedulerSettings(ctx, s); err != ErrRevisionConflict {
		t.Fatal("stale configuration", err)
	}
	got, err := repo.GetSchedulerSettings(ctx)
	if err != nil || !reflect.DeepEqual(got, next) {
		t.Fatal(got, err)
	}
}

func TestDeclarativeRouteSelectsOnlyMatchingAuthorizedTargets(t *testing.T) {
	r, _, _, _ := newTestRepository(t)
	ctx := context.Background()
	_, p := createBackendModels(t, r, "rules", "http://localhost:8991", "a", "b")
	targets := []RouteTargetInput{{PhysicalModelID: p[0].ID, Enabled: true}, {PhysicalModelID: p[1].ID, Enabled: true}}
	rules := []RouteRule{{Protocol: "openai", Endpoint: "responses", KeyID: "key", MinTokens: 20, MaxTokens: 100, TargetIDs: []string{p[1].ID}}, {TargetIDs: []string{p[0].ID}}}
	m, err := r.CreateLogicalModel(ctx, CreateLogicalModelInput{Name: "rules", Enabled: true, Targets: targets, Rules: rules})
	if err != nil {
		t.Fatal(err)
	}
	model, err := r.GetDispatchModel(ctx, m.Name, []string{m.ID})
	if err != nil {
		t.Fatal(err)
	}
	req := RouteRequest{KeyID: "key", Protocol: "openai", Endpoint: "responses", EstimatedTokens: 20}
	pool, match, err := model.ResolveRules(req)
	if err != nil || match != 1 || len(pool.Targets) != 1 || pool.Targets[0].PhysicalModelID != p[1].ID {
		t.Fatal(pool, match, err)
	}
	for _, q := range []RouteRequest{{KeyID: "other", Protocol: "openai", Endpoint: "responses", EstimatedTokens: 20}, {KeyID: "key", Protocol: "claude", Endpoint: "messages", EstimatedTokens: 20}, {KeyID: "key", Protocol: "openai", Endpoint: "responses", EstimatedTokens: 101}} {
		got, i, e := model.ResolveRules(q)
		if e != nil || i != 2 || len(got.Targets) != 1 || got.Targets[0].PhysicalModelID != p[0].ID {
			t.Fatal(got, i, e)
		}
	}
	model.Targets = pool.Targets[:0]
	if _, i, e := model.ResolveRules(req); e != ErrLogicalModelUnavailable || i != 1 {
		t.Fatal(i, e)
	}
	if _, err = r.UpdateLogicalModel(ctx, m.ID, m.Revision, UpdateLogicalModelInput{Name: m.Name, Enabled: true, Targets: targets[:1], Rules: rules}); err == nil {
		t.Fatal("accepted absent target")
	}
}

func TestGroupTagAndCapabilityRouting(t *testing.T) {
	pool := DispatchModel{Targets: []DispatchTarget{{PhysicalModelID: "A", PolicyJSON: `{"tags":["long"],"capabilities":{"tool_calling":true}}`, MetadataJSON: `{"capabilities":{"streaming":{"state":"supported"}}}`}, {PhysicalModelID: "B", PolicyJSON: `{"tags":["long"],"capabilities":{"streaming":false,"tool_calling":true}}`, MetadataJSON: `{"capabilities":{"streaming":{"state":"supported"}}}`}}}
	pool.Rules = []RouteRule{{KeyGroup: "g", TargetTags: []string{"long"}, Capabilities: []string{"tool_calling"}, RequiredCapabilities: []string{"streaming"}}}
	req := RouteRequest{KeyGroup: "g", Capabilities: []string{"tool_calling"}}
	got, matched, err := pool.ResolveRules(req)
	if err != nil || matched != 1 || len(got.Targets) != 1 || got.Targets[0].PhysicalModelID != "A" {
		t.Fatalf("group/capability: %+v %d %v", got, matched, err)
	}
	req.KeyGroup = "other"
	got, matched, err = pool.ResolveRules(req)
	if err != nil || matched != 0 || len(got.Targets) != 2 {
		t.Fatal("unmatched group")
	}
	req.KeyGroup = "g"
	pool.Rules[0].TargetTags = []string{"missing"}
	_, matched, err = pool.ResolveRules(req)
	if err != ErrLogicalModelUnavailable || matched != 1 {
		t.Fatal("empty matched pool fell through")
	}
}
