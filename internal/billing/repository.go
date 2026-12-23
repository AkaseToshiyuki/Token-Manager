package billing

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
)

const (
	maximumPlans      = 1000
	maximumVersions   = 1000
	maximumModelRates = 1000
	maximumNameBytes  = 128
	maximumRate       = int64(1_000_000_000_000)
	identifierEntropy = 16
)

type Option func(*Repository) error

func WithClock(clock func() time.Time) Option {
	return func(repository *Repository) error {
		if clock == nil {
			return ErrInvalidInput
		}
		repository.now = clock
		return nil
	}
}

func WithRandom(source io.Reader) Option {
	return func(repository *Repository) error {
		if source == nil {
			return ErrInvalidInput
		}
		repository.random = source
		return nil
	}
}

type Repository struct {
	db     *sql.DB
	now    func() time.Time
	random io.Reader
}

func NewRepository(db *sql.DB, options ...Option) (*Repository, error) {
	if db == nil {
		return nil, ErrInvalidInput
	}
	repository := &Repository{db: db, now: time.Now, random: rand.Reader}
	for _, option := range options {
		if option == nil {
			return nil, ErrInvalidInput
		}
		if err := option(repository); err != nil {
			return nil, err
		}
	}
	return repository, nil
}

func (repository *Repository) ListPlans(ctx context.Context) ([]Plan, error) {
	if repository == nil || repository.db == nil {
		return nil, ErrInvalidInput
	}
	// 返回全部方案（含已归档），由调用方按 status 过滤展示；归档方案
	// 携带 archived_at，JSON 序列化包含 status 字段。
	rows, err := repository.db.QueryContext(ctx, planSelect+` ORDER BY name COLLATE BINARY, id`)
	if err != nil {
		return nil, fmt.Errorf("list pricing plans: %w", err)
	}
	defer rows.Close()
	plans := make([]Plan, 0)
	for rows.Next() {
		plan, err := scanPlan(rows)
		if err != nil {
			return nil, fmt.Errorf("scan pricing plan: %w", err)
		}
		plans = append(plans, plan)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate pricing plans: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close pricing plan rows: %w", err)
	}
	for index := range plans {
		plans[index].Versions, err = repository.versionsForPlan(ctx, repository.db, plans[index].ID)
		if err != nil {
			return nil, err
		}
	}
	return plans, nil
}

