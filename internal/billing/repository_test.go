package billing

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/store"
)

type incrementingReader struct{ value byte }

func (reader *incrementingReader) Read(buffer []byte) (int, error) {
	reader.value++
	for index := range buffer {
		buffer[index] = reader.value
	}
	return len(buffer), nil
}

type billingFixture struct {
	repository *Repository
	database   *store.Store
	now        *time.Time
	ctx        context.Context
}

func newBillingFixture(t *testing.T) billingFixture {
	t.Helper()
	database, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "billing.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	statements := []string{
		`INSERT INTO admin_users(id, username, display_name, role, password_hash, active, password_changed_at, created_at, updated_at)
         VALUES ('owner-1', 'owner', 'Owner', 'owner', 'hash', 1, 1, 1, 1)`,
		`INSERT INTO logical_models(id, name, enabled, revision, created_at, updated_at)
         VALUES ('logical-1', 'logical/chat', 1, 1, 1, 1)`,
		`INSERT INTO api_keys(id, name, public_id, priority, status, revision, created_at, updated_at)
         VALUES ('key-1', 'Agent Team', 'AbCdEfGhIjKlMnOp', 3, 'active', 1, 1, 1)`,
	}
	for _, statement := range statements {
		if _, err := database.DB().Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	now := time.UnixMilli(1_700_000_000_000).UTC()
	repository, err := NewRepository(database.DB(), WithClock(func() time.Time { return now }), WithRandom(&incrementingReader{}))
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithAuditMetadata(context.Background(), AuditMetadata{ActorAdminID: "owner-1", RequestID: "request-1", RemoteAddr: "local"})
	return billingFixture{repository: repository, database: database, now: &now, ctx: ctx}
}

