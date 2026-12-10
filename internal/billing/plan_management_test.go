package billing

import (
	"context"
	"errors"
	"testing"
)

func newNamedPlan(t *testing.T, fixture billingFixture, name string) Plan {
	t.Helper()
	plan, err := fixture.repository.CreatePlan(fixture.ctx, CreatePlanInput{
		Name: name, Currency: "CNY",
		Version: VersionInput{DefaultInputRate: 100, DefaultOutputRate: 200},
	})
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func TestRepositoryUpdatePlanRenameArchiveRestoreWithAudit(t *testing.T) {
	fixture := newBillingFixture(t)
	alpha := newNamedPlan(t, fixture, "Alpha")
	beta := newNamedPlan(t, fixture, "Beta")

	// 改名成功：revision CAS 通过后 revision 严格 +1。
	renamed := "Alpha-2"
	updated, err := fixture.repository.UpdatePlan(fixture.ctx, alpha.ID, PlanPatchInput{Name: &renamed, Revision: 1})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Name != renamed || updated.Revision != 2 || updated.Status != StatusActive {
		t.Fatalf("renamed plan=%+v", updated)
	}

	// revision CAS 冲突。
	if _, err := fixture.repository.UpdatePlan(fixture.ctx, alpha.ID, PlanPatchInput{Name: &renamed, Revision: 1}); !errors.Is(err, ErrRevisionConflict) {
		t.Fatalf("stale revision error=%v", err)
	}
	// 名称未变化的纯 CAS 请求没有产生变化。
	if _, err := fixture.repository.UpdatePlan(fixture.ctx, alpha.ID, PlanPatchInput{Name: &renamed, Revision: 2}); !errors.Is(err, ErrNoChanges) {
		t.Fatalf("no-change error=%v", err)
	}
	// 改名与 active 方案重名冲突。
	if _, err := fixture.repository.UpdatePlan(fixture.ctx, alpha.ID, PlanPatchInput{Name: &beta.Name, Revision: 2}); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate name error=%v", err)
	}
	// 非法状态值与非法名称。
	bogus := Status("deleted")
	if _, err := fixture.repository.UpdatePlan(fixture.ctx, alpha.ID, PlanPatchInput{Status: &bogus, Revision: 2}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("invalid status error=%v", err)
	}
	empty := " "
	if _, err := fixture.repository.UpdatePlan(fixture.ctx, alpha.ID, PlanPatchInput{Name: &empty, Revision: 2}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("invalid name error=%v", err)
	}

	// 归档：status/archived_at 置位，revision +1。
	archived, err := fixture.repository.UpdatePlan(fixture.ctx, alpha.ID, PlanPatchInput{Status: &[]Status{StatusArchived}[0], Revision: 2})
	if err != nil {
		t.Fatal(err)
	}
	if archived.Status != StatusArchived || archived.ArchivedAt == nil || archived.Revision != 3 {
		t.Fatalf("archived plan=%+v", archived)
	}

	// 列表与详情包含归档方案（由调用方过滤展示）。
	listed, err := fixture.repository.ListPlans(context.Background())
	if err != nil || len(listed) != 2 {
		t.Fatalf("listed plans=%+v err=%v", listed, err)
	}
	read, err := fixture.repository.GetPlan(fixture.ctx, alpha.ID)
	if err != nil || read.Status != StatusArchived {
		t.Fatalf("archived plan readable=%+v err=%v", read, err)
	}

	// 归档方案仍可改名（名称唯一索引只约束 active 方案）。
	archivedName := "Alpha-archived"
	if _, err := fixture.repository.UpdatePlan(fixture.ctx, alpha.ID, PlanPatchInput{Name: &archivedName, Revision: 3}); err != nil {
		t.Fatal(err)
	}
	// Beta 改名占用 "Alpha-2"（Alpha 已归档，不占用 active 唯一名）。
	if _, err := fixture.repository.UpdatePlan(fixture.ctx, beta.ID, PlanPatchInput{Name: &renamed, Revision: 1}); err != nil {
		t.Fatal(err)
	}
	// 恢复为与 active 方案重名的名称：返回明确冲突。
	if _, err := fixture.repository.UpdatePlan(fixture.ctx, alpha.ID, PlanPatchInput{Name: &renamed, Status: &[]Status{StatusActive}[0], Revision: 4}); !errors.Is(err, ErrConflict) {
		t.Fatalf("restore duplicate error=%v", err)
	}
	// 恢复成功：status 复位、archived_at 清空（保持自身名称，无重名）。
	restored, err := fixture.repository.UpdatePlan(fixture.ctx, alpha.ID, PlanPatchInput{Status: &[]Status{StatusActive}[0], Revision: 4})
	if err != nil {
		t.Fatal(err)
	}
	if restored.Status != StatusActive || restored.ArchivedAt != nil || restored.Revision != 5 {
		t.Fatalf("restored plan=%+v", restored)
	}

	// 币种在数据库层仍不可变（触发器兜底）。
	if _, err := fixture.database.DB().Exec(`UPDATE pricing_plans SET currency = 'USD', revision = revision + 1 WHERE id = ?`, alpha.ID); err == nil {
		t.Fatal("currency mutation was accepted")
	}

	var audits int
	if err := fixture.database.DB().QueryRow(`SELECT COUNT(*) FROM audit_logs WHERE event_type = 'pricing_plan.update'`).Scan(&audits); err != nil || audits != 5 {
		t.Fatalf("pricing plan update audit count=%d err=%v", audits, err)
	}
}

