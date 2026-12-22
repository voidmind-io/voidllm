package admin_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"testing"

	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

// TestDeleteTeamMembership_RevokesTeamBoundKeys verifies that removing a member
// revokes the keys bound to that team immediately and after a full reload,
// while the user's other keys and other members' keys keep working.
func TestDeleteTeamMembership_RevokesTeamBoundKeys(t *testing.T) {
	t.Parallel()

	app, database, keyCache := setupTestApp(t, "file:TestDeleteTeamMembership_RevokesKeys?mode=memory&cache=private")
	ctx := context.Background()

	org := mustCreateOrg(t, database, "O", "tm-revoke-org")
	team := mustCreateTeam(t, database, org.ID, "T", "tm-revoke-team")
	otherTeam := mustCreateTeam(t, database, org.ID, "T2", "tm-revoke-team2")
	adminUser := mustCreateUser(t, database, "tm-revoke-admin@example.com", "Admin")
	leaver := mustCreateUser(t, database, "tm-revoke-leaver@example.com", "Leaver")
	stayer := mustCreateUser(t, database, "tm-revoke-stayer@example.com", "Stayer")
	adminKey := mustCreateOrgAdminCallerKey(t, database, keyCache, org.ID, adminUser.ID)
	for _, u := range []*db.User{leaver, stayer} {
		mustCreateMembership(t, database, org.ID, u.ID, auth.RoleMember)
		mustCreateTeamMembership(t, database, team.ID, u.ID, auth.RoleMember)
	}
	mustCreateTeamMembership(t, database, otherTeam.ID, leaver.ID, auth.RoleMember)

	mk := func(userID string, teamID *string) (*db.APIKey, string) {
		plain, err := keygen.Generate(keygen.KeyTypeUser)
		if err != nil {
			t.Fatalf("generate: %v", err)
		}
		k, err := database.CreateAPIKey(ctx, db.CreateAPIKeyParams{
			KeyHash: keygen.Hash(plain, testHMACSecret), KeyHint: keygen.Hint(plain),
			KeyType: keygen.KeyTypeUser, Name: "k", OrgID: org.ID, TeamID: teamID,
			UserID: &userID, CreatedBy: userID,
		})
		if err != nil {
			t.Fatalf("CreateAPIKey: %v", err)
		}
		return k, plain
	}
	teamBound, teamBoundPlain := mk(leaver.ID, &team.ID)
	noTeam, noTeamPlain := mk(leaver.ID, nil)
	otherTeamKey, otherTeamPlain := mk(leaver.ID, &otherTeam.ID)
	stayerKey, stayerPlain := mk(stayer.ID, &team.ID)

	if err := auth.LoadKeysIntoCache(ctx, database, keyCache, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatalf("LoadKeysIntoCache: %v", err)
	}
	hashOf := func(plain string) string { return keygen.Hash(plain, testHMACSecret) }
	if _, ok := keyCache.Get(hashOf(teamBoundPlain)); !ok {
		t.Fatal("team-bound key not cached before removal")
	}

	membership, err := database.ListTeamMemberships(ctx, team.ID, "", 100)
	if err != nil {
		t.Fatalf("ListTeamMemberships: %v", err)
	}
	var membershipID string
	for _, m := range membership {
		if m.UserID == leaver.ID {
			membershipID = m.ID
		}
	}
	if membershipID == "" {
		t.Fatal("leaver membership not found")
	}

	status, body := doJSONBody(t, app, "DELETE", teamMemberItemURL(org.ID, team.ID, membershipID), adminKey, nil)
	if status != http.StatusNoContent {
		t.Fatalf("delete membership status = %d; body: %s", status, body)
	}

	check := func(stage string) {
		t.Helper()
		if _, ok := keyCache.Get(hashOf(teamBoundPlain)); ok {
			t.Errorf("%s: team-bound key still cached", stage)
		}
		for name, plain := range map[string]string{"no team": noTeamPlain, "other team": otherTeamPlain, "other member": stayerPlain} {
			if _, ok := keyCache.Get(hashOf(plain)); !ok {
				t.Errorf("%s: key %q no longer cached", stage, name)
			}
		}
		if st, _ := doJSONBody(t, app, "GET", keysURL(org.ID), teamBoundPlain, nil); st != http.StatusUnauthorized {
			t.Errorf("%s: revoked key status = %d, want 401", stage, st)
		}
	}
	check("after removal")

	all, err := database.ListAPIKeys(ctx, org.ID, "", nil, "", 100, true)
	if err != nil {
		t.Fatalf("ListAPIKeys: %v", err)
	}
	deleted := map[string]bool{}
	for _, k := range all {
		deleted[k.ID] = k.DeletedAt != nil
	}
	if !deleted[teamBound.ID] {
		t.Errorf("team-bound key not soft-deleted")
	}
	for _, k := range []*db.APIKey{noTeam, otherTeamKey, stayerKey} {
		if deleted[k.ID] {
			t.Errorf("key %s must stay active", k.ID)
		}
	}

	if err := auth.LoadKeysIntoCache(ctx, database, keyCache, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatalf("reload: %v", err)
	}
	check("after reload")
}

