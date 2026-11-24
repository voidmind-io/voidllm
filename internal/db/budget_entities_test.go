package db

import (
	"context"
	"testing"

	"github.com/voidmind-io/voidllm/internal/money"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

func TestBudgetEntityLists(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		org := mustCreateOrg(t, d, CreateOrgParams{Name: "Org", Slug: "org-budget"})
		other := mustCreateOrg(t, d, CreateOrgParams{Name: "Other", Slug: "other-budget"})

		// Teams: one with a token limit, one with a cost limit, one without,
		// one deleted, one in another org.
		tokTeam := mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "tok", Slug: "tok", DailyTokenLimit: 10})
		costTeam := mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "cost", Slug: "cost", MonthlyCostLimit: money.Micros(5_000_000)})
		mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "none", Slug: "none"})
		gone := mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "gone", Slug: "gone", DailyTokenLimit: 1})
		if err := d.DeleteTeam(ctx, gone.ID); err != nil {
			t.Fatalf("DeleteTeam: %v", err)
		}
		mustCreateTeam(t, d, CreateTeamParams{OrgID: other.ID, Name: "foreign", Slug: "foreign", DailyTokenLimit: 1})

		teams, err := d.ListTeamsWithBudgets(ctx, org.ID)
		if err != nil {
			t.Fatalf("ListTeamsWithBudgets: %v", err)
		}
		if len(teams) != 2 {
			t.Fatalf("teams = %d, want 2", len(teams))
		}
		got := map[string]bool{teams[0].ID: true, teams[1].ID: true}
		if !got[tokTeam.ID] || !got[costTeam.ID] {
			t.Errorf("teams = %v, want %s and %s", got, tokTeam.ID, costTeam.ID)
		}

		// Memberships.
		u1 := mustCreateUser(t, d, CreateUserParams{Email: "u1@example.com", DisplayName: "User One"})
		u2 := mustCreateUser(t, d, CreateUserParams{Email: "u2@example.com", DisplayName: "User Two"})
		u3 := mustCreateUser(t, d, CreateUserParams{Email: "u3@example.com", DisplayName: "User Three"})
		u4 := mustCreateUser(t, d, CreateUserParams{Email: "u4@example.com", DisplayName: "User Four"})
		for _, u := range []*User{u1, u2, u3, u4} {
			mustCreateMembership(t, d, CreateOrgMembershipParams{OrgID: org.ID, UserID: u.ID, Role: "member"})
		}
		setLimits := func(userID string, tok int64, cost money.Micros) {
			t.Helper()
			var mid string
			ms, err := d.ListOrgMemberships(ctx, org.ID, "", 100)
			if err != nil {
				t.Fatalf("ListOrgMemberships: %v", err)
			}
			for _, m := range ms {
				if m.UserID == userID {
					mid = m.ID
				}
			}
			if _, err := d.UpdateOrgMembership(ctx, mid, UpdateOrgMembershipParams{DailyTokenLimit: &tok, MonthlyCostLimit: &cost}); err != nil {
				t.Fatalf("UpdateOrgMembership: %v", err)
			}
		}
		setLimits(u1.ID, 100, 0)
		setLimits(u2.ID, 0, money.Micros(1_000_000))
		setLimits(u4.ID, 5, 0)
		if err := d.DeleteUser(ctx, u4.ID); err != nil {
			t.Fatalf("DeleteUser: %v", err)
		}

		users, err := d.ListUserBudgets(ctx, org.ID, "")
		if err != nil {
			t.Fatalf("ListUserBudgets: %v", err)
		}
		if len(users) != 2 {
			t.Fatalf("users = %d, want 2 (limit-less and deleted users excluded)", len(users))
		}
		byID := map[string]UserBudget{}
		for _, u := range users {
			byID[u.UserID] = u
		}
		if byID[u1.ID].DisplayName != "User One" || byID[u1.ID].Email != "u1@example.com" || byID[u1.ID].DailyTokenLimit != 100 {
			t.Errorf("user1 = %+v", byID[u1.ID])
		}
		if byID[u2.ID].MonthlyCostLimit != money.Micros(1_000_000) {
			t.Errorf("user2 = %+v", byID[u2.ID])
		}
		one, err := d.ListUserBudgets(ctx, org.ID, u2.ID)
		if err != nil || len(one) != 1 || one[0].UserID != u2.ID {
			t.Errorf("filtered ListUserBudgets = %+v, %v", one, err)
		}

		// Keys.
		mk := func(name string, tok int64, cost money.Micros, keyType string) *APIKey {
			t.Helper()
			p := testKeyParams(org.ID, u1.ID, tokTeam.ID, u1.ID)
			p.Name = name
			p.KeyType = keyType
			p.KeyHash = keygen.Hash(name, testHMACSecret)
			p.DailyTokenLimit = tok
			p.DailyCostLimit = cost
			return mustCreateAPIKey(t, d, p)
		}
		k1 := mk("tok", 10, 0, keygen.KeyTypeUser)
		k2 := mk("cost", 0, money.Micros(2_000_000), keygen.KeyTypeUser)
		mk("none", 0, 0, keygen.KeyTypeUser)
		mk("session", 10, 0, "session_key")
		k5 := mk("deleted", 10, 0, keygen.KeyTypeUser)
		if err := d.DeleteAPIKey(ctx, k5.ID); err != nil {
			t.Fatalf("DeleteAPIKey: %v", err)
		}

		keys, err := d.ListKeysWithBudgets(ctx, org.ID)
		if err != nil {
			t.Fatalf("ListKeysWithBudgets: %v", err)
		}
		if len(keys) != 2 {
			t.Fatalf("keys = %d, want 2", len(keys))
		}
		kg := map[string]bool{keys[0].ID: true, keys[1].ID: true}
		if !kg[k1.ID] || !kg[k2.ID] {
			t.Errorf("keys = %v", kg)
		}
	})
}