func (repository *Repository) ListSubjects(ctx context.Context) ([]Subject, error) {
	if repository == nil || repository.db == nil {
		return nil, ErrInvalidInput
	}
	rows, err := repository.db.QueryContext(ctx, `SELECT id, name, public_id, issued_prefix,status,
 COALESCE((SELECT recorded_at FROM usage_records u WHERE u.api_key_id=k.id ORDER BY recorded_at DESC LIMIT 1),0)
 FROM api_keys k ORDER BY name COLLATE BINARY, id`)
	if err != nil {
		return nil, fmt.Errorf("list billing subjects: %w", err)
	}
	defer rows.Close()
	items := make([]Subject, 0)
	for rows.Next() {
		var item Subject
		var publicID, issuedPrefix string
		if err := rows.Scan(&item.ID, &item.Name, &publicID, &issuedPrefix, &item.Status, &item.LastUsageAt); err != nil {
			return nil, fmt.Errorf("scan billing subject: %w", err)
		}
		item.Prefix, err = apikey.DisplayPrefix(publicID, issuedPrefix)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (repository *Repository) GetPlan(ctx context.Context, id string) (Plan, error) {
	if repository == nil || !validID(id) {
		return Plan{}, ErrInvalidInput
	}
	plan, err := scanPlan(repository.db.QueryRowContext(ctx, planSelect+` WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Plan{}, ErrNotFound
	}
	if err != nil {
		return Plan{}, fmt.Errorf("read pricing plan: %w", err)
	}
	plan.Versions, err = repository.versionsForPlan(ctx, repository.db, id)
	if err != nil {
		return Plan{}, err
	}
	return plan, nil
}

func (repository *Repository) CreatePlan(ctx context.Context, input CreatePlanInput) (Plan, error) {
	if repository == nil || !validPlanName(input.Name) || !validCurrency(input.Currency) || !validVersionInput(input.Version) {
		return Plan{}, ErrInvalidInput
	}
	metadata, err := requiredAuditMetadata(ctx)
	if err != nil {
		return Plan{}, err
	}
	planID, err := repository.newID("pricing-plan")
	if err != nil {
		return Plan{}, err
	}
	versionID, err := repository.newID("pricing-version")
	if err != nil {
		return Plan{}, err
	}
	now := repository.now().UTC().UnixMilli()
	if now < 0 {
		return Plan{}, ErrInvalidInput
	}
	tx, err := repository.db.BeginTx(ctx, nil)
	if err != nil {
		return Plan{}, fmt.Errorf("begin pricing plan creation: %w", err)
	}
	defer tx.Rollback()
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pricing_plans WHERE status = 'active'`).Scan(&count); err != nil {
		return Plan{}, fmt.Errorf("count pricing plans: %w", err)
	}
	if count >= maximumPlans {
		return Plan{}, ErrConflict
	}
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pricing_plans WHERE status = 'active' AND name = ?`, input.Name).Scan(&count); err != nil {
		return Plan{}, fmt.Errorf("check pricing plan name: %w", err)
	}
	if count != 0 {
		return Plan{}, ErrConflict
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO pricing_plans(id, name, currency, status, revision, created_at, updated_at)
VALUES (?, ?, ?, 'active', 1, ?, ?)`, planID, input.Name, input.Currency, now, now); err != nil {
		return Plan{}, fmt.Errorf("insert pricing plan: %w", err)
	}
	version, err := insertVersion(ctx, tx, versionID, planID, 1, input.Version, now)
	if err != nil {
		return Plan{}, err
	}
	if err := appendAudit(ctx, tx, metadata, "pricing_plan.create", "pricing_plan", planID, now, map[string]any{"revision": 1, "pricing_version_id": versionID}); err != nil {
		return Plan{}, err
	}
	if err := tx.Commit(); err != nil {
		return Plan{}, fmt.Errorf("commit pricing plan creation: %w", err)
	}
	return Plan{ID: planID, Name: input.Name, Currency: input.Currency, Status: StatusActive, Revision: 1, Versions: []Version{version}, CreatedAt: now, UpdatedAt: now}, nil
}

func (repository *Repository) CreateVersion(ctx context.Context, planID string, expectedRevision int64, input VersionInput) (Plan, error) {
	if repository == nil || !validID(planID) || expectedRevision < 1 || !validVersionInput(input) {
		return Plan{}, ErrInvalidInput
	}
	metadata, err := requiredAuditMetadata(ctx)
	if err != nil {
		return Plan{}, err
	}
	versionID, err := repository.newID("pricing-version")
	if err != nil {
		return Plan{}, err
	}
	now := repository.now().UTC().UnixMilli()
	tx, err := repository.db.BeginTx(ctx, nil)
	if err != nil {
		return Plan{}, fmt.Errorf("begin pricing version creation: %w", err)
	}
	defer tx.Rollback()
	var revision, latestVersion int64
	if err := tx.QueryRowContext(ctx, `SELECT revision FROM pricing_plans WHERE id = ? AND status = 'active'`, planID).Scan(&revision); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Plan{}, ErrNotFound
		}
		return Plan{}, fmt.Errorf("read pricing plan revision: %w", err)
	}
	if revision != expectedRevision {
		return Plan{}, ErrRevisionConflict
	}
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM pricing_versions WHERE plan_id = ?`, planID).Scan(&latestVersion); err != nil {
		return Plan{}, fmt.Errorf("read latest pricing version: %w", err)
	}
	if latestVersion >= maximumVersions {
		return Plan{}, ErrConflict
	}
	version, err := insertVersion(ctx, tx, versionID, planID, latestVersion+1, input, now)
	if err != nil {
		return Plan{}, err
	}
	result, err := tx.ExecContext(ctx, `UPDATE pricing_plans SET revision = ?, updated_at = ? WHERE id = ? AND revision = ?`, revision+1, now, planID, revision)
	if err != nil {
		return Plan{}, fmt.Errorf("advance pricing plan revision: %w", err)
	}
	if changed, _ := result.RowsAffected(); changed != 1 {
		return Plan{}, ErrRevisionConflict
	}
	// 计费标准修订自动前移（0.2.10）：新版本创建即把该方案全部活跃指派
	// 原子迁移到新版本（同事务，任一失败整体回滚）。旧 assignment 置
	// valid_until=now，新 assignment valid_from=now 指向新版本；不选择、
	// 不保留旧版本计费。历史账本/发票/已结算快照一行不动——不可变历史
	// 只约束已发生的事实，迁移只影响未来计价。
	migrated, err := migrateActiveAssignments(ctx, tx, repository, planID, versionID, now)
	if err != nil {
		return Plan{}, err
	}
	if err := appendAudit(ctx, tx, metadata, "pricing_plan.version", "pricing_plan", planID, now, map[string]any{"revision": revision + 1, "pricing_version_id": versionID, "version": version.Version, "migrated_assignments": migrated}); err != nil {
		return Plan{}, err
	}
	if err := tx.Commit(); err != nil {
		return Plan{}, fmt.Errorf("commit pricing version creation: %w", err)
	}
	return repository.GetPlan(ctx, planID)
}

// UpdatePlan 按补丁语义修改价格方案名称或状态（归档/恢复）。
// 币种与既有版本永久不可变；每次成功修改 revision 严格 +1 并落审计。
func (repository *Repository) UpdatePlan(ctx context.Context, planID string, input PlanPatchInput) (Plan, error) {
	if repository == nil || !validID(planID) || input.Revision < 1 {
		return Plan{}, ErrInvalidInput
	}
	if input.Name == nil && input.Status == nil {
		return Plan{}, ErrInvalidInput
	}
	if input.Name != nil && !validPlanName(*input.Name) {
		return Plan{}, ErrInvalidInput
	}
	if input.Status != nil && *input.Status != StatusActive && *input.Status != StatusArchived {
		return Plan{}, ErrInvalidInput
	}
	metadata, err := requiredAuditMetadata(ctx)
	if err != nil {
		return Plan{}, err
	}
	now := repository.now().UTC().UnixMilli()
	if now < 0 {
		return Plan{}, ErrInvalidInput
	}
	tx, err := repository.db.BeginTx(ctx, nil)
	if err != nil {
		return Plan{}, fmt.Errorf("begin pricing plan update: %w", err)
	}
	defer tx.Rollback()
	var name, status string
	var revision int64
	var archived sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT name, status, revision, archived_at FROM pricing_plans WHERE id = ?`, planID).
		Scan(&name, &status, &revision, &archived); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Plan{}, ErrNotFound
		}
		return Plan{}, fmt.Errorf("read pricing plan for update: %w", err)
	}
	if revision != input.Revision {
		return Plan{}, ErrRevisionConflict
	}
	newName, newStatus := name, Status(status)
	if input.Name != nil {
		newName = *input.Name
	}
	if input.Status != nil {
		newStatus = *input.Status
	}
	if newName == name && newStatus == Status(status) {
		return Plan{}, ErrNoChanges
	}
	// 名称在 active 方案内唯一（partial index 语义）；恢复或改名到 active
	// 状态时与既有 active 方案重名必须返回明确冲突，而不是数据库错误。
	if newStatus == StatusActive {
		var count int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM pricing_plans WHERE status = 'active' AND name = ? AND id <> ?`, newName, planID).Scan(&count); err != nil {
			return Plan{}, fmt.Errorf("check pricing plan name: %w", err)
		}
		if count != 0 {
			return Plan{}, ErrConflict
		}
	}
	var newArchived any
	switch {
	case newStatus == StatusArchived && archived.Valid:
		newArchived = archived.Int64
	case newStatus == StatusArchived:
		newArchived = now
	default:
		newArchived = nil
	}
	result, err := tx.ExecContext(ctx, `
UPDATE pricing_plans SET name = ?, status = ?, revision = ?, updated_at = ?, archived_at = ?
WHERE id = ? AND revision = ?`, newName, string(newStatus), revision+1, now, newArchived, planID, revision)
	if err != nil {
		return Plan{}, fmt.Errorf("update pricing plan: %w", err)
	}
	if changed, _ := result.RowsAffected(); changed != 1 {
		return Plan{}, ErrRevisionConflict
	}
	details := map[string]any{"revision": revision + 1}
	if newName != name {
		details["previous_name"] = name
	}
	if string(newStatus) != status {
		details["previous_status"] = status
	}
	if err := appendAudit(ctx, tx, metadata, "pricing_plan.update", "pricing_plan", planID, now, details); err != nil {
		return Plan{}, err
	}
	if err := tx.Commit(); err != nil {
		return Plan{}, fmt.Errorf("commit pricing plan update: %w", err)
	}
	return repository.GetPlan(ctx, planID)
}

// DeletePlan 物理删除未被计费历史引用的价格方案（连带其版本与模型费率）。
// 方案的任何 version 被 billing_ledger、invoice_items 或 price_assignments
// 引用时返回 ErrPlanInUse，历史快照必须永久可核对，应改用归档。
func (repository *Repository) DeletePlan(ctx context.Context, planID string) error {
	if repository == nil || !validID(planID) {
		return ErrInvalidInput
	}
	metadata, err := requiredAuditMetadata(ctx)
	if err != nil {
		return err
	}
	now := repository.now().UTC().UnixMilli()
	tx, err := repository.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin pricing plan deletion: %w", err)
	}
	defer tx.Rollback()
	var exists int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pricing_plans WHERE id = ?`, planID).Scan(&exists); err != nil {
		return fmt.Errorf("read pricing plan for deletion: %w", err)
	}
	if exists != 1 {
		return ErrNotFound
	}
	const billingHistoryReference = `
SELECT COUNT(*) FROM pricing_versions pv
WHERE pv.plan_id = ?
  AND (
    EXISTS (SELECT 1 FROM billing_ledger bl WHERE bl.pricing_version_id = pv.id)
    OR EXISTS (SELECT 1 FROM invoice_items ii WHERE ii.pricing_version_id = pv.id)
    OR EXISTS (SELECT 1 FROM price_assignments pa WHERE pa.pricing_version_id = pv.id)
  )`
	var referenced int
	if err := tx.QueryRowContext(ctx, billingHistoryReference, planID).Scan(&referenced); err != nil {
		return fmt.Errorf("check pricing plan billing history: %w", err)
	}
	if referenced != 0 {
		return ErrPlanInUse
	}
	// 删除顺序：先删费率行，再删版本，最后删方案本身；触发器与外键
	// RESTRICT 保证任何被计费历史引用的行都会响亮失败并整体回滚。
	if _, err := tx.ExecContext(ctx, `
DELETE FROM pricing_model_rates
WHERE pricing_version_id IN (SELECT id FROM pricing_versions WHERE plan_id = ?)`, planID); err != nil {
		return fmt.Errorf("delete pricing plan model rates: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM pricing_versions WHERE plan_id = ?`, planID); err != nil {
		return fmt.Errorf("delete pricing plan versions: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM pricing_plans WHERE id = ?`, planID); err != nil {
		return fmt.Errorf("delete pricing plan: %w", err)
	}
	if err := appendAudit(ctx, tx, metadata, "pricing_plan.delete", "pricing_plan", planID, now, map[string]any{}); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit pricing plan deletion: %w", err)
	}
	return nil
}

