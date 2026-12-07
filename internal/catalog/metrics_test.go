package catalog

import (
	"context"
	"testing"
)

func TestMetricsTargetsIntersectSharingAndModelGrants(t *testing.T) {
	repo, _, _, _ := newTestRepository(t)
	ctx := context.Background()
	b, pm := createBackendModels(t, repo, "first", "http://localhost:8000", "one", "two")
	b2, pm2 := createBackendModels(t, repo, "second", "http://localhost:8001", "three")
	m, err := repo.CreateLogicalModel(ctx, CreateLogicalModelInput{Name: "shared", Enabled: true, Targets: []RouteTargetInput{{PhysicalModelID: pm[0].ID, Enabled: true}, {PhysicalModelID: pm[1].ID, Enabled: true}, {PhysicalModelID: pm2[0].ID, Enabled: true}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		grants, shared []string
		selector       string
		count          int
	}{
		{nil, []string{b.ID}, "", 0}, {[]string{"other"}, []string{b.ID}, "", 0}, {[]string{m.ID}, nil, "", 0},
		{[]string{m.ID}, []string{b.ID}, "", 1}, {[]string{m.ID}, []string{b.ID, b2.ID}, "", 2},
		{[]string{m.ID}, []string{b.ID}, b2.ID, 0}, {[]string{m.ID}, []string{b.ID, b2.ID}, b2.ID, 1},
	} {
		targets, err := repo.MetricsTargets(ctx, tc.grants, tc.shared, tc.selector)
		if err != nil || len(targets) != tc.count || tc.selector != "" && len(targets) > 0 && targets[0].BackendID != tc.selector {
			t.Fatalf("%+v: %+v %v", tc, targets, err)
		}
	}
}
