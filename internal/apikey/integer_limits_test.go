package apikey

import (
	"context"
	"errors"
	"math"
	"testing"
)

func TestManagementIntegerBoundariesAcrossCreateUpdateAndGroup(t *testing.T) {
	r, db, _ := newRepositoryFixture(t, ":memory:")
	defer db.Close()
	ctx := context.Background()
	for _, value := range []int64{MaximumManagementInteger, MaximumManagementInteger + 1, math.MaxInt64} {
		input := CreateInput{Name: "boundary", Priority: 3, Scopes: []Scope{ScopeOpenAI}, Limits: Limits{MonthlyTokenLimit: &value}}
		created, err := r.Create(ctx, input)
		if value > MaximumManagementInteger {
			if !errors.Is(err, ErrInvalidInput) {
				t.Fatalf("create accepted %d: %v", value, err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		Clear(created.Raw)
		for _, invalid := range []int64{MaximumManagementInteger + 1, math.MaxInt64} {
			input.Limits.MonthlyTokenLimit = &invalid
			if _, err := r.Update(ctx, created.Resource.ID, created.Resource.Revision, input); !errors.Is(err, ErrInvalidInput) {
				t.Fatalf("update accepted %d: %v", invalid, err)
			}
		}
		group, err := r.CreateGroup(ctx, "Boundary")
		if err != nil {
			t.Fatal(err)
		}
		group, err = r.SetGroupMembers(ctx, group.ID, group.Revision, []string{created.Resource.ID})
		if err != nil {
			t.Fatal(err)
		}
		for _, invalid := range []int64{MaximumManagementInteger + 1, math.MaxInt64} {
			if _, _, err := r.ApplyGroupLimits(ctx, group.ID, group.Revision, LimitsPatch{"daily_token_limit": &invalid}); !errors.Is(err, ErrInvalidInput) {
				t.Fatalf("bulk accepted %d: %v", invalid, err)
			}
		}
		if _, _, err := r.ApplyGroupLimits(ctx, group.ID, group.Revision, LimitsPatch{"daily_token_limit": &value}); err != nil {
			t.Fatalf("bulk maximum rejected: %v", err)
		}
	}
	for _, invalid := range []int64{-1, MaximumExpiryMillis + 1, math.MaxInt64} {
		if _, err := r.Create(ctx, CreateInput{Name: "date", Priority: 3, Scopes: []Scope{ScopeOpenAI}, ExpiresAt: &invalid}); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("expiry accepted %d: %v", invalid, err)
		}
	}
}