func (repository *Repository) ListAssignments(ctx context.Context) ([]Assignment, error) {
	if repository == nil || repository.db == nil {
		return nil, ErrInvalidInput
	}
	rows, err := repository.db.QueryContext(ctx, assignmentSelect+`
WHERE pa.valid_until IS NULL
ORDER BY ak.name COLLATE BINARY, ak.id`)
	if err != nil {
		return nil, fmt.Errorf("list pricing assignments: %w", err)
	}
	defer rows.Close()
	result := make([]Assignment, 0)
	for rows.Next() {
		item, err := scanAssignment(rows)
		if err != nil {
			return nil, fmt.Errorf("scan pricing assignment: %w", err)
		}
		result = append(result, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate pricing assignments: %w", err)
	}
	return result, nil
}

// migrateActiveAssignments 把方案下全部活跃指派原子前移到新版本：
// 旧 assignment 关闭于 effective，新 assignment 从 effective 起指向新
// 版本，逐 key 落 pricing_assignment.migrate 审计，返回迁移数量。
// 锁内保持最小工作集：一次扫描收集目标，逐行关闭+插入。
func migrateActiveAssignments(
	ctx context.Context, tx *sql.Tx, repository *Repository,
	planID, versionID string, now int64,
) (int, error) {
	type activeAssignment struct {
		apiKeyID     string
		assignmentID string
		validFrom    int64
	}
	rows, err := tx.QueryContext(ctx, `
SELECT pa.api_key_id, pa.id, pa.valid_from
FROM price_assignments pa
JOIN pricing_versions pv ON pv.id = pa.pricing_version_id
WHERE pv.plan_id = ? AND pa.valid_until IS NULL`, planID)
	if err != nil {
		return 0, fmt.Errorf("scan active price assignments for migration: %w", err)
	}
	targets := make([]activeAssignment, 0)
	for rows.Next() {
		var item activeAssignment
		if err := rows.Scan(&item.apiKeyID, &item.assignmentID, &item.validFrom); err != nil {
			rows.Close()
			return 0, fmt.Errorf("list active price assignment for migration: %w", err)
		}
		targets = append(targets, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, fmt.Errorf("iterate active price assignments for migration: %w", err)
	}
	if err := rows.Close(); err != nil {
		return 0, fmt.Errorf("close active price assignment scan: %w", err)
	}
	for _, target := range targets {
		// valid_until CHECK (> valid_from)：同毫秒创建的指派顺延 1ms，
		// 与 SetAssignment 的有效时刻规则一致。
		effective := now
		if effective <= target.validFrom {
			effective = target.validFrom + 1
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE price_assignments SET valid_until = ? WHERE id = ? AND valid_until IS NULL`,
			effective, target.assignmentID); err != nil {
			return 0, fmt.Errorf("close price assignment for migration: %w", err)
		}
		assignmentID, err := repository.newID("price-assignment")
		if err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO price_assignments(id, api_key_id, pricing_version_id, valid_from, created_at)
VALUES (?, ?, ?, ?, ?)`, assignmentID, target.apiKeyID, versionID, effective, now); err != nil {
			return 0, fmt.Errorf("insert migrated price assignment: %w", err)
		}
		metadata, err := requiredAuditMetadata(ctx)
		if err != nil {
			return 0, err
		}
		if err := appendAudit(ctx, tx, metadata, "pricing_assignment.migrate", "api_key", target.apiKeyID, now, map[string]any{
			"previous_assignment_id": target.assignmentID, "assignment_id": assignmentID,
			"pricing_version_id": versionID, "effective_at": effective, "reason": "plan_version_created",
		}); err != nil {
			return 0, err
		}
	}
	return len(targets), nil
}

// SetAssignment 把一个 API Key 绑定/解绑到指定价格版本：expected 为
// CAS 比较（空表示当前未绑定），new version 为空表示解绑。0.2.10 起
// 指派只允许方案的最新版本——旧版本已由创建新版本时的自动迁移取代。
func (repository *Repository) SetAssignment(
	ctx context.Context,
	apiKeyID string,
	expectedAssignmentID string,
	pricingVersionID string,
) (*Assignment, error) {
	if repository == nil || !validID(apiKeyID) || expectedAssignmentID != "" && !validID(expectedAssignmentID) || pricingVersionID != "" && !validID(pricingVersionID) {
		return nil, ErrInvalidInput
	}
	metadata, err := requiredAuditMetadata(ctx)
	if err != nil {
		return nil, err
	}
	now := repository.now().UTC().UnixMilli()
	tx, err := repository.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin pricing assignment: %w", err)
	}
	defer tx.Rollback()
	var keyExists int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM api_keys WHERE id = ? AND status = 'active'`, apiKeyID).Scan(&keyExists); err != nil {
		return nil, fmt.Errorf("read assignment API Key: %w", err)
	}
	if keyExists != 1 {
		return nil, ErrNotFound
	}
	var currentID, currentVersion string
	var currentFrom int64
	err = tx.QueryRowContext(ctx, `SELECT id, pricing_version_id, valid_from FROM price_assignments WHERE api_key_id = ? AND valid_until IS NULL`, apiKeyID).Scan(&currentID, &currentVersion, &currentFrom)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("read current price assignment: %w", err)
	}
	if errors.Is(err, sql.ErrNoRows) {
		currentID = ""
	}
	if currentID != expectedAssignmentID {
		return nil, ErrRevisionConflict
	}
	if currentVersion == pricingVersionID {
		return nil, ErrNoChanges
	}
	if pricingVersionID != "" {
		var versionExists int
		if err := tx.QueryRowContext(ctx, `
SELECT COUNT(*) FROM pricing_versions pv
JOIN pricing_plans pp ON pp.id = pv.plan_id
WHERE pv.id = ? AND pp.status = 'active'`, pricingVersionID).Scan(&versionExists); err != nil {
			return nil, fmt.Errorf("validate pricing version: %w", err)
		}
		if versionExists != 1 {
			return nil, ErrNotFound
		}
		// 只允许最新版本（0.2.10）：旧版本不接受新指派——创建新版本时
		// 活跃指派已自动前移，旧版本仅作为账本历史引用存在。
		if err := tx.QueryRowContext(ctx, `
SELECT COUNT(*) FROM pricing_versions pv
WHERE pv.id = ?
  AND pv.version = (SELECT MAX(v.version) FROM pricing_versions v WHERE v.plan_id = pv.plan_id)`,
			pricingVersionID).Scan(&versionExists); err != nil {
			return nil, fmt.Errorf("check pricing version is latest: %w", err)
		}
		if versionExists != 1 {
			return nil, ErrVersionSuperseded
		}
	}
	effective := now
	if currentID != "" {
		effective = max(now, currentFrom+1)
		if _, err := tx.ExecContext(ctx, `UPDATE price_assignments SET valid_until = ? WHERE id = ? AND valid_until IS NULL`, effective, currentID); err != nil {
			return nil, fmt.Errorf("close price assignment: %w", err)
		}
	} else {
		var lastEnd sql.NullInt64
		if err := tx.QueryRowContext(ctx, `SELECT MAX(valid_until) FROM price_assignments WHERE api_key_id = ?`, apiKeyID).Scan(&lastEnd); err != nil {
			return nil, fmt.Errorf("read previous unbind time: %w", err)
		}
		if lastEnd.Valid {
			effective = max(now, lastEnd.Int64+1)
		}
	}
	var assignmentID string
	if pricingVersionID != "" {
		assignmentID, err = repository.newID("price-assignment")
		if err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO price_assignments(id, api_key_id, pricing_version_id, valid_from, created_at)
VALUES (?, ?, ?, ?, ?)`, assignmentID, apiKeyID, pricingVersionID, effective, now); err != nil {
			return nil, fmt.Errorf("insert price assignment: %w", err)
		}
	}
	if err := appendAudit(ctx, tx, metadata, "pricing_assignment.set", "api_key", apiKeyID, now, map[string]any{
		"previous_assignment_id": nullableString(currentID), "assignment_id": nullableString(assignmentID),
		"pricing_version_id": nullableString(pricingVersionID), "effective_at": effective,
	}); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit pricing assignment: %w", err)
	}
	if assignmentID == "" {
		return nil, nil
	}
	assignment, err := repository.assignmentByID(ctx, assignmentID)
	if err != nil {
		return nil, err
	}
	return &assignment, nil
}

