package catalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/AkaseToshiyuki/TokenManager/internal/store"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

const (
	maximumLogicalModels = 1_000
	maximumRouteTargets  = 256
)

func (repository *Repository) CreateLogicalModel(ctx context.Context, input CreateLogicalModelInput) (LogicalModel, error) {
	targets, err := normalizeRouteTargets(input.Targets)
	if err != nil {
		return LogicalModel{}, err
	}
	rulesJSON, err := encodeRules(input.Rules, targets)
	if err != nil {
		return LogicalModel{}, err
	}
	if err := validateLogicalModelFields(input.Name, input.Description, input.Enabled, targets); err != nil {
		return LogicalModel{}, err
	}
	logicalModelID, err := repository.newID()
	if err != nil {
		return LogicalModel{}, fmt.Errorf("generate LogicalModel id: %w", err)
	}
	if strings.TrimSpace(logicalModelID) == "" || len(logicalModelID) > 128 {
		return LogicalModel{}, fmt.Errorf("%w: generated LogicalModel id is invalid", ErrInvalidInput)
	}
	now := repository.now().UTC().UnixMilli()
	if now < 0 {
		return LogicalModel{}, fmt.Errorf("%w: LogicalModel time precedes Unix epoch", ErrInvalidInput)
	}
	tx, err := repository.db.BeginTx(ctx, nil)
	if err != nil {
		return LogicalModel{}, fmt.Errorf("begin LogicalModel creation: %w", err)
	}
	defer tx.Rollback()
	var activeCount int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM logical_models WHERE archived_at IS NULL`).Scan(&activeCount); err != nil {
		return LogicalModel{}, fmt.Errorf("count active LogicalModels: %w", err)
	}
	if activeCount >= maximumLogicalModels {
		return LogicalModel{}, ErrLogicalModelConflict
	}
	if err := validateRouteTargetReferences(ctx, tx, targets); err != nil {
		return LogicalModel{}, err
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO logical_models (
    id, name, description, enabled, revision, created_at, updated_at, routing_rules
) VALUES (?, ?, ?, ?, 1, ?, ?, ?)`, logicalModelID, input.Name, input.Description, boolInteger(input.Enabled), now, now, rulesJSON); err != nil {
		return LogicalModel{}, mapLogicalModelWriteError("create LogicalModel", err)
	}
	if err := upsertRouteTargets(ctx, tx, logicalModelID, nil, targets, now); err != nil {
		return LogicalModel{}, err
	}
	if err := repository.appendLogicalModelAudit(ctx, tx, logicalModelID, "create", 1,
		[]string{"name", "description", "enabled", "targets"}, now); err != nil {
		return LogicalModel{}, err
	}
	created, err := logicalModelByID(ctx, tx, logicalModelID, false)
	if err != nil {
		return LogicalModel{}, err
	}
	if err := tx.Commit(); err != nil {
		return LogicalModel{}, fmt.Errorf("commit LogicalModel creation: %w", err)
	}
	return created, nil
}

func (repository *Repository) GetLogicalModel(ctx context.Context, logicalModelID string) (LogicalModel, error) {
	if strings.TrimSpace(logicalModelID) == "" || len(logicalModelID) > 128 {
		return LogicalModel{}, fmt.Errorf("%w: LogicalModel id is invalid", ErrInvalidInput)
	}
	tx, err := repository.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return LogicalModel{}, fmt.Errorf("begin LogicalModel read: %w", err)
	}
	defer tx.Rollback()
	model, err := logicalModelByID(ctx, tx, logicalModelID, false)
	if err != nil {
		return LogicalModel{}, err
	}
	if err := tx.Commit(); err != nil {
		return LogicalModel{}, fmt.Errorf("commit LogicalModel read: %w", err)
	}
	return model, nil
}

