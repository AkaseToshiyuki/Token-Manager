package apikey

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/store"
)

func TestRepositoryLifecycleRevealRotationAndImmediateRevoke(t *testing.T) {
	repository, database, setNow := newRepositoryFixture(t, ":memory:")
	ctx := context.Background()
	maxConcurrency := int64(4)
	expiresAt := int64(60_000)
	issued, err := repository.Create(ctx, CreateInput{
		Name: "Team Agent", Priority: 3,
		Scopes:      []Scope{ScopeOpenAI, ScopeClaude},
		ModelGrants: []string{"model-b", "model-a"},
		ExpiresAt:   &expiresAt,
		Limits:      Limits{MaxConcurrency: &maxConcurrency},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer Clear(issued.Raw)
	if len(issued.Raw) != len(defaultPrefix)+wireSuffix || issued.Resource.Revision != 1 ||
		issued.Resource.Prefix == "" || bytes.Contains([]byte(issued.Resource.Prefix), issued.Raw) {
		t.Fatalf("created API Key projection = %+v", issued.Resource)
	}
	if fmt.Sprintf("%+v", issued.Resource) == string(issued.Raw) {
		t.Fatal("ordinary API Key resource exposed raw key")
	}

	var storedDigest, storedNonce, storedCiphertext []byte
	if err := database.DB().QueryRow(`
SELECT secret_digest, nonce, ciphertext FROM api_key_credentials WHERE api_key_id = ?`, issued.Resource.ID).Scan(
		&storedDigest, &storedNonce, &storedCiphertext,
	); err != nil {
		t.Fatal(err)
	}
	if len(storedDigest) != 32 || len(storedNonce) != 12 || len(storedCiphertext) != envelopeSize ||
		bytes.Contains(storedCiphertext, issued.Raw) || bytes.Equal(storedCiphertext, issued.Raw) {
		t.Fatal("database did not contain a bounded encrypted API Key envelope")
	}

	principal, err := repository.Authenticate(ctx, issued.Raw)
	if err != nil {
		t.Fatal(err)
	}
	if principal.APIKeyID != issued.Resource.ID || principal.Priority != 3 ||
		len(principal.Scopes) != 2 || len(principal.ModelGrants) != 2 ||
		principal.Limits.MaxConcurrency == nil || *principal.Limits.MaxConcurrency != 4 {
		t.Fatalf("authentication principal = %+v", principal)
	}
	if _, err := repository.Reveal(ctx, issued.Resource.ID); !errors.Is(err, ErrRevealForbidden) {
		t.Fatalf("unattributed reveal error = %v", err)
	}
	auditContext := ownerAuditContext(t)
	revealed, err := repository.Reveal(auditContext, issued.Resource.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(revealed.Raw, issued.Raw) {
		Clear(revealed.Raw)
		t.Fatal("revealed API Key differs from created key")
	}
	Clear(revealed.Raw)

	setNow(2_000)
	updated, err := repository.Update(ctx, issued.Resource.ID, 1, UpdateInput{
		Name: "Renamed Agent", Priority: 0, Scopes: []Scope{ScopeClaude},
		ModelGrants: []string{"model-b"}, Limits: Limits{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Revision != 2 || updated.Priority != 0 || len(updated.Scopes) != 1 ||
		updated.Scopes[0] != ScopeClaude || len(updated.ModelGrants) != 1 {
		t.Fatalf("updated API Key = %+v", updated)
	}
	principal, err = repository.Authenticate(ctx, issued.Raw)
	if err != nil || principal.Revision != 2 || principal.Priority != 0 || len(principal.Scopes) != 1 {
		t.Fatalf("updated principal = %+v / %v", principal, err)
	}

	setNow(3_000)
	rotated, err := repository.Rotate(ctx, issued.Resource.ID, 2, 5)
	if err != nil {
		t.Fatal(err)
	}
	defer Clear(rotated.Raw)
	if rotated.Resource.Revision != 3 || bytes.Equal(rotated.Raw, issued.Raw) {
		t.Fatalf("rotated API Key = %+v", rotated.Resource)
	}
	if _, err := repository.Authenticate(ctx, issued.Raw); err != nil {
		t.Fatalf("old credential failed during overlap: %v", err)
	}
	if _, err := repository.Authenticate(ctx, rotated.Raw); err != nil {
		t.Fatalf("new credential failed after rotation: %v", err)
	}
	revealed, err = repository.Reveal(auditContext, issued.Resource.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(revealed.Raw, rotated.Raw) {
		Clear(revealed.Raw)
		t.Fatal("reveal did not return the current rotated credential")
	}
	Clear(revealed.Raw)

	setNow(8_001)
	if _, err := repository.Authenticate(ctx, issued.Raw); !errors.Is(err, ErrInvalidAPIKey) {
		t.Fatalf("expired overlap credential error = %v", err)
	}
	if _, err := repository.Authenticate(ctx, rotated.Raw); err != nil {
		t.Fatalf("current credential failed after overlap: %v", err)
	}
	if err := repository.Revoke(ctx, issued.Resource.ID, 3); err != nil {
		t.Fatal(err)
	}
	if _, err := repository.Authenticate(ctx, rotated.Raw); !errors.Is(err, ErrInvalidAPIKey) {
		t.Fatalf("revoked API Key authentication error = %v", err)
	}
	if _, err := repository.Reveal(auditContext, issued.Resource.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoked API Key reveal error = %v", err)
	}
	listed, err := repository.List(ctx)
	if err != nil || len(listed) != 0 {
		t.Fatalf("active API Key list after revoke = %+v / %v", listed, err)
	}
	var auditCount int
	if err := database.DB().QueryRow(`
SELECT COUNT(*) FROM audit_logs
WHERE resource_id = ? AND event_type IN (
    'api_key.create', 'api_key.update', 'api_key.rotate', 'api_key.reveal', 'api_key.revoke'
)`, issued.Resource.ID).Scan(&auditCount); err != nil {
		t.Fatal(err)
	}
	if auditCount != 6 {
		t.Fatalf("API Key audit count = %d, want 6", auditCount)
	}
	var leakedAudits int
	if err := database.DB().QueryRow(`
SELECT COUNT(*) FROM audit_logs WHERE instr(details_json, ?) > 0`, string(rotated.Raw)).Scan(&leakedAudits); err != nil {
		t.Fatal(err)
	}
	if leakedAudits != 0 {
		t.Fatal("API Key audit leaked raw key")
	}
}

func TestRepositoryValidationConflictsAndAtomicAuditFailure(t *testing.T) {
	repository, database, _ := newRepositoryFixture(t, ":memory:")
	ctx := context.Background()
	created, err := repository.Create(ctx, CreateInput{
		Name: "agent", Priority: 10, Scopes: []Scope{ScopeOpenAI}, ModelGrants: nil,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer Clear(created.Raw)
	if _, err := repository.Create(ctx, CreateInput{
		Name: "AGENT", Priority: 1, Scopes: []Scope{ScopeOpenAI},
	}); !errors.Is(err, ErrConflict) {
		t.Fatalf("case-insensitive duplicate name error = %v", err)
	}
	if _, err := repository.Update(ctx, created.Resource.ID, 99, CreateInput{
		Name: "agent", Priority: 10, Scopes: []Scope{ScopeOpenAI},
	}); !errors.Is(err, ErrRevisionConflict) {
		t.Fatalf("stale update error = %v", err)
	}
	if _, err := repository.Update(ctx, created.Resource.ID, 1, CreateInput{
		Name: "agent", Priority: 10, Scopes: []Scope{ScopeOpenAI},
	}); !errors.Is(err, ErrNoChanges) {
		t.Fatalf("no-op update error = %v", err)
	}
	if _, err := repository.Update(ctx, created.Resource.ID, 1, CreateInput{
		Name: "agent", Priority: 11, Scopes: []Scope{ScopeOpenAI},
	}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("invalid priority error = %v", err)
	}
	if _, err := repository.Update(ctx, created.Resource.ID, 1, CreateInput{
		Name: "agent", Priority: 1, Scopes: []Scope{ScopeOpenAI}, ModelGrants: []string{"missing"},
	}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("missing model grant error = %v", err)
	}

	if _, err := database.DB().Exec(`
CREATE TRIGGER reject_api_key_update_audit
BEFORE INSERT ON audit_logs
WHEN NEW.event_type = 'api_key.update'
BEGIN SELECT RAISE(ABORT, 'reject API Key audit'); END;`); err != nil {
		t.Fatal(err)
	}
	if _, err := repository.Update(ctx, created.Resource.ID, 1, CreateInput{
		Name: "would-rollback", Priority: 1, Scopes: []Scope{ScopeClaude}, ModelGrants: []string{"model-a"},
	}); err == nil {
		t.Fatal("API Key update succeeded despite audit failure")
	}
	unchanged, err := repository.Get(ctx, created.Resource.ID)
	if err != nil {
		t.Fatal(err)
	}
	if unchanged.Name != "agent" || unchanged.Revision != 1 || unchanged.Priority != 10 || unchanged.Scopes[0] != ScopeOpenAI {
		t.Fatalf("audit failure did not roll back API Key update: %+v", unchanged)
	}
}

func TestRevealRejectsTamperedEnvelopeAndAuditFailure(t *testing.T) {
	repository, database, _ := newRepositoryFixture(t, ":memory:")
	issued, err := repository.Create(context.Background(), CreateInput{
		Name: "tamper", Priority: 5, Scopes: []Scope{ScopeOpenAI},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer Clear(issued.Raw)
	if _, err := database.DB().Exec(`DROP TRIGGER api_key_credentials_update_guard`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.DB().Exec(`
UPDATE api_key_credentials SET ciphertext = zeroblob(84)
WHERE api_key_id = ?`, issued.Resource.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := repository.Reveal(ownerAuditContext(t), issued.Resource.ID); !errors.Is(err, ErrEnvelope) {
		t.Fatalf("tampered reveal error = %v", err)
	}

	repository, database, _ = newRepositoryFixture(t, t.TempDir()+"/reveal-audit.db")
	issued, err = repository.Create(context.Background(), CreateInput{
		Name: "audit-failure", Priority: 5, Scopes: []Scope{ScopeOpenAI},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer Clear(issued.Raw)
	if _, err := database.DB().Exec(`
CREATE TRIGGER reject_api_key_reveal_audit
BEFORE INSERT ON audit_logs
WHEN NEW.event_type = 'api_key.reveal'
BEGIN SELECT RAISE(ABORT, 'reject reveal audit'); END;`); err != nil {
		t.Fatal(err)
	}
	if revealed, err := repository.Reveal(ownerAuditContext(t), issued.Resource.ID); err == nil || revealed.Raw != nil {
		Clear(revealed.Raw)
		t.Fatal("reveal returned secret despite audit failure")
	}
}

func TestConcurrentAuthenticateAndRevokeHasNoPostCommitAcceptance(t *testing.T) {
	repository, _, _ := newRepositoryFixture(t, t.TempDir()+"/tokenmanager.db")
	issued, err := repository.Create(context.Background(), CreateInput{
		Name: "concurrent", Priority: 2, Scopes: []Scope{ScopeOpenAI},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer Clear(issued.Raw)

	start := make(chan struct{})
	var workers sync.WaitGroup
	for range 12 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			<-start
			_, _ = repository.Authenticate(context.Background(), issued.Raw)
		}()
	}
	close(start)
	if err := repository.Revoke(context.Background(), issued.Resource.ID, 1); err != nil {
		t.Fatal(err)
	}
	workers.Wait()
	for range 50 {
		if _, err := repository.Authenticate(context.Background(), issued.Raw); !errors.Is(err, ErrInvalidAPIKey) {
			t.Fatalf("post-commit authentication error = %v", err)
		}
	}
}

func newRepositoryFixture(t *testing.T, path string) (*Repository, *store.Store, func(int64)) {
	t.Helper()
	database, err := store.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if _, err := database.DB().Exec(`
INSERT INTO admin_users (
    id, username, display_name, role, password_hash, active,
    password_changed_at, created_at, updated_at
) VALUES ('owner-1', 'owner', 'Owner', 'owner', 'test-hash', 1, 1000, 1000, 1000)`); err != nil {
		t.Fatal(err)
	}
	for _, modelID := range []string{"model-a", "model-b"} {
		if _, err := database.DB().Exec(`
INSERT INTO logical_models (
    id, name, description, enabled, revision, created_at, updated_at
) VALUES (?, ?, '', 1, 1, 1000, 1000)`, modelID, modelID); err != nil {
			t.Fatal(err)
		}
	}
	now := int64(1_000)
	idCounter := 0
	repository, err := NewRepository(
		database.DB(), bytes.Repeat([]byte{0x61}, masterKeyLength),
		WithClock(func() time.Time { return time.UnixMilli(now) }),
		WithIDGenerator(func() (string, error) {
			idCounter++
			return fmt.Sprintf("generated-%d", idCounter), nil
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	return repository, database, func(value int64) { now = value }
}

func ownerAuditContext(t *testing.T) context.Context {
	t.Helper()
	ctx, err := WithAuditMetadata(context.Background(), AuditMetadata{
		ActorAdminID: "owner-1", RequestID: "request-1", RemoteAddr: "127.0.0.1:1234",
	})
	if err != nil {
		t.Fatal(err)
	}
	return ctx
}

func TestPausedKeyRejectsAuthenticationAndResumesOriginalCredential(t *testing.T) {
	repo, _, _ := newRepositoryFixture(t, ":memory:")
	ctx := context.Background()
	key, err := repo.Create(ctx, CreateInput{Name: "pause", Scopes: []Scope{ScopeOpenAI}, ModelGrants: []string{"model-a"}})
	if err != nil {
		t.Fatal(err)
	}
	defer Clear(key.Raw)
	p, err := repo.SetPaused(ctx, key.Resource.ID, key.Resource.Revision, true)
	if err != nil || !p.Paused {
		t.Fatal(p, err)
	}
	if _, err := repo.Authenticate(ctx, key.Raw); !errors.Is(err, ErrKeyPaused) {
		t.Fatalf("paused credential must fail with ErrKeyPaused, got: %v", err)
	}
	// 无效凭据不得因 Key 暂停而泄露暂停状态：仍是 ErrInvalidAPIKey。
	bogus := []byte("tm_live_BadKey00000000." + strings.Repeat("A", 43))
	if _, err := repo.Authenticate(ctx, bogus); !errors.Is(err, ErrInvalidAPIKey) {
		t.Fatalf("invalid credential on paused key must stay ErrInvalidAPIKey, got: %v", err)
	}
	if _, err := repo.SetPaused(ctx, p.ID, p.Revision-1, false); !errors.Is(err, ErrRevisionConflict) {
		t.Fatal("stale revision accepted", err)
	}
	resumed, err := repo.SetPaused(ctx, p.ID, p.Revision, false)
	if err != nil || resumed.Paused {
		t.Fatal(resumed, err)
	}
	if _, err := repo.Authenticate(ctx, key.Raw); err != nil {
		t.Fatal(err)
	}
}

func TestDefaultPriceOnCreation(t *testing.T) {
	repo, database, _ := newRepositoryFixture(t, ":memory:")
	db := database.DB()
	create := func(name string) string {
		t.Helper()
		issued, err := repo.Create(context.Background(), CreateInput{Name: name, Priority: 3, Scopes: []Scope{ScopeOpenAI}, ModelGrants: []string{"model-a"}})
		if err != nil {
			t.Fatal(err)
		}
		Clear(issued.Raw)
		return issued.Resource.ID
	}
	first := create("Before")
	exec := func(s string) {
		t.Helper()
		if _, err := db.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO pricing_plans VALUES('p1','Z','CNY','active',1,1,1,NULL);
 INSERT INTO pricing_versions(id,plan_id,version,allow_estimated,default_input_rate,default_output_rate,created_at)
 VALUES('v1','p1',1,0,10,20,1)`)
	second := create("Only")
	exec(`INSERT INTO pricing_plans VALUES('p2','B','CNY','active',2,1,1,NULL),('p3','A','CNY','archived',1,1,1,1);
 INSERT INTO pricing_versions(id,plan_id,version,allow_estimated,default_input_rate,default_output_rate,created_at)
 VALUES('v2','p2',1,0,10,20,1),('v3','p2',2,0,20,30,1),('v4','p3',1,0,1,2,1)`)
	third := create("Multiple")
	for id, want := range map[string]string{first: "", second: "v1", third: "v3"} {
		var got string
		if err := db.QueryRow(`SELECT COALESCE(a.pricing_version_id,'') FROM api_keys k LEFT JOIN price_assignments a ON a.api_key_id=k.id AND a.valid_from=k.created_at WHERE k.id=?`, id).Scan(&got); err != nil || got != want {
			t.Fatalf("got %q want %q err=%v", got, want, err)
		}
	}
	exec(`CREATE TRIGGER fail_price BEFORE INSERT ON price_assignments BEGIN SELECT RAISE(ABORT,'test'); END;`)
	if _, err := repo.Create(context.Background(), CreateInput{Name: "Rollback", Priority: 3, Scopes: []Scope{ScopeOpenAI}, ModelGrants: []string{"model-a"}}); err == nil {
		t.Fatal("missing error")
	}
	var n int
	if err := db.QueryRow("SELECT count(*) FROM api_keys WHERE name='Rollback'").Scan(&n); err != nil || n != 0 {
		t.Fatalf("rollback %d %v", n, err)
	}
}
