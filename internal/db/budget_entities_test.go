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
		if _, err := d.DeleteTeam(ctx, gone.ID); err != nil {
			t.Fatalf("DeleteTeam: %v", err)
		}
		mustCreateTeam(t, d, CreateTeamParams{OrgID: other.ID, Name: "foreign", Slug: "foreign", DailyTokenLimit: 1})

		teams, err := d.ListTeamsWithBudgets(ctx, org.ID, nil, 0)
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

		oneTeam, err := d.ListTeamsWithBudgets(ctx, org.ID, []string{costTeam.ID}, 0)
		if err != nil || len(oneTeam) != 1 || oneTeam[0].ID != costTeam.ID {
			t.Errorf("team-filtered ListTeamsWithBudgets = %+v, %v", oneTeam, err)
		}
		capped, err := d.ListTeamsWithBudgets(ctx, org.ID, nil, 1)
		if err != nil || len(capped) != 1 {
			t.Errorf("limited ListTeamsWithBudgets = %d rows, %v, want 1", len(capped), err)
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

		users, err := d.ListUserBudgets(ctx, org.ID, "", 0)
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
		one, err := d.ListUserBudgets(ctx, org.ID, u2.ID, 0)
		if err != nil || len(one) != 1 || one[0].UserID != u2.ID {
			t.Errorf("filtered ListUserBudgets = %+v, %v", one, err)
		}

		cappedUsers, err := d.ListUserBudgets(ctx, org.ID, "", 1)
		if err != nil || len(cappedUsers) != 1 {
			t.Errorf("limited ListUserBudgets = %d rows, %v, want 1", len(cappedUsers), err)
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

		keys, err := d.ListKeysWithBudgets(ctx, org.ID, KeyBudgetFilter{All: true})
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

		// Filtered: user-owned keys are all owned by u1; a team key of tokTeam
		// and a user key of u2 exercise the OR and the type restriction.
		tp := testKeyParams(org.ID, u2.ID, tokTeam.ID, u1.ID)
		tp.Name = "teamkey"
		tp.KeyType = keygen.KeyTypeTeam
		tp.KeyHash = keygen.Hash("teamkey", testHMACSecret)
		tp.UserID = nil
		tp.DailyTokenLimit = 7
		tk := mustCreateAPIKey(t, d, tp)

		ids := func(f KeyBudgetFilter) map[string]bool {
			t.Helper()
			ks, err := d.ListKeysWithBudgets(ctx, org.ID, f)
			if err != nil {
				t.Fatalf("ListKeysWithBudgets(%+v): %v", f, err)
			}
			out := map[string]bool{}
			for _, k := range ks {
				out[k.ID] = true
			}
			return out
		}
		if got := ids(KeyBudgetFilter{UserID: u2.ID}); len(got) != 0 {
			t.Errorf("user u2 keys = %v, want none", got)
		}
		if got := ids(KeyBudgetFilter{UserID: u1.ID}); len(got) != 2 || !got[k1.ID] || !got[k2.ID] {
			t.Errorf("user u1 keys = %v", got)
		}
		if got := ids(KeyBudgetFilter{TeamIDs: []string{tokTeam.ID}}); len(got) != 1 || !got[tk.ID] {
			t.Errorf("team keys = %v, want only the team key", got)
		}
		if got := ids(KeyBudgetFilter{UserID: u1.ID, TeamIDs: []string{tokTeam.ID}}); len(got) != 3 {
			t.Errorf("user+team keys = %v, want 3", got)
		}

		// The caller's own keys are listed whatever their team: here a key of
		// no team and keys of tokTeam, while only costTeam is requested.
		np := testKeyParams(org.ID, u1.ID, "", u1.ID)
		np.Name = "noteam"
		np.TeamID = nil
		np.KeyHash = keygen.Hash("noteam", testHMACSecret)
		np.DailyTokenLimit = 3
		nk := mustCreateAPIKey(t, d, np)
		if got := ids(KeyBudgetFilter{UserID: u1.ID, TeamIDs: []string{costTeam.ID}}); len(got) != 3 || !got[k1.ID] || !got[k2.ID] || !got[nk.ID] {
			t.Errorf("own keys with an unrelated team filter = %v, want k1, k2 and the team-less key", got)
		}
		if got := ids(KeyBudgetFilter{TeamIDs: []string{tokTeam.ID, costTeam.ID}}); len(got) != 1 || !got[tk.ID] {
			t.Errorf("team keys of two teams = %v, want only the team key", got)
		}
		if got := ids(KeyBudgetFilter{}); len(got) != 0 {
			t.Errorf("empty filter keys = %v, want none", got)
		}
		if got := ids(KeyBudgetFilter{All: true, Limit: 2}); len(got) != 2 {
			t.Errorf("limited keys = %d, want 2", len(got))
		}
	})
}