func (repository *Repository) ListLogicalModels(ctx context.Context) ([]LogicalModel, error) {
	tx, err := repository.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("begin LogicalModel list: %w", err)
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, logicalModelSelect+`
WHERE archived_at IS NULL ORDER BY name COLLATE BINARY LIMIT ?`, maximumLogicalModels+1)
	if err != nil {
		return nil, fmt.Errorf("list LogicalModels: %w", err)
	}
	models := make([]LogicalModel, 0)
	for rows.Next() {
		model, err := scanLogicalModel(rows)
		if err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan LogicalModel list: %w", err)
		}
		models = append(models, model)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("iterate LogicalModels: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close LogicalModel list: %w", err)
	}
	if len(models) > maximumLogicalModels {
		return nil, fmt.Errorf("%w: active LogicalModel limit exceeded", ErrLogicalModelConflict)
	}
	for index := range models {
		targets, err := routeTargetsForLogicalModel(ctx, tx, models[index].ID)
		if err != nil {
			return nil, err
		}
		models[index].Targets = targets
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit LogicalModel list: %w", err)
	}
	return models, nil
}

func (repository *Repository) UpdateLogicalModel(
	ctx context.Context,
	logicalModelID string,
	expectedRevision int64,
	input UpdateLogicalModelInput,
) (LogicalModel, error) {
	if strings.TrimSpace(logicalModelID) == "" || len(logicalModelID) > 128 || expectedRevision < 1 {
		return LogicalModel{}, fmt.Errorf("%w: LogicalModel id and revision are required", ErrInvalidInput)
	}
	targets, err := normalizeRouteTargets(input.Targets)
	if err != nil {
		return LogicalModel{}, err
	}
	rulesJSON, err := encodeRules(input.Rules, targets)
	if err != nil {
		return LogicalModel{}, err
	}
	if err := validateLogicalModelFields(input.Name, input.Description, input.Enabled, targets); err != nil {
		return LogicalModel{}, err
	}
	tx, err := repository.db.BeginTx(ctx, nil)
	if err != nil {
		return LogicalModel{}, fmt.Errorf("begin LogicalModel update: %w", err)
	}
	defer tx.Rollback()
	current, err := logicalModelByID(ctx, tx, logicalModelID, false)
	if err != nil {
		return LogicalModel{}, err
	}
	if current.Revision != expectedRevision {
		return LogicalModel{}, ErrRevisionConflict
	}
	if err := validateRouteTargetReferences(ctx, tx, targets); err != nil {
		return LogicalModel{}, err
	}
	changed := changedLogicalModelFields(current, input, targets)
	previousRules, _ := json.Marshal(current.Rules)
	if (len(current.Rules) > 0 || len(input.Rules) > 0) && string(previousRules) != rulesJSON {
		changed = append(changed, "rules")
	}
	if len(changed) == 0 {
		return LogicalModel{}, ErrNoChanges
	}
	now := repository.now().UTC().UnixMilli()
	if now < current.CreatedAt {
		return LogicalModel{}, fmt.Errorf("%w: LogicalModel time precedes creation", ErrInvalidInput)
	}
	newRevision := expectedRevision + 1
	result, err := tx.ExecContext(ctx, `
UPDATE logical_models SET
    name = ?, description = ?, enabled = ?, revision = ?, updated_at = ?, routing_rules=?
WHERE id = ? AND revision = ? AND archived_at IS NULL`,
		input.Name, input.Description, boolInteger(input.Enabled), newRevision, now, rulesJSON,
		logicalModelID, expectedRevision)
	if err != nil {
		return LogicalModel{}, mapLogicalModelWriteError("update LogicalModel", err)
	}
	if err := requireOneRow(result); err != nil {
		return LogicalModel{}, ErrRevisionConflict
	}
	if containsString(changed, "targets") {
		if err := upsertRouteTargets(ctx, tx, logicalModelID, current.Targets, targets, now); err != nil {
			return LogicalModel{}, err
		}
	}
	if err := repository.appendLogicalModelAudit(ctx, tx, logicalModelID, "update", newRevision, changed, now); err != nil {
		return LogicalModel{}, err
	}
	updated, err := logicalModelByID(ctx, tx, logicalModelID, false)
	if err != nil {
		return LogicalModel{}, err
	}
	if err := tx.Commit(); err != nil {
		return LogicalModel{}, fmt.Errorf("commit LogicalModel update: %w", err)
	}
	return updated, nil
}