func insertVersion(ctx context.Context, tx *sql.Tx, id, planID string, number int64, input VersionInput, now int64) (Version, error) {
	allowEstimated := 0
	if input.AllowEstimated {
		allowEstimated = 1
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO pricing_versions(
    id, plan_id, version, allow_estimated, default_input_rate, default_output_rate,
    default_cached_input_rate, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, id, planID, number, allowEstimated, input.DefaultInputRate, input.DefaultOutputRate, input.DefaultCachedInputRate, now); err != nil {
		return Version{}, fmt.Errorf("insert pricing version: %w", err)
	}
	for _, rate := range input.ModelRates {
		var modelExists int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM logical_models WHERE id = ? AND archived_at IS NULL`, rate.LogicalModelID).Scan(&modelExists); err != nil {
			return Version{}, fmt.Errorf("validate pricing model: %w", err)
		}
		if modelExists != 1 {
			return Version{}, ErrInvalidInput
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO pricing_model_rates(pricing_version_id, logical_model_id, input_rate, output_rate, cached_input_rate)
VALUES (?, ?, ?, ?, ?)`, id, rate.LogicalModelID, rate.InputRate, rate.OutputRate, rate.CachedInputRate); err != nil {
			return Version{}, fmt.Errorf("insert pricing model rate: %w", err)
		}
	}
	return Version{ID: id, PlanID: planID, Version: number, AllowEstimated: input.AllowEstimated, DefaultInputRate: input.DefaultInputRate, DefaultOutputRate: input.DefaultOutputRate, DefaultCachedInputRate: nullableInt64Copy(input.DefaultCachedInputRate), ModelRates: appendModelRates(input.ModelRates), CreatedAt: now}, nil
}

