package db

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
)

// inviteParams builds invite params with a unique token hash.
func inviteParams(orgID, email, createdBy, hash string) CreateInviteTokenParams {
	return CreateInviteTokenParams{
		TokenHash: hash,
		TokenHint: "hint",
		OrgID:     orgID,
		Email:     email,
		Role:      "member",
		ExpiresAt: "2099-01-01T00:00:00Z",
		CreatedBy: createdBy,
	}
}

// activeInvites returns the unredeemed invites of an org for an email.
func activeInvites(t *testing.T, d *DB, orgID, email string) []InviteToken {
	t.Helper()
	all, err := d.ListInviteTokens(context.Background(), orgID, "", 100)
	if err != nil {
		t.Fatalf("ListInviteTokens: %v", err)
	}
	var out []InviteToken
	for _, tok := range all {
		if tok.Email == email && tok.RedeemedAt == nil {
			out = append(out, tok)
		}
	}
	return out
}

func TestReplaceInviteToken_ReplacesExisting(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := openMigratedDB(t)
	org := mustCreateOrg(t, d, CreateOrgParams{Name: "O", Slug: "replace-org"})
	user := mustCreateUser(t, d, CreateUserParams{Email: "replace-admin@example.com", DisplayName: "A"})

	old, err := d.CreateInviteToken(ctx, inviteParams(org.ID, "x@example.com", user.ID, "hash-old"))
	if err != nil {
		t.Fatalf("CreateInviteToken: %v", err)
	}
	fresh, err := d.ReplaceInviteToken(ctx, inviteParams(org.ID, "x@example.com", user.ID, "hash-new"))
	if err != nil {
		t.Fatalf("ReplaceInviteToken: %v", err)
	}
	if fresh.ID == old.ID || fresh.TokenHash != "hash-new" {
		t.Errorf("unexpected replacement: %+v", fresh)
	}
	if _, err := d.GetInviteTokenByHash(ctx, "hash-old"); !errors.Is(err, ErrNotFound) {
		t.Errorf("old invite lookup err = %v, want ErrNotFound", err)
	}
	if got := activeInvites(t, d, org.ID, "x@example.com"); len(got) != 1 || got[0].ID != fresh.ID {
		t.Errorf("active invites = %+v, want only the new one", got)
	}
}

func TestReplaceInviteToken_InsertFailureKeepsOld(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := openMigratedDB(t)
	org := mustCreateOrg(t, d, CreateOrgParams{Name: "O", Slug: "replace-fail-org"})
	user := mustCreateUser(t, d, CreateUserParams{Email: "replace-fail@example.com", DisplayName: "A"})

	old, err := d.CreateInviteToken(ctx, inviteParams(org.ID, "x@example.com", user.ID, "hash-old"))
	if err != nil {
		t.Fatalf("CreateInviteToken: %v", err)
	}

	// created_by references a user that does not exist: FK violation on insert,
	// after the delete already ran inside the transaction.
	_, err = d.ReplaceInviteToken(ctx, inviteParams(org.ID, "x@example.com", "no-such-user", "hash-new"))
	if err == nil {
		t.Fatal("ReplaceInviteToken with invalid created_by succeeded, want error")
	}

	got := activeInvites(t, d, org.ID, "x@example.com")
	if len(got) != 1 || got[0].ID != old.ID {
		t.Fatalf("active invites after failed replace = %+v, want the old invite intact", got)
	}
}

func TestReplaceInviteToken_ConcurrentLeavesOneActive(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := openMigratedDB(t)
	org := mustCreateOrg(t, d, CreateOrgParams{Name: "O", Slug: "replace-conc-org"})
	user := mustCreateUser(t, d, CreateUserParams{Email: "replace-conc@example.com", DisplayName: "A"})

	if _, err := d.CreateInviteToken(ctx, inviteParams(org.ID, "x@example.com", user.ID, "hash-seed")); err != nil {
		t.Fatalf("CreateInviteToken: %v", err)
	}

	const n = 16
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := d.ReplaceInviteToken(ctx, inviteParams(org.ID, "x@example.com", user.ID, fmt.Sprintf("hash-%d", i)))
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil && !errors.Is(err, ErrConflict) {
			t.Errorf("ReplaceInviteToken: unexpected error %v", err)
		}
	}

	if got := activeInvites(t, d, org.ID, "x@example.com"); len(got) != 1 {
		t.Fatalf("active invites = %d, want exactly 1", len(got))
	}
}