func (repository *Repository) ArchiveLogicalModel(ctx context.Context, logicalModelID string, expectedRevision int64) error {
	if strings.TrimSpace(logicalModelID) == "" || len(logicalModelID) > 128 || expectedRevision < 1 {
		return fmt.Errorf("%w: LogicalModel id and revision are required", ErrInvalidInput)
	}
	tx, err := repository.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin LogicalModel archive: %w", err)
	}
	defer tx.Rollback()
	current, err := logicalModelByID(ctx, tx, logicalModelID, false)
	if err != nil {
		return err
	}
	if current.Revision != expectedRevision {
		return ErrRevisionConflict
	}
	now := repository.now().UTC().UnixMilli()
	newRevision := expectedRevision + 1
	result, err := tx.ExecContext(ctx, `
UPDATE logical_models SET
    enabled = 0, revision = ?, updated_at = ?, archived_at = ?
WHERE id = ? AND revision = ? AND archived_at IS NULL`,
		newRevision, now, now, logicalModelID, expectedRevision)
	if err != nil {
		return mapLogicalModelWriteError("archive LogicalModel", err)
	}
	if err := requireOneRow(result); err != nil {
		return ErrRevisionConflict
	}
	changed := []string{"archived_at"}
	if current.Enabled {
		changed = append([]string{"enabled"}, changed...)
	}
	if hasEnabledRouteTarget(current.Targets) {
		changed = append(changed, "targets")
	}
	if err := repository.appendLogicalModelAudit(ctx, tx, logicalModelID, "archive", newRevision, changed, now); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit LogicalModel archive: %w", err)
	}
	return nil
}

func validateLogicalModelFields(name, description string, enabled bool, targets []RouteTargetInput) error {
	if err := validateLogicalModelName(name); err != nil {
		return err
	}
	if len(description) > 512 {
		return fmt.Errorf("%w: LogicalModel description exceeds 512 bytes", ErrInvalidInput)
	}
	if len(targets) < 1 || len(targets) > maximumRouteTargets {
		return fmt.Errorf("%w: LogicalModel requires 1-%d targets", ErrInvalidInput, maximumRouteTargets)
	}
	if enabled && !hasEnabledTargetInput(targets) {
		return fmt.Errorf("%w: enabled LogicalModel requires an enabled target", ErrInvalidInput)
	}
	return nil
}

func validateLogicalModelName(name string) error {
	if len(name) < 1 || len(name) > 128 || name != strings.TrimSpace(name) ||
		!logicalModelNameByte(name[0], true) || strings.Contains(name, "..") {
		return fmt.Errorf("%w: LogicalModel name is invalid", ErrInvalidInput)
	}
	for index := 1; index < len(name); index++ {
		if !logicalModelNameByte(name[index], false) {
			return fmt.Errorf("%w: LogicalModel name is invalid", ErrInvalidInput)
		}
	}
	return nil
}

func logicalModelNameByte(value byte, first bool) bool {
	if value >= 'A' && value <= 'Z' || value >= 'a' && value <= 'z' || value >= '0' && value <= '9' {
		return true
	}
	return !first && strings.ContainsRune("._-:/", rune(value))
}

func normalizeRouteTargets(input []RouteTargetInput) ([]RouteTargetInput, error) {
	targets := append([]RouteTargetInput(nil), input...)
	seen := make(map[string]struct{}, len(targets))
	for index := range targets {
		if strings.TrimSpace(targets[index].PhysicalModelID) == "" || len(targets[index].PhysicalModelID) > 128 {
			return nil, fmt.Errorf("%w: PhysicalModel id is invalid", ErrInvalidInput)
		}
		if _, duplicate := seen[targets[index].PhysicalModelID]; duplicate {
			return nil, fmt.Errorf("%w: duplicate RouteTarget", ErrInvalidInput)
		}
		seen[targets[index].PhysicalModelID] = struct{}{}
		if _, err := targets[index].Policy.encode(); err != nil {
			return nil, err
		}
		slices.Sort(targets[index].Policy.Tags)
		if targets[index].Weight == 0 {
			targets[index].Weight = 100
		}
		if targets[index].MaxConcurrency == 0 {
			targets[index].AutoConcurrency = true
			targets[index].MaxConcurrency = 1
		}
		if targets[index].Weight < 1 || targets[index].Weight > 1000 ||
			targets[index].MaxConcurrency < 1 || targets[index].MaxConcurrency > 1024 {
			return nil, fmt.Errorf("%w: RouteTarget limits are invalid", ErrInvalidInput)
		}
		if targets[index].AutoConcurrency {
			targets[index].MaxConcurrency = 1
		}
	}
	sort.Slice(targets, func(left, right int) bool {
		return targets[left].PhysicalModelID < targets[right].PhysicalModelID
	})
	return targets, nil
}

