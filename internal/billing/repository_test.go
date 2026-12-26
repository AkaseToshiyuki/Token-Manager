package billing

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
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
		`INSERT INTO backends(id, name, base_url, configured_provider, enabled, revision, created_at, updated_at)
         VALUES ('backend-1', 'Backend One', 'http://127.0.0.1:8000', 'auto', 0, 1, 1, 1)`,
		`INSERT INTO physical_models(id, backend_id, upstream_model_id, availability, first_seen_at, last_seen_at)
         VALUES ('physical-1', 'backend-1', 'model-1', 'available', 1, 1)`,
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
	modelCached := int64(80)
	input := CreatePlanInput{
		Name: "Internal CNY", Currency: "CNY",
		Version: VersionInput{
			DefaultInputRate: 100_000, DefaultOutputRate: 200_000,
			ModelRates: []ModelRate{{LogicalModelID: "logical-1", InputRate: 300_000, OutputRate: 400_000, CachedInputRate: &modelCached}},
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
		len(plan.Versions[0].ModelRates) != 1 || plan.Versions[0].ModelRates[0].InputRate != 300_000 ||
		plan.Versions[0].ModelRates[0].CachedInputRate == nil || *plan.Versions[0].ModelRates[0].CachedInputRate != 80 ||
		plan.Versions[0].DefaultCachedInputRate != nil {
		t.Fatalf("created plan=%+v", plan)
	}
	*fixture.now = fixture.now.Add(time.Second)
	versionCached := int64(0)
	updated, err := fixture.repository.CreateVersion(fixture.ctx, plan.ID, 1, VersionInput{
		AllowEstimated: true, DefaultInputRate: 500_000, DefaultOutputRate: 600_000,
		DefaultCachedInputRate: &versionCached,
	})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Revision != 2 || len(updated.Versions) != 2 || updated.Versions[0].Version != 2 || !updated.Versions[0].AllowEstimated ||
		updated.Versions[0].DefaultCachedInputRate == nil || *updated.Versions[0].DefaultCachedInputRate != 0 ||
		len(updated.Versions[0].ModelRates) != 0 {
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
	// 0.2.10：创建 v2 即自动把 key-1 的活跃指派前移到 v2（不选择、不保留
	// 旧版本计费），无需人工改绑。
	*fixture.now = fixture.now.Add(time.Second)
	updated, err := fixture.repository.CreateVersion(fixture.ctx, plan.ID, 1, VersionInput{DefaultInputRate: 300, DefaultOutputRate: 400})
	if err != nil {
		t.Fatal(err)
	}
	migrated, err := fixture.repository.ListAssignments(context.Background())
	if err != nil || len(migrated) != 1 {
		t.Fatalf("assignments after auto-migration=%+v err=%v", migrated, err)
	}
	if migrated[0].ID == first.ID || migrated[0].PricingVersionID != updated.Versions[0].ID {
		t.Fatalf("migrated assignment=%+v, want new id bound to v2", migrated[0])
	}
	var firstUntil sql.NullInt64
	if err := fixture.database.DB().QueryRow(`SELECT valid_until FROM price_assignments WHERE id = ?`, first.ID).Scan(&firstUntil); err != nil || !firstUntil.Valid || firstUntil.Int64 != migrated[0].ValidFrom {
		t.Fatalf("first assignment end=%+v err=%v（应闭合于迁移生效时刻）", firstUntil, err)
	}
	var migrateAudits int
	if err := fixture.database.DB().QueryRow(`SELECT COUNT(*) FROM audit_logs WHERE event_type = 'pricing_assignment.migrate' AND resource_id = 'key-1'`).Scan(&migrateAudits); err != nil || migrateAudits != 1 {
		t.Fatalf("migrate audit count=%d err=%v", migrateAudits, err)
	}
	var versionAuditDetails string
	if err := fixture.database.DB().QueryRow(`SELECT details_json FROM audit_logs WHERE event_type = 'pricing_plan.version' ORDER BY id DESC LIMIT 1`).Scan(&versionAuditDetails); err != nil || !strings.Contains(versionAuditDetails, `"migrated_assignments":1`) {
		t.Fatalf("plan.version audit=%s err=%v", versionAuditDetails, err)
	}
	// 旧版本不再接受新指派：明确返回 version_superseded。
	if _, err := fixture.repository.SetAssignment(fixture.ctx, "key-1", migrated[0].ID, plan.Versions[0].ID); !errors.Is(err, ErrVersionSuperseded) {
		t.Fatalf("superseded version assignment error=%v, want ErrVersionSuperseded", err)
	}
	// 与迁移结果一致的 CAS 继续工作：同版本重复指派为 no changes。
	if _, err := fixture.repository.SetAssignment(fixture.ctx, "key-1", migrated[0].ID, updated.Versions[0].ID); !errors.Is(err, ErrNoChanges) {
		t.Fatalf("same assignment after migration error=%v, want ErrNoChanges", err)
	}
	// 解绑仍可用。
	removed, err := fixture.repository.SetAssignment(fixture.ctx, "key-1", migrated[0].ID, "")
	if err != nil || removed != nil {
		t.Fatalf("remove assignment=%+v err=%v", removed, err)
	}
	assignments, err := fixture.repository.ListAssignments(context.Background())
	if err != nil || len(assignments) != 0 {
		t.Fatalf("assignments after remove=%+v err=%v", assignments, err)
	}
	var setAudits int
	if err := fixture.database.DB().QueryRow(`SELECT COUNT(*) FROM audit_logs WHERE event_type = 'pricing_assignment.set'`).Scan(&setAudits); err != nil || setAudits != 2 {
		t.Fatalf("assignment audit count=%d err=%v（初始 set + 解绑 set）", setAudits, err)
	}
}

func TestRebindingPreservesUnboundInterval(t *testing.T) {
	fixture := newBillingFixture(t)
	plan, err := fixture.repository.CreatePlan(fixture.ctx, CreatePlanInput{Name: "Standard", Currency: "USD"})
	if err != nil {
		t.Fatal(err)
	}
	version := plan.Versions[0].ID
	for _, delay := range []time.Duration{0, -time.Second, time.Hour} {
		first, err := fixture.repository.SetAssignment(fixture.ctx, "key-1", "", version)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fixture.repository.SetAssignment(fixture.ctx, "key-1", first.ID, ""); err != nil {
			t.Fatal(err)
		}
		var end int64
		if err := fixture.database.DB().QueryRow("SELECT valid_until FROM price_assignments WHERE id = ?", first.ID).Scan(&end); err != nil {
			t.Fatal(err)
		}
		*fixture.now = fixture.now.Add(delay)
		second, err := fixture.repository.SetAssignment(fixture.ctx, "key-1", "", version)
		if err != nil {
			t.Fatal(err)
		}
		if want := max(fixture.now.UnixMilli(), end+1); second.ValidFrom != want {
			t.Fatalf("rebind starts at %d, want %d (previous end %d)", second.ValidFrom, want, end)
		}
		if _, err := fixture.repository.SetAssignment(fixture.ctx, "key-1", second.ID, ""); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRepositoryRejectsInvalidPricingInputs(t *testing.T) {
	fixture := newBillingFixture(t)
	tests := []CreatePlanInput{
		{},
		{Name: " bad", Currency: "CNY", Version: VersionInput{}},
		{Name: "bad currency", Currency: "cny", Version: VersionInput{}},
		{Name: "bad rate", Currency: "CNY", Version: VersionInput{DefaultInputRate: -1}},
		{Name: "bad cached rate", Currency: "CNY", Version: VersionInput{DefaultCachedInputRate: int64Ptr(-1)}},
		{Name: "bad model cached rate", Currency: "CNY", Version: VersionInput{
			ModelRates: []ModelRate{{LogicalModelID: "logical-1", CachedInputRate: int64Ptr(-5)}}}},
		{Name: "duplicate model", Currency: "CNY", Version: VersionInput{ModelRates: []ModelRate{{LogicalModelID: "logical-1"}, {LogicalModelID: "logical-1"}}}},
	}
	for _, input := range tests {
		if _, err := fixture.repository.CreatePlan(fixture.ctx, input); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("input=%+v err=%v", input, err)
		}
	}
}

func TestRepositoryGeneratesIdempotentImmutableInvoices(t *testing.T) {
	fixture := newBillingFixture(t)
	plan, err := fixture.repository.CreatePlan(fixture.ctx, CreatePlanInput{
		Name: "Invoice Plan", Currency: "CNY",
		Version: VersionInput{DefaultInputRate: 1_000_000, DefaultOutputRate: 2_000_000},
	})
	if err != nil {
		t.Fatal(err)
	}
	assignment, err := fixture.repository.SetAssignment(fixture.ctx, "key-1", "", plan.Versions[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	pricedAt := fixture.now.UnixMilli() - 1_000
	seedInvoiceLedger(t, fixture.database.DB(), plan.Versions[0].ID, assignment.ID, pricedAt)

	input := GenerateInvoiceInput{
		APIKeyID: "key-1", Currency: "CNY",
		PeriodStart: fixture.now.Add(-time.Hour).UnixMilli(), PeriodEnd: fixture.now.UnixMilli(),
	}
	invoice, err := fixture.repository.GenerateInvoice(fixture.ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if invoice.Status != InvoiceStatusFinalized || invoice.RequestCount != 1 ||
		invoice.InputTokens != 10 || invoice.OutputTokens != 2 || invoice.TotalAmount != 14 ||
		len(invoice.Lines) != 1 || invoice.Lines[0].PricingPlanVersion != 1 || invoice.Lines[0].RequestCount != 1 {
		t.Fatalf("invoice=%+v", invoice)
	}
	// A pre-cache ledger invoiced after the migration already has converted rates.
	if invoice.Lines[0].InputRate != 1_000_000 || invoice.Lines[0].OutputRate != 2_000_000 || invoice.Lines[0].CachedInputRate != nil {
		t.Fatalf("rates were rescaled again: %+v", invoice.Lines[0])
	}
	repeated, err := fixture.repository.GenerateInvoice(fixture.ctx, input)
	if err != nil || repeated.ID != invoice.ID {
		t.Fatalf("repeated invoice=%+v err=%v", repeated, err)
	}
	var auditCount int
	if err := fixture.database.DB().QueryRow(`SELECT COUNT(*) FROM audit_logs WHERE event_type = 'invoice.generate'`).Scan(&auditCount); err != nil || auditCount != 1 {
		t.Fatalf("invoice audit count=%d err=%v", auditCount, err)
	}
	if _, err := fixture.database.DB().Exec(`UPDATE invoices SET total_amount = 99 WHERE id = ?`, invoice.ID); err == nil {
		t.Fatal("finalized invoice was updated")
	}
	if _, err := fixture.database.DB().Exec(`DELETE FROM invoice_items WHERE invoice_id = ?`, invoice.ID); err == nil {
		t.Fatal("invoice item was deleted")
	}

	overlap, err := fixture.repository.GenerateInvoice(fixture.ctx, GenerateInvoiceInput{
		APIKeyID: "key-1", Currency: "CNY",
		PeriodStart: fixture.now.Add(-2 * time.Hour).UnixMilli(), PeriodEnd: fixture.now.UnixMilli(),
	})
	if err != nil || overlap.RequestCount != 0 || overlap.TotalAmount != 0 {
		t.Fatalf("overlap invoice=%+v err=%v", overlap, err)
	}
	listed, err := fixture.repository.ListInvoices(context.Background())
	if err != nil || len(listed) != 2 || listed[0].Lines != nil {
		t.Fatalf("listed invoices=%+v err=%v", listed, err)
	}
}

func TestInvoiceCarriesCacheBreakdown(t *testing.T) {
	fixture := newBillingFixture(t)
	plan, err := fixture.repository.CreatePlan(fixture.ctx, CreatePlanInput{
		Name: "Cache Plan", Currency: "CNY",
		Version: VersionInput{DefaultInputRate: 800, DefaultOutputRate: 2800},
	})
	if err != nil {
		t.Fatal(err)
	}
	assignment, err := fixture.repository.SetAssignment(fixture.ctx, "key-1", "", plan.Versions[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	pricedAt := fixture.now.UnixMilli() - 1_000
	seedInvoiceLedger(t, fixture.database.DB(), plan.Versions[0].ID, assignment.ID, pricedAt)
	// 第二行：input=100（其中 cached=80）、cached_rate=80、cached_input_amount=6。
	statements := []string{
		`INSERT INTO logical_requests(
            id, api_key_id, api_key_revision, protocol, endpoint, logical_model_id,
            priority, status, accepted_at, queued_at, completed_at, http_status,
            attempt_count, input_tokens, output_tokens, total_tokens,
            usage_source, usage_accuracy, finalization_digest
         ) VALUES ('request-invoice-2', 'key-1', 1, 'openai', 'chat_completions', 'logical-1',
            3, 'succeeded', ` + strconv.FormatInt(pricedAt, 10) + `, ` + strconv.FormatInt(pricedAt, 10) + `, ` + strconv.FormatInt(pricedAt, 10) + `, 200, 0, 100, 0, 100, 'upstream', 'exact', zeroblob(32))`,
		`INSERT INTO usage_records(
            request_id, api_key_id, logical_model_id, backend_id, physical_model_id,
            input_tokens, output_tokens, total_tokens, cached_input_tokens, source, accuracy, recorded_at
         ) VALUES ('request-invoice-2', 'key-1', 'logical-1', 'backend-1', 'physical-1',
            100, 0, 100, 80, 'upstream', 'exact', ` + strconv.FormatInt(pricedAt, 10) + `)`,
		`INSERT INTO billing_ledger(
            request_id, api_key_id, logical_model_id, pricing_version_id, price_assignment_id,
            currency, usage_accuracy, input_tokens, output_tokens, total_tokens,
            input_rate, output_rate, input_amount, output_amount, total_amount, priced_at,
            cached_input_tokens, cached_input_rate, cached_input_amount
         ) VALUES ('request-invoice-2', 'key-1', 'logical-1', '` + plan.Versions[0].ID + `', '` + assignment.ID + `', 'CNY', 'exact',
            100, 0, 100, 800, 2800, 22, 0, 22, ` + strconv.FormatInt(pricedAt, 10) + `, 80, 80, 6)`,
	}
	for _, statement := range statements {
		if _, err := fixture.database.DB().Exec(statement); err != nil {
			t.Fatalf("seed cached ledger: %v", err)
		}
	}
	for _, check := range []struct {
		offset time.Duration
		window int
	}{{time.Second, 1}, {24 * time.Hour, 1}, {24*time.Hour + time.Millisecond, 30}, {30 * 24 * time.Hour, 30}, {30*24*time.Hour + time.Millisecond, 112}} {
		fixture.repository.now = func() time.Time { return time.UnixMilli(pricedAt).Add(check.offset) }
		report, err := fixture.repository.Insights(fixture.ctx, "key-1")
		if err != nil || len(report.Hours) != 1 {
			t.Fatal(report, err)
		}
		h := report.Hours[0]
		if h.WindowDays != check.window || h.Currency != "CNY" || h.Requests != 2 || h.Input != 110 || h.Output != 2 || h.Cached != 80 || h.CachedAmount != 6 || h.InputAmount != 32 || h.OutputAmount != 4 || h.Hour != pricedAt/3600000*3600000 {
			t.Fatalf("bad bucket %+v", h)
		}
	}
	fixture.repository.now = func() time.Time { return *fixture.now }

	invoice, err := fixture.repository.GenerateInvoice(fixture.ctx, GenerateInvoiceInput{
		APIKeyID: "key-1", Currency: "CNY",
		PeriodStart: fixture.now.Add(-time.Hour).UnixMilli(), PeriodEnd: fixture.now.UnixMilli(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if invoice.CachedInputTokens != 80 {
		t.Fatalf("invoice cached tokens=%d want 80", invoice.CachedInputTokens)
	}
	if len(invoice.Lines) != 2 {
		t.Fatalf("lines=%+v", invoice.Lines)
	}
	byRequest := map[string]InvoiceLine{}
	for _, line := range invoice.Lines {
		byRequest[line.LogicalModelID+"|"+strconv.FormatInt(line.InputRate, 10)+"|"+fmt.Sprint(line.CachedInputRate == nil)] = line
	}
	legacy, ok := byRequest["logical-1|1000000|true"]
	if !ok || legacy.CachedInputTokens != 0 || legacy.CachedInputRate != nil || legacy.CachedInputAmount != 0 {
		t.Fatalf("legacy line=%+v ok=%v", legacy, ok)
	}
	cached, ok := byRequest["logical-1|800|false"]
	if !ok || cached.CachedInputTokens != 80 || cached.CachedInputRate == nil || *cached.CachedInputRate != 80 || cached.CachedInputAmount != 6 {
		t.Fatalf("cached line=%+v ok=%v", cached, ok)
	}
}

func TestRepositoryRejectsInvalidInvoiceInputs(t *testing.T) {
	fixture := newBillingFixture(t)
	now := fixture.now.UnixMilli()
	inputs := []GenerateInvoiceInput{
		{},
		{APIKeyID: "missing", Currency: "cny", PeriodStart: now - 1, PeriodEnd: now},
		{APIKeyID: "key-1", Currency: "CNY", PeriodStart: now, PeriodEnd: now},
		{APIKeyID: "key-1", Currency: "CNY", PeriodStart: now - 1, PeriodEnd: now + 1},
		{APIKeyID: "key-1", Currency: "CNY", PeriodStart: now - maximumInvoicePeriod - 1, PeriodEnd: now},
	}
	for _, input := range inputs {
		if _, err := fixture.repository.GenerateInvoice(fixture.ctx, input); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("input=%+v err=%v", input, err)
		}
	}
}

func int64Ptr(value int64) *int64 { return &value }

func seedInvoiceLedger(t *testing.T, database *sql.DB, versionID, assignmentID string, pricedAt int64) {
	t.Helper()
	statements := []struct {
		query string
		args  []any
	}{
		{`INSERT INTO logical_requests(
            id, api_key_id, api_key_revision, protocol, endpoint, logical_model_id,
            priority, status, accepted_at, queued_at, completed_at, http_status,
            attempt_count, input_tokens, output_tokens, total_tokens,
            usage_source, usage_accuracy, finalization_digest
         ) VALUES ('request-invoice-1', 'key-1', 1, 'openai', 'chat_completions', 'logical-1',
            3, 'succeeded', ?, ?, ?, 200, 0, 10, 2, 12, 'upstream', 'exact', zeroblob(32))`, []any{pricedAt, pricedAt, pricedAt}},
		{`INSERT INTO usage_records(
            request_id, api_key_id, logical_model_id, backend_id, physical_model_id,
            input_tokens, output_tokens, total_tokens, source, accuracy, recorded_at
         ) VALUES ('request-invoice-1', 'key-1', 'logical-1', 'backend-1', 'physical-1',
            10, 2, 12, 'upstream', 'exact', ?)`, []any{pricedAt}},
		{`INSERT INTO billing_ledger(
            request_id, api_key_id, logical_model_id, pricing_version_id, price_assignment_id,
            currency, usage_accuracy, input_tokens, output_tokens, total_tokens,
            input_rate, output_rate, input_amount, output_amount, total_amount, priced_at
         ) VALUES ('request-invoice-1', 'key-1', 'logical-1', ?, ?, 'CNY', 'exact',
            10, 2, 12, 1000000, 2000000, 10, 4, 14, ?)`, []any{versionID, assignmentID, pricedAt}},
	}
	for _, statement := range statements {
		if _, err := database.Exec(statement.query, statement.args...); err != nil {
			t.Fatalf("seed invoice ledger: %v", err)
		}
	}
}

// 0.2.10：创建新版本即自动前移该方案全部活跃指派；多 key 批量迁移
// 同事务原子完成，无指派方案创建版本不受影响。
func TestCreateVersionMigratesAllActiveAssignments(t *testing.T) {
	fixture := newBillingFixture(t)
	for index, keyID := range []string{"key-2", "key-3"} {
		if _, err := fixture.database.DB().Exec(
			`INSERT INTO api_keys(id, name, public_id, priority, status, revision, created_at, updated_at)
             VALUES (?, ?, ?, 3, 'active', 1, 1, 1)`, keyID, keyID, fmt.Sprintf("AbCdEfGhIjKlMnO%d", index)); err != nil {
			t.Fatal(err)
		}
	}
	plan, err := fixture.repository.CreatePlan(fixture.ctx, CreatePlanInput{
		Name: "Standard", Currency: "USD",
		Version: VersionInput{DefaultInputRate: 100, DefaultOutputRate: 200},
	})
	if err != nil {
		t.Fatal(err)
	}
	v1 := plan.Versions[0].ID
	for _, keyID := range []string{"key-1", "key-2", "key-3"} {
		if _, err := fixture.repository.SetAssignment(fixture.ctx, keyID, "", v1); err != nil {
			t.Fatalf("assign %s: %v", keyID, err)
		}
	}
	*fixture.now = fixture.now.Add(time.Second)
	updated, err := fixture.repository.CreateVersion(fixture.ctx, plan.ID, 1, VersionInput{DefaultInputRate: 300, DefaultOutputRate: 400})
	if err != nil {
		t.Fatal(err)
	}
	v2 := updated.Versions[0].ID
	// 三个活跃指派全部前移到 v2，无旧版活跃指派残留。
	assignments, err := fixture.repository.ListAssignments(context.Background())
	if err != nil || len(assignments) != 3 {
		t.Fatalf("assignments after migration=%+v err=%v", assignments, err)
	}
	for _, item := range assignments {
		if item.PricingVersionID != v2 {
			t.Fatalf("assignment %+v still on old version", item)
		}
	}
	// 旧 assignment 全部闭合；账本/发票未被触碰（本用例无计费行）。
	var stale int
	if err := fixture.database.DB().QueryRow(
		`SELECT COUNT(*) FROM price_assignments WHERE pricing_version_id = ? AND valid_until IS NULL`, v1).Scan(&stale); err != nil || stale != 0 {
		t.Fatalf("stale active assignments=%d err=%v", stale, err)
	}
	var closed int
	if err := fixture.database.DB().QueryRow(
		`SELECT COUNT(*) FROM price_assignments WHERE pricing_version_id = ? AND valid_until IS NOT NULL`, v1).Scan(&closed); err != nil || closed != 3 {
		t.Fatalf("closed old assignments=%d err=%v", closed, err)
	}
	// 逐 key 迁移审计 + plan.version 审计中的受影响 key 数。
	var migrateAudits int
	if err := fixture.database.DB().QueryRow(
		`SELECT COUNT(*) FROM audit_logs WHERE event_type = 'pricing_assignment.migrate'`).Scan(&migrateAudits); err != nil || migrateAudits != 3 {
		t.Fatalf("migrate audit count=%d err=%v", migrateAudits, err)
	}
	var details string
	if err := fixture.database.DB().QueryRow(
		`SELECT details_json FROM audit_logs WHERE event_type = 'pricing_plan.version' ORDER BY id DESC LIMIT 1`).Scan(&details); err != nil || !strings.Contains(details, `"migrated_assignments":3`) {
		t.Fatalf("plan.version audit=%s err=%v", details, err)
	}
	// 无指派方案创建新版本不报错（迁移空集）。
	empty, err := fixture.repository.CreatePlan(fixture.ctx, CreatePlanInput{
		Name: "Empty Plan", Currency: "USD",
		Version: VersionInput{DefaultInputRate: 10, DefaultOutputRate: 20},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.repository.CreateVersion(fixture.ctx, empty.ID, 1, VersionInput{DefaultInputRate: 20, DefaultOutputRate: 40}); err != nil {
		t.Fatalf("create version without assignments: %v", err)
	}
}

// 新计费按迁移后版本价：迁移生效时刻之后的请求按 v2 费率入账。
func TestMigratedAssignmentPricesFutureRequestsAtNewVersion(t *testing.T) {
	fixture := newBillingFixture(t)
	plan, err := fixture.repository.CreatePlan(fixture.ctx, CreatePlanInput{
		Name: "Standard", Currency: "USD",
		Version: VersionInput{DefaultInputRate: 100, DefaultOutputRate: 200},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.repository.SetAssignment(fixture.ctx, "key-1", "", plan.Versions[0].ID); err != nil {
		t.Fatal(err)
	}
	*fixture.now = fixture.now.Add(time.Second)
	updated, err := fixture.repository.CreateVersion(fixture.ctx, plan.ID, 1, VersionInput{DefaultInputRate: 300, DefaultOutputRate: 400})
	if err != nil {
		t.Fatal(err)
	}
	effective := fixture.repository.now().UTC().UnixMilli()
	var versionID string
	if err := fixture.database.DB().QueryRow(
		`SELECT pricing_version_id FROM price_assignments
         WHERE api_key_id = 'key-1' AND valid_from <= ? AND (valid_until IS NULL OR valid_until > ?)`,
		effective, effective).Scan(&versionID); err != nil {
		t.Fatal(err)
	}
	if versionID != updated.Versions[0].ID {
		t.Fatalf("effective version after migration=%q, want v2 %q", versionID, updated.Versions[0].ID)
	}
}