// TestCreateAPIKey_TeamBoundKeyRequiresOwnerMembership verifies that no caller
// role, org admins included, can create a team-bound user key for a user who
// is not a member of that team.
func TestCreateAPIKey_TeamBoundKeyRequiresOwnerMembership(t *testing.T) {
	t.Parallel()

	app, database, keyCache := setupTestApp(t, "file:TestCreateAPIKey_OwnerMembership?mode=memory&cache=private")

	org := mustCreateOrg(t, database, "O", "ck-owner-org")
	team := mustCreateTeam(t, database, org.ID, "T", "ck-owner-team")
	adminUser := mustCreateUser(t, database, "ck-owner-admin@example.com", "Admin")
	member := mustCreateUser(t, database, "ck-owner-member@example.com", "Member")
	outsider := mustCreateUser(t, database, "ck-owner-outsider@example.com", "Outsider")
	adminKey := mustCreateOrgAdminCallerKey(t, database, keyCache, org.ID, adminUser.ID)
	mustCreateMembership(t, database, org.ID, member.ID, auth.RoleMember)
	mustCreateMembership(t, database, org.ID, outsider.ID, auth.RoleMember)
	mustCreateTeamMembership(t, database, team.ID, member.ID, auth.RoleMember)

	create := func(userID string) int {
		st, _ := doJSONBody(t, app, "POST", keysURL(org.ID), adminKey, map[string]any{
			"name": "k", "key_type": keygen.KeyTypeUser, "user_id": userID, "team_id": team.ID,
		})
		return st
	}
	if st := create(outsider.ID); st != http.StatusBadRequest {
		t.Errorf("org admin creating key for non-member: status = %d, want 400", st)
	}
	if st := create(member.ID); st != http.StatusCreated {
		t.Errorf("org admin creating key for member: status = %d, want 201", st)
	}
}

// TestLoader_DropsTeamBoundKeyAfterDirectMembershipRemoval verifies that the
// key loader alone, without the handler path, refuses a team-bound user key
// whose owner is no longer a member of the team, while keys without a team stay.
func TestLoader_DropsTeamBoundKeyAfterDirectMembershipRemoval(t *testing.T) {
	t.Parallel()

	_, database, keyCache := setupTestApp(t, "file:TestLoader_DropsTeamBoundKey?mode=memory&cache=private")
	ctx := context.Background()

	org := mustCreateOrg(t, database, "O", "ld-org")
	team := mustCreateTeam(t, database, org.ID, "T", "ld-team")
	u := mustCreateUser(t, database, "ld-user@example.com", "U")
	mustCreateMembership(t, database, org.ID, u.ID, auth.RoleMember)
	tm := mustCreateTeamMembership(t, database, team.ID, u.ID, auth.RoleMember)

	mk := func(teamID *string) string {
		plain, err := keygen.Generate(keygen.KeyTypeUser)
		if err != nil {
			t.Fatalf("generate: %v", err)
		}
		if _, err := database.CreateAPIKey(ctx, db.CreateAPIKeyParams{
			KeyHash: keygen.Hash(plain, testHMACSecret), KeyHint: keygen.Hint(plain),
			KeyType: keygen.KeyTypeUser, Name: "k", OrgID: org.ID, TeamID: teamID,
			UserID: &u.ID, CreatedBy: u.ID,
		}); err != nil {
			t.Fatalf("CreateAPIKey: %v", err)
		}
		return keygen.Hash(plain, testHMACSecret)
	}
	boundHash, freeHash := mk(&team.ID), mk(nil)

	reload := func() {
		t.Helper()
		if err := auth.LoadKeysIntoCache(ctx, database, keyCache, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
			t.Fatalf("LoadKeysIntoCache: %v", err)
		}
	}
	reload()
	if _, ok := keyCache.Get(boundHash); !ok {
		t.Fatal("team-bound key must load while the owner is a member")
	}

	if err := database.DeleteTeamMembership(ctx, tm.ID); err != nil {
		t.Fatalf("DeleteTeamMembership: %v", err)
	}
	reload()
	if _, ok := keyCache.Get(boundHash); ok {
		t.Error("team-bound key loaded after direct membership removal")
	}
	if _, ok := keyCache.Get(freeHash); !ok {
		t.Error("key without team must stay loaded")
	}
}