func validateRouteTargetReferences(ctx context.Context, tx *sql.Tx, targets []RouteTargetInput) error {
	for _, target := range targets {
		var count int
		if err := tx.QueryRowContext(ctx, `
SELECT COUNT(*)
FROM physical_models AS p
JOIN backends AS b ON b.id = p.backend_id
WHERE p.id = ? AND b.archived_at IS NULL`, target.PhysicalModelID).Scan(&count); err != nil {
			return fmt.Errorf("validate RouteTarget reference: %w", err)
		}
		if count != 1 {
			return fmt.Errorf("%w: RouteTarget PhysicalModel does not exist on an active Backend", ErrInvalidInput)
		}
	}
	return nil
}

func upsertRouteTargets(
	ctx context.Context,
	tx *sql.Tx,
	logicalModelID string,
	current []RouteTarget,
	targets []RouteTargetInput,
	now int64,
) error {
	wanted := make(map[string]struct{}, len(targets))
	for _, target := range targets {
		wanted[target.PhysicalModelID] = struct{}{}
		policy, err := target.Policy.encode()
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `
INSERT INTO route_targets (
    logical_model_id, physical_model_id, enabled, weight,
    max_concurrency, auto_concurrency, created_at, updated_at, policy
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(logical_model_id, physical_model_id) DO UPDATE SET
    enabled = excluded.enabled,
    weight = excluded.weight,
    max_concurrency = excluded.max_concurrency,
    auto_concurrency = excluded.auto_concurrency, policy = excluded.policy,
    updated_at = excluded.updated_at`,
			logicalModelID, target.PhysicalModelID, boolInteger(target.Enabled),
			target.Weight, target.MaxConcurrency, target.AutoConcurrency, now, now, policy)
		if err != nil {
			return fmt.Errorf("upsert RouteTarget: %w", err)
		}
	}
	for _, target := range current {
		if _, keep := wanted[target.PhysicalModelID]; keep {
			continue
		}
		if _, err := tx.ExecContext(ctx, `
DELETE FROM route_targets WHERE logical_model_id = ? AND physical_model_id = ?`,
			logicalModelID, target.PhysicalModelID); err != nil {
			return fmt.Errorf("remove RouteTarget: %w", err)
		}
	}
	return nil
}

func changedLogicalModelFields(current LogicalModel, input UpdateLogicalModelInput, targets []RouteTargetInput) []string {
	changed := make([]string, 0, 4)
	if current.Name != input.Name {
		changed = append(changed, "name")
	}
	if current.Description != input.Description {
		changed = append(changed, "description")
	}
	if current.Enabled != input.Enabled {
		changed = append(changed, "enabled")
	}
	if !routeTargetsEqual(current.Targets, targets) {
		changed = append(changed, "targets")
	}
	return changed
}

func routeTargetsEqual(current []RouteTarget, replacement []RouteTargetInput) bool {
	if len(current) != len(replacement) {
		return false
	}
	for index := range current {
		if !slices.Equal(current[index].Policy.Tags, replacement[index].Policy.Tags) || !maps.Equal(current[index].Policy.Capabilities, replacement[index].Policy.Capabilities) || current[index].PhysicalModelID != replacement[index].PhysicalModelID ||
			current[index].Enabled != replacement[index].Enabled ||
			current[index].Weight != replacement[index].Weight ||
			current[index].AutoConcurrency != replacement[index].AutoConcurrency ||
			(!current[index].AutoConcurrency && current[index].MaxConcurrency != replacement[index].MaxConcurrency) {
			return false
		}
	}
	return true
}

