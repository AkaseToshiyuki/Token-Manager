package apikey

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"testing"
)

func TestGroupsAtomicLimitsAndCredentialIsolation(t *testing.T) {
	r, db, _ := newRepositoryFixture(t, ":memory:")
	defer db.Close()
	ctx := context.Background()
	day := int64(900)
	concurrency := int64(3)
	rpm := int64(40)
	a, err := r.Create(ctx, CreateInput{Name: "a", Priority: 3, Scopes: []Scope{ScopeOpenAI}, ModelGrants: []string{"model-a"}, Limits: Limits{DailyTokenLimit: &day}})
	if err != nil {
		t.Fatal(err)
	}
	defer Clear(a.Raw)
	b, err := r.Create(ctx, CreateInput{Name: "b", Priority: 7, Scopes: []Scope{ScopeClaude}, Limits: Limits{DailyTokenLimit: &day}})
	if err != nil {
		t.Fatal(err)
	}
	defer Clear(b.Raw)
	group, err := r.CreateGroup(ctx, "Team")
	if err != nil {
		t.Fatal(err)
	}
	group, err = r.SetGroupMembers(ctx, group.ID, group.Revision, []string{a.Resource.ID, b.Resource.ID})
	if err != nil {
		t.Fatal(err)
	}
	patch := LimitsPatch{"max_concurrency": &concurrency, "requests_per_minute": &rpm, "daily_token_limit": nil}
	updated, count, err := r.ApplyGroupLimits(ctx, group.ID, group.Revision, patch)
	if err != nil || count != 2 {
		t.Fatalf("apply count=%d err=%v", count, err)
	}
	for _, before := range []Issued{a, b} {
		after, err := r.Get(ctx, before.Resource.ID)
		if err != nil {
			t.Fatal(err)
		}
		if after.Revision != before.Resource.Revision+1 || *after.Limits.MaxConcurrency != 3 || *after.Limits.RequestsPerMinute != 40 || after.Limits.DailyTokenLimit != nil || after.Priority != before.Resource.Priority || !reflect.DeepEqual(after.Scopes, before.Resource.Scopes) || !reflect.DeepEqual(after.ModelGrants, before.Resource.ModelGrants) {
			t.Fatalf("incorrect projection: %+v", after)
		}
		revealed, err := r.Reveal(ownerAuditContext(t), after.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(revealed.Raw, before.Raw) {
			t.Fatal("bulk limits changed credential")
		}
		Clear(revealed.Raw)
	}
	if _, _, err = r.ApplyGroupLimits(ctx, group.ID, group.Revision, patch); !errors.Is(err, ErrRevisionConflict) {
		t.Fatalf("stale group error %v", err)
	}
	if _, _, err = r.ApplyGroupLimits(ctx, updated.ID, updated.Revision, patch); !errors.Is(err, ErrNoChanges) {
		t.Fatalf("no-op error %v", err)
	}
	if err = r.DeleteGroup(ctx, updated.ID, updated.Revision); err != nil {
		t.Fatal(err)
	}
	if _, err = r.Get(ctx, a.Resource.ID); err != nil {
		t.Fatal("deleting group deleted key")
	}
}

func TestGroupMembershipAndAuditFailureRollback(t *testing.T) {
	r, db, _ := newRepositoryFixture(t, ":memory:")
	defer db.Close()
	ctx := context.Background()
	a, err := r.Create(ctx, CreateInput{Name: "a", Priority: 3, Scopes: []Scope{ScopeOpenAI}})
	if err != nil {
		t.Fatal(err)
	}
	defer Clear(a.Raw)
	b, err := r.Create(ctx, CreateInput{Name: "b", Priority: 3, Scopes: []Scope{ScopeOpenAI}})
	if err != nil {
		t.Fatal(err)
	}
	defer Clear(b.Raw)
	g, err := r.CreateGroup(ctx, "team")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.CreateGroup(ctx, "TEAM"); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate name: %v", err)
	}
	g, err = r.SetGroupMembers(ctx, g.ID, g.Revision, []string{a.Resource.ID, b.Resource.ID})
	if err != nil {
		t.Fatal(err)
	}
	other, err := r.CreateGroup(ctx, "other")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.SetGroupMembers(ctx, other.ID, other.Revision, []string{a.Resource.ID}); !errors.Is(err, ErrGroupMembership) {
		t.Fatal(err)
	}
	if _, err = r.SetGroupMembers(ctx, g.ID, g.Revision, []string{a.Resource.ID, "missing"}); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if _, err = db.DB().Exec(`CREATE TRIGGER reject_group_audit BEFORE INSERT ON audit_logs WHEN NEW.event_type='api_key_group.limits' BEGIN SELECT RAISE(ABORT,'reject'); END;`); err != nil {
		t.Fatal(err)
	}
	n := int64(8)
	if _, _, err = r.ApplyGroupLimits(ctx, g.ID, g.Revision, LimitsPatch{"max_concurrency": &n}); err == nil {
		t.Fatal("audit failure accepted")
	}
	for _, key := range []Issued{a, b} {
		got, err := r.Get(ctx, key.Resource.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Revision != 1 || got.Limits.MaxConcurrency != nil {
			t.Fatal("partial batch committed")
		}
	}
	groups, err := r.ListGroups(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, got := range groups {
		if got.ID == g.ID && (got.Revision != g.Revision || len(got.MemberIDs) != 2) {
			t.Fatal("group changed after rollback")
		}
	}
	for _, patch := range []LimitsPatch{nil, {}, {"unknown": &n}, {"max_concurrency": new(int64)}} {
		if _, _, err = r.ApplyGroupLimits(ctx, g.ID, g.Revision, patch); !errors.Is(err, ErrInvalidInput) {
			t.Fatal("accepted invalid limits")
		}
	}
	if err = r.Revoke(ctx, a.Resource.ID, a.Resource.Revision); err != nil {
		t.Fatal(err)
	}
	groups, err = r.ListGroups(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, got := range groups {
		if got.ID == g.ID && (len(got.MemberIDs) != 1 || got.MemberIDs[0] != b.Resource.ID) {
			t.Fatal("revoked key visible")
		}
	}
}