// TestDeleteTeam_EvictsTeamBoundUserKeys verifies that deleting a team evicts
// the team-bound user keys of its members immediately, that they stay out after
// a reload, and that keys without a team are unaffected.
func TestDeleteTeam_EvictsTeamBoundUserKeys(t *testing.T) {
	t.Parallel()

	app, database, keyCache := setupTestApp(t, "file:TestDeleteTeam_EvictsUserKeys?mode=memory&cache=private")
	ctx := context.Background()

	org := mustCreateOrg(t, database, "O", "dt-org")
	team := mustCreateTeam(t, database, org.ID, "T", "dt-team")
	adminUser := mustCreateUser(t, database, "dt-admin@example.com", "Admin")
	member := mustCreateUser(t, database, "dt-member@example.com", "Member")
	adminKey := mustCreateOrgAdminCallerKey(t, database, keyCache, org.ID, adminUser.ID)
	mustCreateMembership(t, database, org.ID, member.ID, auth.RoleMember)
	mustCreateTeamMembership(t, database, team.ID, member.ID, auth.RoleMember)

	mk := func(teamID *string) string {
		plain, err := keygen.Generate(keygen.KeyTypeUser)
		if err != nil {
			t.Fatalf("generate: %v", err)
		}
		if _, err := database.CreateAPIKey(ctx, db.CreateAPIKeyParams{
			KeyHash: keygen.Hash(plain, testHMACSecret), KeyHint: keygen.Hint(plain),
			KeyType: keygen.KeyTypeUser, Name: "k", OrgID: org.ID, TeamID: teamID,
			UserID: &member.ID, CreatedBy: member.ID,
		}); err != nil {
			t.Fatalf("CreateAPIKey: %v", err)
		}
		return plain
	}
	boundPlain, freePlain := mk(&team.ID), mk(nil)
	boundHash, freeHash := keygen.Hash(boundPlain, testHMACSecret), keygen.Hash(freePlain, testHMACSecret)

	reload := func() {
		t.Helper()
		if err := auth.LoadKeysIntoCache(ctx, database, keyCache, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
			t.Fatalf("LoadKeysIntoCache: %v", err)
		}
	}
	reload()
	if _, ok := keyCache.Get(boundHash); !ok {
		t.Fatal("team-bound key not cached before team deletion")
	}

	if status, body := doJSONBody(t, app, "DELETE", teamItemURL(org.ID, team.ID), adminKey, nil); status != http.StatusNoContent {
		t.Fatalf("delete team status = %d; body: %s", status, body)
	}
	check := func(stage string) {
		t.Helper()
		if _, ok := keyCache.Get(boundHash); ok {
			t.Errorf("%s: team-bound key still cached", stage)
		}
		if _, ok := keyCache.Get(freeHash); !ok {
			t.Errorf("%s: key without team no longer cached", stage)
		}
	}
	check("after deletion")
	reload()
	check("after reload")
}
