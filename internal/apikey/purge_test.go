package apikey

import (
	"context"
	"errors"
	"testing"
)

// 清除仅允许已撤销且无引用的 Key；冻结契约保留的 api_keys 行与凭据不动，
// 其余配置与未计费数据单事务清除并审计留痕。
func TestPurgeRemovesRevokedKeyWithoutReferences(t *testing.T) {
	repo, database, _ := newRepositoryFixture(t, ":memory:")
	ctx := context.Background()
	key, err := repo.Create(ctx, CreateInput{Name: "purge-me", Scopes: []Scope{ScopeOpenAI}, ModelGrants: []string{"model-a"}})
	if err != nil {
		t.Fatal(err)
	}
	defer Clear(key.Raw)
	if err := repo.Revoke(ctx, key.Resource.ID, key.Resource.Revision); err != nil {
		t.Fatal(err)
	}
	if err := repo.Purge(ctx, key.Resource.ID); err != nil {
		t.Fatalf("purge: %v", err)
	}
	db := database.DB()
	var statusValue string
	var count int
	for _, table := range []string{"api_key_scopes", "api_key_model_grants", "price_assignments", "money_holds", "money_budgets"} {
		if err := db.QueryRow(`SELECT COUNT(*) FROM `+table+` WHERE api_key_id = ?`, key.Resource.ID).Scan(&count); err != nil {
			t.Fatalf("%s: %v", table, err)
		}
		if count != 0 {
			t.Fatalf("%s still has %d rows for purged key", table, count)
		}
	}
	// 冻结契约：api_keys 行与凭据保留，撤销态不可逆。
	if err := db.QueryRow(`SELECT status FROM api_keys WHERE id = ?`, key.Resource.ID).Scan(&statusValue); err != nil || statusValue != "revoked" {
		t.Fatalf("purged key row status = %q err=%v, want revoked retained", statusValue, err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM api_key_credentials WHERE api_key_id = ?`, key.Resource.ID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("credentials rows = %d, want 1（按设计保留）", count)
	}
	// 审计留痕：清除动作必须可追溯（revision 递增 + purge 事件）。
	if err := db.QueryRow(`SELECT COUNT(*) FROM audit_logs WHERE resource_id = ? AND json_extract(details_json,'$.kind') = 'purge'`, key.Resource.ID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("audit purge rows = %d, want 1", count)
	}
	var revision int64
	if err := db.QueryRow(`SELECT revision FROM api_keys WHERE id = ?`, key.Resource.ID).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	if revision != key.Resource.Revision+2 { // revoke +1，purge 再 +1
		t.Fatalf("revision after purge = %d, want %d", revision, key.Resource.Revision+2)
	}
	// 幂等：重复清除无引用的已撤销 Key 返回成功（无可删数据）。
	if err := repo.Purge(ctx, key.Resource.ID); err != nil {
		t.Fatalf("second purge = %v, want idempotent success", err)
	}
}

func TestPurgeRejectsActiveUnknownAndReferencedKeys(t *testing.T) {
	repo, database, _ := newRepositoryFixture(t, ":memory:")
	ctx := context.Background()
	key, err := repo.Create(ctx, CreateInput{Name: "active-key", Scopes: []Scope{ScopeOpenAI}, ModelGrants: []string{"model-a"}})
	if err != nil {
		t.Fatal(err)
	}
	defer Clear(key.Raw)
	// 未撤销：拒绝。
	if err := repo.Purge(ctx, key.Resource.ID); !errors.Is(err, ErrNotRevoked) {
		t.Fatalf("purge active key = %v, want ErrNotRevoked", err)
	}
	if err := repo.Revoke(ctx, key.Resource.ID, key.Resource.Revision); err != nil {
		t.Fatal(err)
	}
	// 账本引用：财务记录不可删除。
	db := database.DB()
	if _, err := db.Exec(`
INSERT INTO logical_requests (
    id, api_key_id, api_key_revision, protocol, endpoint, logical_model_id,
    priority, status, accepted_at, queued_at, completed_at, http_status, finalization_digest
) VALUES ('req-1', ?, 1, 'openai', 'chat_completions', 'model-a', 5, 'succeeded', 1000, 1000, 2000, 200, x'0000000000000000000000000000000000000000000000000000000000000000')`, key.Resource.ID); err != nil {
		t.Fatal(err)
	}
	// 请求明细引用：按设计保留，阻塞清除。
	if err := repo.Purge(ctx, key.Resource.ID); !errors.Is(err, ErrKeyHasRequests) {
		t.Fatalf("purge key with requests = %v, want ErrKeyHasRequests", err)
	}
	// 发票引用（账单历史）：财务记录不可删除。
	if _, err := db.Exec(`
INSERT INTO invoices (
    id, api_key_id, api_key_name, api_key_prefix, currency,
    period_start, period_end, status, request_count,
    input_tokens, output_tokens, total_tokens,
    input_amount, output_amount, total_amount,
    created_by_admin_id, created_at
) VALUES (
    'invoice-1', ?, 'active-key', 'tm_live_AbCd12…', 'CNY',
    0, 1, 'draft', 0,
    0, 0, 0,
    0, 0, 0,
    'owner-1', 1000
)`, key.Resource.ID); err != nil {
		t.Fatalf("invoices fixture: %v", err)
	}
	if err := repo.Purge(ctx, key.Resource.ID); !errors.Is(err, ErrKeyHasBilling) {
		t.Fatalf("purge key with invoice = %v, want ErrKeyHasBilling", err)
	}
	// 未知 Key。
	if err := repo.Purge(ctx, "generated-404"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("purge unknown key = %v, want ErrNotFound", err)
	}
}

// 已撤销清单：purgeable 标志区分可清除与被引用阻塞的 Key。
func TestListRevokedMarksPurgeable(t *testing.T) {
	repo, database, _ := newRepositoryFixture(t, ":memory:")
	ctx := context.Background()
	free, err := repo.Create(ctx, CreateInput{Name: "free-key", Scopes: []Scope{ScopeOpenAI}, ModelGrants: []string{"model-a"}})
	if err != nil {
		t.Fatal(err)
	}
	defer Clear(free.Raw)
	used, err := repo.Create(ctx, CreateInput{Name: "used-key", Scopes: []Scope{ScopeOpenAI}, ModelGrants: []string{"model-a"}})
	if err != nil {
		t.Fatal(err)
	}
	defer Clear(used.Raw)
	for _, resource := range []Resource{free.Resource, used.Resource} {
		if err := repo.Revoke(ctx, resource.ID, resource.Revision); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := database.DB().Exec(`
INSERT INTO logical_requests (
    id, api_key_id, api_key_revision, protocol, endpoint, logical_model_id,
    priority, status, accepted_at, queued_at, completed_at, http_status, finalization_digest
) VALUES ('req-used', ?, 1, 'openai', 'chat_completions', 'model-a', 5, 'succeeded', 1000, 1000, 2000, 200, x'0000000000000000000000000000000000000000000000000000000000000000')`, used.Resource.ID); err != nil {
		t.Fatal(err)
	}
	items, err := repo.ListRevoked(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("revoked items = %d, want 2", len(items))
	}
	byName := map[string]RevokedKey{}
	for _, item := range items {
		byName[item.Name] = item
	}
	if !byName["free-key"].Purgeable || byName["free-key"].BlockedBy != "" {
		t.Fatalf("free-key = %+v, want purgeable", byName["free-key"])
	}
	if byName["used-key"].Purgeable || byName["used-key"].BlockedBy != "requests" {
		t.Fatalf("used-key = %+v, want blocked by requests", byName["used-key"])
	}
}
