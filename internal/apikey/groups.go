package apikey

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
)

const MaximumGroups = 200
const MaximumGroupMembers = 1000

var ErrGroupNotFound = errors.New("API Key group not found")
var ErrGroupMembership = errors.New("API Key already belongs to another group")

type Group struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Revision  int64    `json:"revision"`
	MemberIDs []string `json:"member_ids"`
	CreatedAt int64    `json:"created_at"`
	UpdatedAt int64    `json:"updated_at"`
}

// LimitsPatch distinguishes omitted (unchanged) fields from nil (unlimited).
type LimitsPatch map[string]*int64

func mergeLimits(current Limits, patch LimitsPatch) (Limits, error) {
	if len(patch) == 0 {
		return Limits{}, ErrInvalidInput
	}
	for field, value := range patch {
		var copyValue *int64
		if value != nil {
			v := *value
			copyValue = &v
		}
		switch field {
		case "max_concurrency":
			current.MaxConcurrency = copyValue
		case "requests_per_minute":
			current.RequestsPerMinute = copyValue
		case "tokens_per_minute":
			current.TokensPerMinute = copyValue
		case "daily_token_limit":
			current.DailyTokenLimit = copyValue
		case "monthly_token_limit":
			current.MonthlyTokenLimit = copyValue
		default:
			return Limits{}, ErrInvalidInput
		}
	}
	return current, validateLimits(current)
}