func TestRepositoryCreatesImmutablePlansAndVersionsWithAudit(t *testing.T) {
	fixture := newBillingFixture(t)
	input := CreatePlanInput{
		Name: "Internal CNY", Currency: "CNY",
		Version: VersionInput{
			DefaultInputRate: 100_000, DefaultOutputRate: 200_000,
			ModelRates: []ModelRate{{LogicalModelID: "logical-1", InputRate: 300_000, OutputRate: 400_000}},
		},
	}
	if _, err := fixture.repository.CreatePlan(context.Background(), input); !errors.Is(err, ErrForbidden) {
		t.Fatalf("unattributed create error=%v", err)
	}
	plan, err := fixture.repository.CreatePlan(fixture.ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Revision != 1 || len(plan.Versions) != 1 || plan.Versions[0].Version != 1 ||
		len(plan.Versions[0].ModelRates) != 1 || plan.Versions[0].ModelRates[0].InputRate != 300_000 {
		t.Fatalf("created plan=%+v", plan)
	}
	*fixture.now = fixture.now.Add(time.Second)
	updated, err := fixture.repository.CreateVersion(fixture.ctx, plan.ID, 1, VersionInput{
		AllowEstimated: true, DefaultInputRate: 500_000, DefaultOutputRate: 600_000,
	})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Revision != 2 || len(updated.Versions) != 2 || updated.Versions[0].Version != 2 || !updated.Versions[0].AllowEstimated {
		t.Fatalf("updated plan=%+v", updated)
	}
	if _, err := fixture.repository.CreateVersion(fixture.ctx, plan.ID, 1, input.Version); !errors.Is(err, ErrRevisionConflict) {
		t.Fatalf("stale version error=%v", err)
	}
	if _, err := fixture.database.DB().Exec(`UPDATE pricing_versions SET default_input_rate = 9 WHERE id = ?`, plan.Versions[0].ID); err == nil {
		t.Fatal("immutable pricing version was updated")
	}
	listed, err := fixture.repository.ListPlans(context.Background())
	if err != nil || len(listed) != 1 || len(listed[0].Versions) != 2 {
		t.Fatalf("listed plans=%+v err=%v", listed, err)
	}
	var audits int
	if err := fixture.database.DB().QueryRow(`SELECT COUNT(*) FROM audit_logs WHERE event_type IN ('pricing_plan.create', 'pricing_plan.version')`).Scan(&audits); err != nil || audits != 2 {
		t.Fatalf("pricing audit count=%d err=%v", audits, err)
	}
}

func TestRepositoryAssignmentCASHistoryAndSafeProjection(t *testing.T) {
	fixture := newBillingFixture(t)
	plan, err := fixture.repository.CreatePlan(fixture.ctx, CreatePlanInput{
		Name: "Standard", Currency: "USD",
		Version: VersionInput{DefaultInputRate: 100, DefaultOutputRate: 200},
	})
	if err != nil {
		t.Fatal(err)
	}
	first, err := fixture.repository.SetAssignment(fixture.ctx, "key-1", "", plan.Versions[0].ID)
	if err != nil || first == nil || first.APIKeyPrefix == "" || first.PlanName != "Standard" {
		t.Fatalf("first assignment=%+v err=%v", first, err)
	}
	if _, err := fixture.repository.SetAssignment(fixture.ctx, "key-1", "wrong-assignment", plan.Versions[0].ID); !errors.Is(err, ErrRevisionConflict) {
		t.Fatalf("assignment CAS error=%v", err)
	}
	if _, err := fixture.repository.SetAssignment(fixture.ctx, "key-1", first.ID, plan.Versions[0].ID); !errors.Is(err, ErrNoChanges) {
		t.Fatalf("same assignment error=%v", err)
	}
	*fixture.now = fixture.now.Add(time.Second)
	updated, err := fixture.repository.CreateVersion(fixture.ctx, plan.ID, 1, VersionInput{DefaultInputRate: 300, DefaultOutputRate: 400})
	if err != nil {
		t.Fatal(err)
	}
	second, err := fixture.repository.SetAssignment(fixture.ctx, "key-1", first.ID, updated.Versions[0].ID)
	if err != nil || second == nil || second.ID == first.ID || second.ValidFrom <= first.ValidFrom {
		t.Fatalf("second assignment=%+v err=%v", second, err)
	}
	assignments, err := fixture.repository.ListAssignments(context.Background())
	if err != nil || len(assignments) != 1 || assignments[0].ID != second.ID {
		t.Fatalf("current assignments=%+v err=%v", assignments, err)
	}
	var firstUntil sql.NullInt64
	if err := fixture.database.DB().QueryRow(`SELECT valid_until FROM price_assignments WHERE id = ?`, first.ID).Scan(&firstUntil); err != nil || !firstUntil.Valid || firstUntil.Int64 != second.ValidFrom {
		t.Fatalf("first assignment end=%+v err=%v", firstUntil, err)
	}
	removed, err := fixture.repository.SetAssignment(fixture.ctx, "key-1", second.ID, "")
	if err != nil || removed != nil {
		t.Fatalf("remove assignment=%+v err=%v", removed, err)
	}
	assignments, err = fixture.repository.ListAssignments(context.Background())
	if err != nil || len(assignments) != 0 {
		t.Fatalf("assignments after remove=%+v err=%v", assignments, err)
	}
	var audits int
	if err := fixture.database.DB().QueryRow(`SELECT COUNT(*) FROM audit_logs WHERE event_type = 'pricing_assignment.set'`).Scan(&audits); err != nil || audits != 3 {
		t.Fatalf("assignment audit count=%d err=%v", audits, err)
	}
}

func TestRepositoryRejectsInvalidPricingInputs(t *testing.T) {
	fixture := newBillingFixture(t)
	tests := []CreatePlanInput{
		{},
		{Name: " bad", Currency: "CNY", Version: VersionInput{}},
		{Name: "bad currency", Currency: "cny", Version: VersionInput{}},
		{Name: "bad rate", Currency: "CNY", Version: VersionInput{DefaultInputRate: -1}},
		{Name: "duplicate model", Currency: "CNY", Version: VersionInput{ModelRates: []ModelRate{{LogicalModelID: "logical-1"}, {LogicalModelID: "logical-1"}}}},
	}
	for _, input := range tests {
		if _, err := fixture.repository.CreatePlan(fixture.ctx, input); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("input=%+v err=%v", input, err)
		}
	}
}