func nullableInt64Copy(value *int64) *int64 {
	if value == nil {
		return nil
	}
	copied := *value
	return &copied
}

func appendModelRates(rates []ModelRate) []ModelRate {
	copied := append([]ModelRate(nil), rates...)
	for index := range copied {
		copied[index].CachedInputRate = nullableInt64Copy(copied[index].CachedInputRate)
	}
	return copied
}

const planSelect = `
SELECT id, name, currency, status, revision, created_at, updated_at, archived_at
FROM pricing_plans`

type scanner interface{ Scan(...any) error }

func scanPlan(row scanner) (Plan, error) {
	var value Plan
	var archived sql.NullInt64
	if err := row.Scan(&value.ID, &value.Name, &value.Currency, &value.Status, &value.Revision, &value.CreatedAt, &value.UpdatedAt, &archived); err != nil {
		return Plan{}, err
	}
	if archived.Valid {
		value.ArchivedAt = &archived.Int64
	}
	value.Versions = []Version{}
	return value, nil
}

func (repository *Repository) versionsForPlan(ctx context.Context, query interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, planID string) ([]Version, error) {
	rows, err := query.QueryContext(ctx, `
SELECT id, plan_id, version, allow_estimated, default_input_rate, default_output_rate,
       default_cached_input_rate, created_at
FROM pricing_versions WHERE plan_id = ? ORDER BY version DESC`, planID)
	if err != nil {
		return nil, fmt.Errorf("list pricing versions: %w", err)
	}
	defer rows.Close()
	versions := make([]Version, 0)
	for rows.Next() {
		var version Version
		var allowEstimated int
		var defaultCached sql.NullInt64
		if err := rows.Scan(&version.ID, &version.PlanID, &version.Version, &allowEstimated, &version.DefaultInputRate, &version.DefaultOutputRate, &defaultCached, &version.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan pricing version: %w", err)
		}
		version.AllowEstimated = allowEstimated == 1
		if defaultCached.Valid {
			cached := defaultCached.Int64
			version.DefaultCachedInputRate = &cached
		}
		versions = append(versions, version)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate pricing versions: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close pricing version rows: %w", err)
	}
	for index := range versions {
		versions[index].ModelRates, err = modelRatesForVersion(ctx, query, versions[index].ID)
		if err != nil {
			return nil, err
		}
	}
	return versions, nil
}