func hasEnabledTargetInput(targets []RouteTargetInput) bool {
	for _, target := range targets {
		if target.Enabled {
			return true
		}
	}
	return false
}

func hasEnabledRouteTarget(targets []RouteTarget) bool {
	for _, target := range targets {
		if target.Enabled {
			return true
		}
	}
	return false
}

func containsString(values []string, expected string) bool {
	for _, value := range values {
		if value == expected {
			return true
		}
	}
	return false
}

const logicalModelSelect = `
SELECT id, name, description, enabled, revision, created_at, updated_at, archived_at, routing_rules
FROM logical_models `

func logicalModelByID(ctx context.Context, query queryRower, logicalModelID string, includeArchived bool) (LogicalModel, error) {
	condition := "WHERE id = ? AND archived_at IS NULL"
	if includeArchived {
		condition = "WHERE id = ?"
	}
	model, err := scanLogicalModel(query.QueryRowContext(ctx, logicalModelSelect+condition, logicalModelID))
	if errors.Is(err, sql.ErrNoRows) {
		return LogicalModel{}, ErrLogicalModelNotFound
	}
	if err != nil {
		return LogicalModel{}, fmt.Errorf("read LogicalModel: %w", err)
	}
	targets, err := routeTargetsForLogicalModel(ctx, query, logicalModelID)
	if err != nil {
		return LogicalModel{}, err
	}
	model.Targets = targets
	return model, nil
}

func scanLogicalModel(scanner rowScanner) (LogicalModel, error) {
	var model LogicalModel
	var enabled int
	var archived sql.NullInt64
	var rules string
	if err := scanner.Scan(
		&model.ID, &model.Name, &model.Description, &enabled, &model.Revision,
		&model.CreatedAt, &model.UpdatedAt, &archived, &rules,
	); err != nil {
		return LogicalModel{}, err
	}
	if rules != "[]" {
		if err := json.Unmarshal([]byte(rules), &model.Rules); err != nil {
			return LogicalModel{}, err
		}
	}
	model.Enabled = enabled == 1
	if archived.Valid {
		model.ArchivedAt = &archived.Int64
	}
	return model, nil
}

type queryRows interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// Discovery normally runs every minute. A failed refresh cannot leave an old
// capacity in service indefinitely. Queries bind the same model/provider pair.
const detectedConcurrencySQL = `CASE
 WHEN p.availability != 'available' OR p.last_seen_at NOT BETWEEN unixepoch('subsec')*1000-300000 AND unixepoch('subsec')*1000+1 THEN 0
 WHEN NOT json_valid(p.metadata_json) THEN 0
 WHEN json_type(p.metadata_json,'$.reported_concurrency.value') = 'integer'
  AND json_extract(p.metadata_json,'$.reported_concurrency.value') BETWEEN 1 AND 1024
  AND json_extract(p.metadata_json,'$.reported_concurrency.confidence') = 'high'
  AND json_extract(p.metadata_json,'$.reported_concurrency.source') = CASE b.effective_provider
   WHEN 'vllm' THEN 'vllm_kv_cache_max_concurrency'
   WHEN 'llama_cpp' THEN 'llama_total_slots'
   WHEN 'sglang' THEN 'sglang_max_running_requests'
   WHEN 'lmstudio' THEN 'lmstudio_loaded_parallel' END
 THEN json_extract(p.metadata_json,'$.reported_concurrency.value')
 ELSE 0 END`

const effectiveConcurrencySQL = `CASE WHEN rt.auto_concurrency = 0 THEN rt.max_concurrency
 ELSE MAX(1, ` + detectedConcurrencySQL + `) END`

