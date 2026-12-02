package catalog

import (
	"context"
	"testing"
)

func TestModelWindowAccountsForEveryRoutableTarget(t *testing.T) {
	repo, _, _, _ := newTestRepository(t)
	ctx := context.Background()
	_, models := createBackendModels(t, repo, "serving", "http://localhost:8919", "a", "b", "disabled")
	targets := make([]RouteTargetInput, 0, len(models))
	for _, p := range models {
		targets = append(targets, RouteTargetInput{PhysicalModelID: p.ID, Enabled: p.UpstreamModelID != "disabled"})
	}
	m, err := repo.CreateLogicalModel(ctx, CreateLogicalModelInput{Name: "logical", Enabled: true, Targets: targets})
	if err != nil {
		t.Fatal(err)
	}
	set := func(index int, metadata string) {
		t.Helper()
		if _, err := repo.db.ExecContext(ctx, "UPDATE physical_models SET metadata_json=? WHERE id=?", metadata, models[index].ID); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want int64) {
		t.Helper()
		rows, err := repo.ListRoutableLogicalModels(ctx, []string{m.ID})
		if err != nil || len(rows) != 1 || rows[0].ContextLength != want {
			t.Fatalf("list = %+v, %v; want window %d", rows, err, want)
		}
	}
	const known = `{"runtime_context_window":{"source":"models_max_model_len","confidence":"high","value":16384}}`
	set(0, known)
	set(1, `{"runtime_context_window":{"source":"models_max_model_len","confidence":"high","value":8192}}`)
	check(8192) // The disabled target has no evidence but cannot receive requests.
	for _, unknown := range []string{
		`{}`, `{"context_window_tokens":{"source":"models_endpoint","confidence":"high","value":131072}}`,
		`{"runtime_context_window":{"source":"models_max_model_len","confidence":"high","value":"8192"}}`,
		`{"runtime_context_window":{"source":"models_max_model_len","confidence":"high","value":2147483648}}`,
		`{"runtime_context_window":{"source":"llama_props_slot_n_ctx","confidence":"high","value":8192}}`,
		`not-json`,
	} {
		set(1, unknown)
		check(0)
	}
	set(1, known)
	check(16384)
}