func modelRatesForVersion(ctx context.Context, query interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, versionID string) ([]ModelRate, error) {
	rows, err := query.QueryContext(ctx, `
SELECT logical_model_id, input_rate, output_rate, cached_input_rate
FROM pricing_model_rates WHERE pricing_version_id = ? ORDER BY logical_model_id`, versionID)
	if err != nil {
		return nil, fmt.Errorf("list pricing model rates: %w", err)
	}
	defer rows.Close()
	result := make([]ModelRate, 0)
	for rows.Next() {
		var rate ModelRate
		var cached sql.NullInt64
		if err := rows.Scan(&rate.LogicalModelID, &rate.InputRate, &rate.OutputRate, &cached); err != nil {
			return nil, fmt.Errorf("scan pricing model rate: %w", err)
		}
		if cached.Valid {
			value := cached.Int64
			rate.CachedInputRate = &value
		}
		result = append(result, rate)
	}
	return result, rows.Err()
}

const assignmentSelect = `
SELECT pa.id, pa.api_key_id, ak.name, ak.public_id,ak.issued_prefix, pa.pricing_version_id,
       pp.id, pp.name, pv.version, pp.currency, pa.valid_from
FROM price_assignments pa
JOIN api_keys ak ON ak.id = pa.api_key_id
JOIN pricing_versions pv ON pv.id = pa.pricing_version_id
JOIN pricing_plans pp ON pp.id = pv.plan_id`