func (r *Repository) ListGroups(ctx context.Context) ([]Group, error) {
	// A single query makes group revisions and membership one consistent read.
	rows, err := r.db.QueryContext(ctx, `SELECT g.id, g.name, g.revision, g.created_at, g.updated_at, m.api_key_id
FROM api_key_groups g LEFT JOIN api_key_group_members m ON m.group_id = g.id
AND EXISTS (SELECT 1 FROM api_keys k WHERE k.id = m.api_key_id AND k.status = 'active')
ORDER BY g.created_at, g.id, m.api_key_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	groups := make([]Group, 0)
	for rows.Next() {
		var g Group
		var member sql.NullString
		if err := rows.Scan(&g.ID, &g.Name, &g.Revision, &g.CreatedAt, &g.UpdatedAt, &member); err != nil {
			return nil, err
		}
		if len(groups) == 0 || groups[len(groups)-1].ID != g.ID {
			g.MemberIDs = []string{}
			groups = append(groups, g)
		}
		if member.Valid {
			groups[len(groups)-1].MemberIDs = append(groups[len(groups)-1].MemberIDs, member.String)
		}
	}
	return groups, rows.Err()
}

func normalizeGroupName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if !validAuditText(name, 128, false) {
		return "", ErrInvalidInput
	}
	return name, nil
}

func (r *Repository) CreateGroup(ctx context.Context, name string) (Group, error) {
	name, err := normalizeGroupName(name)
	if err != nil {
		return Group{}, err
	}
	id, err := r.generateID("API Key group")
	if err != nil {
		return Group{}, err
	}
	now := r.now().UTC().UnixMilli()
	g := Group{ID: id, Name: name, Revision: 1, MemberIDs: []string{}, CreatedAt: now, UpdatedAt: now}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return Group{}, err
	}
	defer tx.Rollback()
	var count int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM api_key_groups").Scan(&count); err != nil {
		return Group{}, err
	}
	if count >= MaximumGroups {
		return Group{}, ErrConflict
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO api_key_groups(id,name,revision,created_at,updated_at) VALUES (?,?,1,?,?)", id, name, now, now); err != nil {
		return Group{}, mapWriteError("create group", err)
	}
	if err := appendGroupAudit(ctx, tx, g, "create", nil, 0); err != nil {
		return Group{}, err
	}
	if err := tx.Commit(); err != nil {
		return Group{}, err
	}
	return g, nil
}

func groupByID(ctx context.Context, tx *sql.Tx, id string, revision int64) (Group, error) {
	if err := validateMutationIdentity(id, revision); err != nil {
		return Group{}, err
	}
	var g Group
	err := tx.QueryRowContext(ctx, "SELECT id,name,revision,created_at,updated_at FROM api_key_groups WHERE id=?", id).Scan(&g.ID, &g.Name, &g.Revision, &g.CreatedAt, &g.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Group{}, ErrGroupNotFound
	}
	if err != nil {
		return Group{}, err
	}
	if g.Revision != revision {
		return Group{}, ErrRevisionConflict
	}
	g.MemberIDs = []string{}
	rows, err := tx.QueryContext(ctx, `SELECT m.api_key_id FROM api_key_group_members m JOIN api_keys k ON k.id=m.api_key_id WHERE m.group_id=? AND k.status='active' ORDER BY m.api_key_id`, id)
	if err != nil {
		return Group{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var member string
		if err := rows.Scan(&member); err != nil {
			return Group{}, err
		}
		g.MemberIDs = append(g.MemberIDs, member)
	}
	return g, rows.Err()
}

func (r *Repository) mutateGroup(ctx context.Context, id string, revision int64, kind string, fields []string, mutation func(*sql.Tx, *Group) (int, error)) (Group, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return Group{}, err
	}
	defer tx.Rollback()
	g, err := groupByID(ctx, tx, id, revision)
	if err != nil {
		return Group{}, err
	}
	g.UpdatedAt = max(g.UpdatedAt, r.now().UTC().UnixMilli())
	count, err := mutation(tx, &g)
	if err != nil {
		return Group{}, err
	}
	if kind == "delete" {
		if _, err := tx.ExecContext(ctx, "DELETE FROM api_key_groups WHERE id=? AND revision=?", id, revision); err != nil {
			return Group{}, err
		}
	} else {
		result, err := tx.ExecContext(ctx, "UPDATE api_key_groups SET name=?,revision=revision+1,updated_at=? WHERE id=? AND revision=?", g.Name, g.UpdatedAt, id, revision)
		if err != nil {
			return Group{}, mapWriteError("update group", err)
		}
		if err := requireOneRow(result); err != nil {
			return Group{}, err
		}
	}
	g.Revision++
	if err := appendGroupAudit(ctx, tx, g, kind, fields, count); err != nil {
		return Group{}, err
	}
	if err := tx.Commit(); err != nil {
		return Group{}, err
	}
	return g, nil
}

func (r *Repository) RenameGroup(ctx context.Context, id string, revision int64, name string) (Group, error) {
	name, err := normalizeGroupName(name)
	if err != nil {
		return Group{}, err
	}
	return r.mutateGroup(ctx, id, revision, "rename", []string{"name"}, func(_ *sql.Tx, g *Group) (int, error) {
		if g.Name == name {
			return 0, ErrNoChanges
		}
		g.Name = name
		return 0, nil
	})
}

func (r *Repository) DeleteGroup(ctx context.Context, id string, revision int64) error {
	_, err := r.mutateGroup(ctx, id, revision, "delete", []string{"members"}, func(tx *sql.Tx, g *Group) (int, error) {
		_, err := tx.ExecContext(ctx, "DELETE FROM api_key_group_members WHERE group_id=?", id)
		return len(g.MemberIDs), err
	})
	return err
}

func (r *Repository) SetGroupMembers(ctx context.Context, id string, revision int64, members []string) (Group, error) {
	if members == nil || len(members) > MaximumGroupMembers {
		return Group{}, ErrInvalidInput
	}
	ids := append([]string{}, members...)
	sort.Strings(ids)
	for i, keyID := range ids {
		if validateID(keyID) != nil || i > 0 && ids[i-1] == keyID {
			return Group{}, ErrInvalidInput
		}
	}
	return r.mutateGroup(ctx, id, revision, "members", []string{"members"}, func(tx *sql.Tx, g *Group) (int, error) {
		if reflect.DeepEqual(ids, g.MemberIDs) {
			return 0, ErrNoChanges
		}
		for _, keyID := range ids {
			var status string
			var other sql.NullString
			err := tx.QueryRowContext(ctx, `SELECT k.status,m.group_id FROM api_keys k LEFT JOIN api_key_group_members m ON m.api_key_id=k.id WHERE k.id=?`, keyID).Scan(&status, &other)
			if errors.Is(err, sql.ErrNoRows) || err == nil && status != "active" {
				return 0, ErrNotFound
			}
			if err != nil {
				return 0, err
			}
			if other.Valid && other.String != id {
				return 0, ErrGroupMembership
			}
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM api_key_group_members WHERE group_id=?", id); err != nil {
			return 0, err
		}
		for _, keyID := range ids {
			if _, err := tx.ExecContext(ctx, "INSERT INTO api_key_group_members(api_key_id,group_id) VALUES (?,?)", keyID, id); err != nil {
				return 0, err
			}
		}
		g.MemberIDs = ids
		return len(ids), nil
	})
}

func (r *Repository) ApplyGroupLimits(ctx context.Context, id string, revision int64, patch LimitsPatch) (Group, int, error) {
	if _, err := mergeLimits(Limits{}, patch); err != nil {
		return Group{}, 0, err
	}
	fields := make([]string, 0, len(patch))
	for field := range patch {
		fields = append(fields, field)
	}
	sort.Strings(fields)
	updated := 0
	g, err := r.mutateGroup(ctx, id, revision, "limits", fields, func(tx *sql.Tx, g *Group) (int, error) {
		for _, keyID := range g.MemberIDs {
			current, _, err := resourceByID(ctx, tx, keyID, true)
			if err != nil {
				return 0, err
			}
			limits, err := mergeLimits(current.Limits, patch)
			if err != nil {
				return 0, err
			}
			if reflect.DeepEqual(current.Limits, limits) {
				continue
			}
			result, err := tx.ExecContext(ctx, `UPDATE api_keys SET max_concurrency=?, requests_per_minute=?, tokens_per_minute=?, daily_token_limit=?, monthly_token_limit=?,revision=revision+1,updated_at=? WHERE id=? AND revision=? AND status='active'`, nullableInt64(limits.MaxConcurrency), nullableInt64(limits.RequestsPerMinute), nullableInt64(limits.TokensPerMinute), nullableInt64(limits.DailyTokenLimit), nullableInt64(limits.MonthlyTokenLimit), max(g.UpdatedAt, current.UpdatedAt), keyID, current.Revision)
			if err != nil {
				return 0, mapWriteError("apply group limits", err)
			}
			if err := requireOneRow(result); err != nil {
				return 0, err
			}
			if err := appendAudit(ctx, tx, keyID, "", "update", current.Revision+1, []string{"limits"}, g.UpdatedAt); err != nil {
				return 0, err
			}
			updated++
		}
		if updated == 0 {
			return 0, ErrNoChanges
		}
		return updated, nil
	})
	if err != nil {
		return Group{}, 0, err
	}
	return g, updated, nil
}

func appendGroupAudit(ctx context.Context, tx *sql.Tx, g Group, kind string, fields []string, count int) error {
	metadata := auditMetadataFromContext(ctx)
	var actor any
	if metadata.ActorAdminID != "" {
		actor = metadata.ActorAdminID
	}
	details, err := json.Marshal(struct {
		Revision int64    `json:"revision"`
		Fields   []string `json:"changed_fields"`
		Count    int      `json:"affected_keys"`
	}{g.Revision, fields, count})
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO audit_logs(actor_admin_id,event_type,outcome,resource_type,resource_id,request_id,remote_addr,details_json,created_at) VALUES (?,?,'success','api_key_group',?,?,?,?,?)`, actor, "api_key_group."+kind, g.ID, metadata.RequestID, metadata.RemoteAddr, string(details), g.UpdatedAt)
	if err != nil {
		return fmt.Errorf("append group audit: %w", err)
	}
	return nil
}

func (r *Repository) KeyGroup(ctx context.Context, keyID string) (string, error) {
	var id string
	err := r.db.QueryRowContext(ctx, `SELECT COALESCE((SELECT group_id FROM api_key_group_members WHERE api_key_id=?),'')`, keyID).Scan(&id)
	return id, err
}