func routeTargetsForLogicalModel(ctx context.Context, query any, logicalModelID string) ([]RouteTarget, error) {
	rowsQuery, ok := query.(queryRows)
	if !ok {
		return nil, fmt.Errorf("read RouteTargets: unsupported query executor")
	}
	rows, err := rowsQuery.QueryContext(ctx, `
SELECT
    rt.physical_model_id, p.backend_id, b.name, p.upstream_model_id,
    p.availability, rt.enabled, rt.weight, rt.auto_concurrency, `+effectiveConcurrencySQL+`,
    rt.created_at, rt.updated_at, rt.policy
FROM route_targets AS rt
JOIN physical_models AS p ON p.id = rt.physical_model_id
JOIN backends AS b ON b.id = p.backend_id
WHERE rt.logical_model_id = ?
ORDER BY rt.physical_model_id COLLATE BINARY`, logicalModelID)
	if err != nil {
		return nil, fmt.Errorf("list RouteTargets: %w", err)
	}
	defer rows.Close()
	targets := make([]RouteTarget, 0)
	for rows.Next() {
		var target RouteTarget
		var enabled int
		var policy string
		if err := rows.Scan(
			&target.PhysicalModelID, &target.BackendID, &target.BackendName,
			&target.UpstreamModelID, &target.Availability, &enabled,
			&target.Weight, &target.AutoConcurrency, &target.MaxConcurrency, &target.CreatedAt, &target.UpdatedAt, &policy,
		); err != nil {
			return nil, fmt.Errorf("scan RouteTarget: %w", err)
		}
		if err := json.Unmarshal([]byte(policy), &target.Policy); err != nil {
			return nil, err
		}
		target.Enabled = enabled == 1
		targets = append(targets, target)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate RouteTargets: %w", err)
	}
	return targets, nil
}

func (repository *Repository) appendLogicalModelAudit(
	ctx context.Context,
	tx *sql.Tx,
	logicalModelID string,
	kind string,
	revision int64,
	changed []string,
	now int64,
) error {
	if logicalModelID == "" || revision < 1 || kind != "create" && kind != "update" && kind != "archive" {
		return fmt.Errorf("%w: invalid LogicalModel audit", ErrInvalidInput)
	}
	for _, field := range changed {
		if field != "name" && field != "description" && field != "enabled" && field != "targets" && field != "archived_at" && field != "rules" {
			return fmt.Errorf("%w: invalid LogicalModel audit field", ErrInvalidInput)
		}
	}
	details, err := json.Marshal(struct {
		Kind          string   `json:"kind"`
		Revision      int64    `json:"revision"`
		ChangedFields []string `json:"changed_fields"`
	}{Kind: kind, Revision: revision, ChangedFields: append([]string(nil), changed...)})
	if err != nil {
		return fmt.Errorf("encode LogicalModel audit: %w", err)
	}
	metadata := auditMetadataFromContext(ctx)
	var actor any
	if metadata.ActorAdminID != "" {
		actor = metadata.ActorAdminID
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO audit_logs (
    actor_admin_id, event_type, outcome, resource_type, resource_id,
    request_id, remote_addr, details_json, created_at
) VALUES (?, ?, 'success', 'logical_model', ?, ?, ?, ?, ?)`,
		actor, "logical_model."+kind, logicalModelID, metadata.RequestID,
		metadata.RemoteAddr, string(details), now); err != nil {
		return fmt.Errorf("append LogicalModel audit: %w", err)
	}
	return nil
}

func mapLogicalModelWriteError(operation string, err error) error {
	var sqliteError *sqlite.Error
	if errors.As(err, &sqliteError) && sqliteError.Code() == sqlite3.SQLITE_CONSTRAINT_UNIQUE {
		return errors.Join(ErrLogicalModelConflict, fmt.Errorf("%s: active LogicalModel name already exists", operation))
	}
	return fmt.Errorf("%s: %w", operation, err)
}

// LogicalModelNames projects only display names needed by a live dashboard snapshot.
func (repository *Repository) LogicalModelNames(ctx context.Context, ids []string) (map[string]string, error) {
	return store.LookupNames(ctx, repository.db, `SELECT id,name FROM logical_models WHERE archived_at IS NULL AND id IN (SELECT value FROM json_each(?))`, ids)
}