func scanAssignment(row scanner) (Assignment, error) {
	var value Assignment
	var publicID, issuedPrefix string
	if err := row.Scan(&value.ID, &value.APIKeyID, &value.APIKeyName, &publicID, &issuedPrefix, &value.PricingVersionID, &value.PlanID, &value.PlanName, &value.PlanVersion, &value.Currency, &value.ValidFrom); err != nil {
		return Assignment{}, err
	}
	prefix, err := apikey.DisplayPrefix(publicID, issuedPrefix)
	if err != nil {
		return Assignment{}, ErrInvalidInput
	}
	value.APIKeyPrefix = prefix
	return value, nil
}

func (repository *Repository) assignmentByID(ctx context.Context, id string) (Assignment, error) {
	value, err := scanAssignment(repository.db.QueryRowContext(ctx, assignmentSelect+` WHERE pa.id = ? AND pa.valid_until IS NULL`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Assignment{}, ErrNotFound
	}
	if err != nil {
		return Assignment{}, fmt.Errorf("read pricing assignment: %w", err)
	}
	return value, nil
}

func validVersionInput(input VersionInput) bool {
	if !validRate(input.DefaultInputRate) || !validRate(input.DefaultOutputRate) || len(input.ModelRates) > maximumModelRates {
		return false
	}
	if !validNullableRate(input.DefaultCachedInputRate) {
		return false
	}
	seen := make(map[string]struct{}, len(input.ModelRates))
	for _, rate := range input.ModelRates {
		if !validID(rate.LogicalModelID) || !validRate(rate.InputRate) || !validRate(rate.OutputRate) ||
			!validNullableRate(rate.CachedInputRate) {
			return false
		}
		if _, duplicate := seen[rate.LogicalModelID]; duplicate {
			return false
		}
		seen[rate.LogicalModelID] = struct{}{}
	}
	return true
}

func validNullableRate(value *int64) bool {
	return value == nil || validRate(*value)
}

func validRate(value int64) bool { return value >= 0 && value <= maximumRate }

func validPlanName(value string) bool {
	return value != "" && value == strings.TrimSpace(value) && utf8.ValidString(value) && len(value) <= maximumNameBytes && !strings.ContainsAny(value, "\r\n\x00")
}

func validCurrency(value string) bool {
	if len(value) != 3 {
		return false
	}
	for _, character := range value {
		if character < 'A' || character > 'Z' {
			return false
		}
	}
	return true
}

func validID(value string) bool {
	if len(value) == 0 || len(value) > 128 {
		return false
	}
	for index := range len(value) {
		character := value[index]
		if character >= 'A' && character <= 'Z' || character >= 'a' && character <= 'z' || character >= '0' && character <= '9' || character == '-' || character == '_' {
			continue
		}
		return false
	}
	return true
}

func (repository *Repository) newID(prefix string) (string, error) {
	bytes := make([]byte, identifierEntropy)
	if _, err := io.ReadFull(repository.random, bytes); err != nil {
		return "", fmt.Errorf("generate billing id: %w", err)
	}
	return prefix + "-" + base64.RawURLEncoding.EncodeToString(bytes), nil
}

func requiredAuditMetadata(ctx context.Context) (AuditMetadata, error) {
	metadata, _ := ctx.Value(auditContextKey{}).(AuditMetadata)
	if !validID(metadata.ActorAdminID) || len(metadata.RequestID) > 128 || len(metadata.RemoteAddr) > 256 {
		return AuditMetadata{}, ErrForbidden
	}
	return metadata, nil
}

func appendAudit(ctx context.Context, tx *sql.Tx, metadata AuditMetadata, eventType, resourceType, resourceID string, now int64, details map[string]any) error {
	encoded, err := json.Marshal(details)
	if err != nil {
		return fmt.Errorf("encode billing audit: %w", err)
	}
	defer clear(encoded)
	if _, err := tx.ExecContext(ctx, `
INSERT INTO audit_logs(
    actor_admin_id, event_type, outcome, resource_type, resource_id,
    request_id, remote_addr, details_json, created_at
) VALUES (?, ?, 'success', ?, ?, ?, ?, ?, ?)`, metadata.ActorAdminID, eventType, resourceType, resourceID, metadata.RequestID, metadata.RemoteAddr, string(encoded), now); err != nil {
		return fmt.Errorf("append billing audit: %w", err)
	}
	return nil
}

func nullableString(value string) any {
	if value == "" {
		return nil
	}
	return value
}
