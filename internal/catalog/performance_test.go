package catalog

import (
	"context"
	"testing"
)

func TestPerformanceIncludesIdleAndDisabledResources(t *testing.T) {
	repo, _, _, _ := newTestRepository(t)
	_, models := createBackendModels(t, repo, "backend", "http://localhost:8600", "physical")
	for _, v := range []struct {
		name    string
		enabled bool
	}{{"running", true}, {"paused", false}} {
		if _, err := repo.CreateLogicalModel(context.Background(), CreateLogicalModelInput{Name: v.name, Enabled: v.enabled, Targets: []RouteTargetInput{{PhysicalModelID: models[0].ID, Enabled: true}}}); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := repo.PerformanceResources(context.Background(), repo.now())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 {
		t.Fatalf("resources: %+v", rows)
	}
	for _, r := range rows {
		if r.RPM != 0 || r.Name == "paused" && r.State != "disabled" || r.Name == "backend" && r.Kind != "backend" {
			t.Fatalf("row: %+v", r)
		}
	}
}