func TestRepositoryDeletePlanRequiresBillingHistoryFree(t *testing.T) {
	fixture := newBillingFixture(t)
	used := newNamedPlan(t, fixture, "Used")
	free := newNamedPlan(t, fixture, "Free")

	// 无计费历史引用：级联删除方案、版本与费率，并落审计。
	if err := fixture.repository.DeletePlan(fixture.ctx, free.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.repository.GetPlan(fixture.ctx, free.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted plan read error=%v", err)
	}
	var remaining int
	if err := fixture.database.DB().QueryRow(`SELECT COUNT(*) FROM pricing_versions WHERE plan_id = ?`, free.ID).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("orphan versions=%d err=%v", remaining, err)
	}

	// 有版本引用（version 1 已被 price_assignments 引用）时拒绝删除。
	modelCached := int64(0)
	version, err := fixture.repository.CreateVersion(fixture.ctx, used.ID, 1, VersionInput{
		DefaultInputRate: 100, DefaultOutputRate: 200,
		ModelRates: []ModelRate{{LogicalModelID: "logical-1", InputRate: 300, OutputRate: 400, CachedInputRate: &modelCached}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.repository.SetAssignment(fixture.ctx, "key-1", "", version.Versions[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := fixture.repository.DeletePlan(fixture.ctx, used.ID); !errors.Is(err, ErrPlanInUse) {
		t.Fatalf("referenced plan delete error=%v", err)
	}
	if _, err := fixture.repository.GetPlan(fixture.ctx, used.ID); err != nil {
		t.Fatalf("referenced plan must survive: %v", err)
	}

	// 不存在的方案返回 NotFound。
	if err := fixture.repository.DeletePlan(fixture.ctx, "pricing-plan-missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing plan delete error=%v", err)
	}

	var deletes int
	if err := fixture.database.DB().QueryRow(`SELECT COUNT(*) FROM audit_logs WHERE event_type = 'pricing_plan.delete'`).Scan(&deletes); err != nil || deletes != 1 {
		t.Fatalf("pricing plan delete audit count=%d err=%v", deletes, err)
	}
}

// TestRepositoryBillingHistoryBlocksRawDeletes 验证迁移 0033 重建的触发器：
// 即便绕过仓储方法直接写 SQL，被计费历史引用的方案/版本/费率仍不可删除。
func TestRepositoryBillingHistoryBlocksRawDeletes(t *testing.T) {
	fixture := newBillingFixture(t)
	plan := newNamedPlan(t, fixture, "Guarded")
	version, err := fixture.repository.CreateVersion(fixture.ctx, plan.ID, 1, VersionInput{
		DefaultInputRate: 100, DefaultOutputRate: 200,
		ModelRates: []ModelRate{{LogicalModelID: "logical-1", InputRate: 300, OutputRate: 400}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.repository.SetAssignment(fixture.ctx, "key-1", "", version.Versions[0].ID); err != nil {
		t.Fatal(err)
	}
	statements := []string{
		`DELETE FROM pricing_plans WHERE id = '` + plan.ID + `'`,
		`DELETE FROM pricing_versions WHERE id = '` + version.Versions[0].ID + `'`,
		`DELETE FROM pricing_model_rates WHERE pricing_version_id = '` + version.Versions[0].ID + `'`,
	}
	for _, statement := range statements {
		if _, err := fixture.database.DB().Exec(statement); err == nil {
			t.Fatalf("billing-history-referenced row was deleted: %s", statement)
		}
	}
	// 无引用的费率行在方案未被引用时允许删除（级联删除路径的前提）。
	free := newNamedPlan(t, fixture, "FreeGuard")
	if _, err := fixture.database.DB().Exec(
		`DELETE FROM pricing_model_rates WHERE pricing_version_id IN (SELECT id FROM pricing_versions WHERE plan_id = ?)`, free.ID); err != nil {
		t.Fatalf("unreferenced model rates delete: %v", err)
	}
}
