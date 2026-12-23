package catalog

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"
)

func createBackendModels(t *testing.T, repository *Repository, name, baseURL string, modelIDs ...string) (Backend, []PhysicalModel) {
	t.Helper()
	discovered := make([]DiscoveredModel, len(modelIDs))
	for index, modelID := range modelIDs {
		discovered[index] = DiscoveredModel{UpstreamModelID: modelID, MetadataJSON: "{}"}
	}
	backend, err := repository.CreateFromVerifiedProbe(context.Background(), CreateVerifiedBackendInput{
		Name: name, BaseURL: baseURL, ConfiguredProvider: ProviderAuto,
		Credential: NoCredential(), Probe: verifiedSnapshot(repository.now().Add(-time.Millisecond), discovered),
	})
	if err != nil {
		t.Fatal(err)
	}
	models, err := repository.ListModels(context.Background(), backend.ID)
	if err != nil {
		t.Fatal(err)
	}
	return backend, models
}

func TestLogicalModelCRUDIsAtomicRevisionedAndAudited(t *testing.T) {
	repository, database, clock, _ := newTestRepository(t)
	ctx := context.Background()
	firstBackend, firstModels := createBackendModels(t, repository, "pool-a", "http://localhost:8600", "model-a", "model-b")
	_, secondModels := createBackendModels(t, repository, "pool-b", "http://localhost:8601", "model-a")

	created, err := repository.CreateLogicalModel(ctx, CreateLogicalModelInput{
		Name: "chat/default", Description: "Default chat pool", Enabled: true,
		Targets: []RouteTargetInput{
			{PhysicalModelID: secondModels[0].ID, Enabled: true, Weight: 200, MaxConcurrency: 4},
			{PhysicalModelID: firstModels[0].ID, Enabled: true},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if created.Revision != 1 || !created.Enabled || len(created.Targets) != 2 {
		t.Fatalf("created LogicalModel = %+v", created)
	}
	if created.Targets[0].PhysicalModelID > created.Targets[1].PhysicalModelID {
		t.Fatalf("RouteTargets are not stable: %+v", created.Targets)
	}
	for _, target := range created.Targets {
		if target.BackendName == "" || target.BackendID == "" || target.UpstreamModelID == "" {
			t.Fatalf("incomplete safe target projection: %+v", target)
		}
		if target.Weight == 0 || target.MaxConcurrency == 0 {
			t.Fatalf("target defaults were not applied: %+v", target)
		}
	}
	if _, err := repository.CreateLogicalModel(ctx, CreateLogicalModelInput{
		Name: created.Name, Enabled: false,
		Targets: []RouteTargetInput{{PhysicalModelID: firstModels[1].ID}},
	}); !errors.Is(err, ErrLogicalModelConflict) {
		t.Fatalf("duplicate LogicalModel error = %v", err)
	}

	clock.Advance(time.Millisecond)
	updated, err := repository.UpdateLogicalModel(ctx, created.ID, created.Revision, UpdateLogicalModelInput{
		Name: "chat/primary", Description: "Renamed", Enabled: true,
		Targets: []RouteTargetInput{{PhysicalModelID: firstModels[1].ID, Enabled: true, Weight: 80, MaxConcurrency: 2}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Revision != 2 || updated.Name != "chat/primary" || len(updated.Targets) != 1 ||
		updated.Targets[0].PhysicalModelID != firstModels[1].ID {
		t.Fatalf("updated LogicalModel = %+v", updated)
	}
	if _, err := repository.UpdateLogicalModel(ctx, created.ID, 1, UpdateLogicalModelInput{
		Name: updated.Name, Description: updated.Description, Enabled: updated.Enabled,
		Targets: []RouteTargetInput{{PhysicalModelID: firstModels[1].ID, Enabled: true, Weight: 80, MaxConcurrency: 2}},
	}); !errors.Is(err, ErrRevisionConflict) {
		t.Fatalf("stale LogicalModel update error = %v", err)
	}
	if _, err := repository.UpdateLogicalModel(ctx, created.ID, updated.Revision, UpdateLogicalModelInput{
		Name: updated.Name, Description: updated.Description, Enabled: updated.Enabled,
		Targets: []RouteTargetInput{{PhysicalModelID: firstModels[1].ID, Enabled: true, Weight: 80, MaxConcurrency: 2}},
	}); !errors.Is(err, ErrNoChanges) {
		t.Fatalf("no-op LogicalModel update error = %v", err)
	}

	listed, err := repository.ListLogicalModels(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 || listed[0].ID != created.ID {
		t.Fatalf("LogicalModel list = %+v", listed)
	}
	clock.Advance(time.Millisecond)
	if err := repository.ArchiveLogicalModel(ctx, created.ID, updated.Revision); err != nil {
		t.Fatal(err)
	}
	if _, err := repository.GetLogicalModel(ctx, created.ID); !errors.Is(err, ErrLogicalModelNotFound) {
		t.Fatalf("archived LogicalModel get error = %v", err)
	}
	var targetEnabled int
	if err := database.DB().QueryRowContext(ctx, `
SELECT enabled FROM route_targets WHERE logical_model_id = ?`, created.ID).Scan(&targetEnabled); err != nil {
		t.Fatal(err)
	}
	if targetEnabled != 0 {
		t.Fatal("archive retained enabled RouteTarget")
	}
	var auditCount int
	if err := database.DB().QueryRowContext(ctx, `
SELECT COUNT(*) FROM audit_logs
WHERE resource_type = 'logical_model' AND resource_id = ?
  AND event_type IN ('logical_model.create', 'logical_model.update', 'logical_model.archive')`, created.ID).Scan(&auditCount); err != nil {
		t.Fatal(err)
	}
	if auditCount != 3 {
		t.Fatalf("LogicalModel audit count = %d, want 3", auditCount)
	}
	var backendURL string
	if err := database.DB().QueryRowContext(ctx, `SELECT base_url FROM backends WHERE id = ?`, firstBackend.ID).Scan(&backendURL); err != nil {
		t.Fatal(err)
	}
	rows, err := database.DB().QueryContext(ctx, `
SELECT details_json FROM audit_logs WHERE resource_type = 'logical_model'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var details string
		if err := rows.Scan(&details); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(details, backendURL) || strings.Contains(details, "chat/primary") {
			t.Fatalf("LogicalModel audit leaked configuration: %s", details)
		}
	}
}

func TestLogicalModelValidationAndReferenceBoundary(t *testing.T) {
	repository, _, _, _ := newTestRepository(t)
	_, models := createBackendModels(t, repository, "validation", "http://localhost:8610", "model-a")
	validTarget := RouteTargetInput{PhysicalModelID: models[0].ID, Enabled: true, Weight: 100, MaxConcurrency: 1}
	tests := []struct {
		name  string
		input CreateLogicalModelInput
	}{
		{name: "empty name", input: CreateLogicalModelInput{Targets: []RouteTargetInput{validTarget}}},
		{name: "unsafe name", input: CreateLogicalModelInput{Name: "../secret", Targets: []RouteTargetInput{validTarget}}},
		{name: "unicode name", input: CreateLogicalModelInput{Name: "模型", Targets: []RouteTargetInput{validTarget}}},
		{name: "empty targets", input: CreateLogicalModelInput{Name: "empty"}},
		{name: "enabled without target", input: CreateLogicalModelInput{Name: "disabled-target", Enabled: true, Targets: []RouteTargetInput{{PhysicalModelID: models[0].ID}}}},
		{name: "duplicate target", input: CreateLogicalModelInput{Name: "duplicate", Targets: []RouteTargetInput{validTarget, validTarget}}},
		{name: "bad weight", input: CreateLogicalModelInput{Name: "weight", Targets: []RouteTargetInput{{PhysicalModelID: models[0].ID, Weight: 1001}}}},
		{name: "unknown physical", input: CreateLogicalModelInput{Name: "unknown", Targets: []RouteTargetInput{{PhysicalModelID: "missing", Enabled: true}}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := repository.CreateLogicalModel(context.Background(), test.input); !errors.Is(err, ErrInvalidInput) {
				t.Fatalf("CreateLogicalModel error = %v, want invalid input", err)
			}
		})
	}
}

func TestLogicalModelAuditFailureRollsBackMutation(t *testing.T) {
	repository, database, _, _ := newTestRepository(t)
	_, models := createBackendModels(t, repository, "audit", "http://localhost:8620", "model-a")
	if _, err := database.DB().Exec(`
CREATE TRIGGER reject_logical_model_audit
BEFORE INSERT ON audit_logs
WHEN NEW.resource_type = 'logical_model'
BEGIN
    SELECT RAISE(ABORT, 'reject logical model audit');
END;`); err != nil {
		t.Fatal(err)
	}
	_, err := repository.CreateLogicalModel(context.Background(), CreateLogicalModelInput{
		Name: "must-rollback", Enabled: true,
		Targets: []RouteTargetInput{{PhysicalModelID: models[0].ID, Enabled: true}},
	})
	if err == nil {
		t.Fatal("LogicalModel creation succeeded despite audit failure")
	}
	var modelCount, targetCount int
	if err := database.DB().QueryRow(`SELECT COUNT(*) FROM logical_models`).Scan(&modelCount); err != nil {
		t.Fatal(err)
	}
	if err := database.DB().QueryRow(`SELECT COUNT(*) FROM route_targets`).Scan(&targetCount); err != nil {
		t.Fatal(err)
	}
	if modelCount != 0 || targetCount != 0 {
		t.Fatalf("audit rollback left models/targets = %d/%d", modelCount, targetCount)
	}
}

func TestLogicalModelSchemaGuardsIdentityRevisionAndArchive(t *testing.T) {
	repository, database, _, _ := newTestRepository(t)
	_, models := createBackendModels(t, repository, "schema", "http://localhost:8630", "model-a")
	created, err := repository.CreateLogicalModel(context.Background(), CreateLogicalModelInput{
		Name: "schema-model", Enabled: true,
		Targets: []RouteTargetInput{{PhysicalModelID: models[0].ID, Enabled: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	checks := []struct {
		name string
		stmt string
		args []any
	}{
		{name: "revision skip", stmt: `UPDATE logical_models SET revision = revision + 2 WHERE id = ?`, args: []any{created.ID}},
		{name: "identity change", stmt: `UPDATE logical_models SET id = 'other', revision = revision + 1 WHERE id = ?`, args: []any{created.ID}},
		{name: "target identity change", stmt: `UPDATE route_targets SET physical_model_id = 'other' WHERE logical_model_id = ?`, args: []any{created.ID}},
	}
	for _, check := range checks {
		t.Run(check.name, func(t *testing.T) {
			if _, err := database.DB().Exec(check.stmt, check.args...); err == nil {
				t.Fatal("schema accepted forbidden direct mutation")
			}
		})
	}
	if _, err := database.DB().Exec(`
UPDATE logical_models SET enabled = 0, archived_at = updated_at, revision = revision + 1
WHERE id = ?`, created.ID); err != nil {
		t.Fatalf("schema-valid archive: %v", err)
	}
	if _, err := database.DB().Exec(`
UPDATE route_targets SET enabled = 1 WHERE logical_model_id = ?`, created.ID); err == nil {
		t.Fatal("schema allowed enabling target of archived LogicalModel")
	}
	if _, err := database.DB().Exec(`
UPDATE route_targets SET weight = weight + 1 WHERE logical_model_id = ?`, created.ID); err == nil {
		t.Fatal("schema allowed mutating target of archived LogicalModel")
	}
	var integrity string
	if err := database.DB().QueryRow("PRAGMA integrity_check").Scan(&integrity); err != nil || integrity != "ok" {
		t.Fatalf("integrity_check = %q / %v", integrity, err)
	}
	rows, err := database.DB().Query("PRAGMA foreign_key_check")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if rows.Next() {
		var table string
		var rowID sql.NullInt64
		var parent string
		var foreignKey int
		_ = rows.Scan(&table, &rowID, &parent, &foreignKey)
		t.Fatalf("foreign key violation: %s/%v/%s/%d", table, rowID, parent, foreignKey)
	}
}

func TestLogicalModelConcurrentUpdateHasSingleCASWinner(t *testing.T) {
	repository, _, _, _ := newTestRepository(t)
	_, models := createBackendModels(t, repository, "concurrent", "http://localhost:8640", "model-a")
	created, err := repository.CreateLogicalModel(context.Background(), CreateLogicalModelInput{
		Name: "concurrent-model", Enabled: true,
		Targets: []RouteTargetInput{{PhysicalModelID: models[0].ID, Enabled: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, name := range []string{"winner-a", "winner-b"} {
		name := name
		go func() {
			<-start
			_, err := repository.UpdateLogicalModel(context.Background(), created.ID, created.Revision, UpdateLogicalModelInput{
				Name: name, Enabled: true,
				Targets: []RouteTargetInput{{PhysicalModelID: models[0].ID, Enabled: true}},
			})
			results <- err
		}()
	}
	close(start)
	var successes, conflicts int
	for range 2 {
		err := <-results
		switch {
		case err == nil:
			successes++
		case errors.Is(err, ErrRevisionConflict):
			conflicts++
		default:
			t.Fatalf("concurrent update error = %v", err)
		}
	}
	if successes != 1 || conflicts != 1 {
		t.Fatalf("concurrent results success/conflict = %d/%d", successes, conflicts)
	}
	current, err := repository.GetLogicalModel(context.Background(), created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if current.Revision != created.Revision+1 || current.Name != "winner-a" && current.Name != "winner-b" {
		t.Fatalf("concurrent LogicalModel = %+v", current)
	}
}

func TestPerformanceSlotsRespectSharedAutoAndPerRouteManualLimits(t *testing.T) {
	repo, _, _, _ := newTestRepository(t)
	_, models := createBackendModels(t, repo, "pool", "http://localhost:8600", "a", "b")
	for _, name := range []string{"first", "second"} {
		_, err := repo.CreateLogicalModel(t.Context(), CreateLogicalModelInput{Name: name, Enabled: true, Targets: []RouteTargetInput{
			{PhysicalModelID: models[0].ID, Enabled: true},
			{PhysicalModelID: models[1].ID, Enabled: true, MaxConcurrency: 4},
		}})
		if err != nil {
			t.Fatal(err)
		}
	}
	resources, err := repo.PerformanceResources(t.Context(), repo.now())
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range resources {
		if r.Kind == "backend" {
			if r.Slots != 9 {
				t.Fatalf("want 1 shared + 2 × 4 manual, got %d", r.Slots)
			}
			return
		}
	}
	t.Fatal("missing backend")
}
