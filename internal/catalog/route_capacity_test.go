package catalog

import (
	"context"
	"testing"
)

func TestAutoRouteRefreshManualOverrideAndExpiredCapacity(t *testing.T) {
	repo, _, _, _ := newTestRepository(t)
	ctx := context.Background()
	_, models := createBackendModels(t, repo, "serving", "http://localhost:8928", "served")
	id := models[0].ID
	m, err := repo.CreateLogicalModel(ctx, CreateLogicalModelInput{Name: "route", Enabled: true, Targets: []RouteTargetInput{{PhysicalModelID: id, Enabled: true}}})
	if err != nil {
		t.Fatal(err)
	}
	check := func(auto bool, want int) {
		t.Helper()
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
		_, err := repo.db.ExecContext(ctx, `UPDATE physical_models SET last_seen_at=CAST(unixepoch('subsec')*1000 AS INTEGER)+?, metadata_json=json_object('reported_concurrency',json_object('value',12,'source',?,'confidence','high')) WHERE id=?`, offset, source, id)
		if err != nil {
			t.Fatal(err)
		}
	}
	check(true, 1)
	publish("vllm_kv_cache_max_concurrency", 0)
	check(true, 12)
	publish("llama_total_slots", 0)
	check(true, 1)
	publish("vllm_kv_cache_max_concurrency", -301000)
	check(true, 1)
	_, err = repo.UpdateLogicalModel(ctx, m.ID, m.Revision, UpdateLogicalModelInput{Name: m.Name, Enabled: true, Targets: []RouteTargetInput{{PhysicalModelID: id, Enabled: true, MaxConcurrency: 3}}})
	if err != nil {
		t.Fatal(err)
	}
	publish("vllm_kv_cache_max_concurrency", 0)
	check(false, 3)
}

func TestSchedulerSettingsCASAndDurableRead(t *testing.T) {
	repo, _, _, _ := newTestRepository(t)
	ctx := context.Background()
	s, err := repo.GetSchedulerSettings(ctx)
	if err != nil || s.MaxQueued != 4096 || s.MaxQueueWork != 1048576 {
		t.Fatal(s, err)
	}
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
	if err != nil || got != next {
		t.Fatal(got, err)
	}
}
