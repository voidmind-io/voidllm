package db

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

// personalFixture creates an org with two member users and returns them.
type personalFixture struct {
	org          *Org
	otherOrg     *Org
	owner, other *User
}

func newPersonalFixture(t *testing.T, d *DB) personalFixture {
	t.Helper()
	ctx := context.Background()
	f := personalFixture{
		org:      mustCreateOrg(t, d, CreateOrgParams{Name: "Personal Org", Slug: "personal-org"}),
		otherOrg: mustCreateOrg(t, d, CreateOrgParams{Name: "Other Org", Slug: "personal-other-org"}),
		owner:    mustCreateUser(t, d, CreateUserParams{Email: "owner@example.com", DisplayName: "Owner", PasswordHash: testPasswordHash(t), AuthProvider: "local"}),
		other:    mustCreateUser(t, d, CreateUserParams{Email: "other@example.com", DisplayName: "Other", PasswordHash: testPasswordHash(t), AuthProvider: "local"}),
	}
	for _, u := range []*User{f.owner, f.other} {
		if _, err := d.CreateOrgMembership(ctx, CreateOrgMembershipParams{OrgID: f.org.ID, UserID: u.ID, Role: "member"}); err != nil {
			t.Fatalf("CreateOrgMembership: %v", err)
		}
	}
	return f
}

func personalParams(alias, orgID, userID string) CreateMCPServerParams {
	p := defaultMCPParams(alias)
	p.OrgID = &orgID
	p.OwnerUserID = &userID
	return p
}

func aliasesOf(servers []MCPServer) map[string]bool {
	m := make(map[string]bool, len(servers))
	for _, s := range servers {
		m[s.Alias] = true
	}
	return m
}

func TestCreateMCPServer_PersonalOwnerValidation(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		f := newPersonalFixture(t, d)
		ctx := context.Background()

		got := mustCreateMCPServer(t, d, personalParams("mine", f.org.ID, f.owner.ID))
		if got.OwnerUserID == nil || *got.OwnerUserID != f.owner.ID {
			t.Fatalf("OwnerUserID = %v, want %q", got.OwnerUserID, f.owner.ID)
		}

		missing := "00000000-0000-0000-0000-000000000000"
		cases := map[string]CreateMCPServerParams{
			"unknown user":      personalParams("a1", f.org.ID, missing),
			"not an org member": personalParams("a2", f.otherOrg.ID, f.owner.ID),
		}
		withTeam := personalParams("a3", f.org.ID, f.owner.ID)
		team := mustCreateTeamForMCP(t, d, f.org.ID, "personal")
		withTeam.TeamID = &team.ID
		cases["with team"] = withTeam
		noOrg := defaultMCPParams("a4")
		noOrg.OwnerUserID = &f.owner.ID
		cases["without org"] = noOrg

		for name, p := range cases {
			if _, err := d.CreateMCPServer(ctx, p); !errors.Is(err, ErrInvalidOwner) {
				t.Errorf("%s: err = %v, want ErrInvalidOwner", name, err)
			}
		}
	})
}

func TestMCPServerAliasUniquePerOwner(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		f := newPersonalFixture(t, d)
		ctx := context.Background()

		mustCreateMCPServer(t, d, orgScopedMCPParams("shared", f.org.ID))
		mustCreateMCPServer(t, d, personalParams("shared", f.org.ID, f.owner.ID))
		mustCreateMCPServer(t, d, personalParams("shared", f.org.ID, f.other.ID))

		if _, err := d.CreateMCPServer(ctx, personalParams("shared", f.org.ID, f.owner.ID)); !errors.Is(err, ErrConflict) {
			t.Errorf("duplicate personal alias: err = %v, want ErrConflict", err)
		}
	})
}

func TestMCPServerPersonalIsolationInQueries(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		f := newPersonalFixture(t, d)
		ctx := context.Background()
		team := mustCreateTeamForMCP(t, d, f.org.ID, "iso")

		mustCreateMCPServer(t, d, orgScopedMCPParams("org-srv", f.org.ID))
		mustCreateMCPServer(t, d, defaultMCPParams("global-srv"))
		mustCreateMCPServer(t, d, personalParams("owner-only", f.org.ID, f.owner.ID))
		inactive := mustCreateMCPServer(t, d, personalParams("owner-off", f.org.ID, f.owner.ID))
		if _, err := d.UpdateMCPServer(ctx, inactive.ID, UpdateMCPServerParams{IsActive: ptrBool(false)}); err != nil {
			t.Fatalf("deactivate: %v", err)
		}

		byOrg := func(user string) map[string]bool {
			s, err := d.ListMCPServersByOrg(ctx, f.org.ID, user)
			if err != nil {
				t.Fatalf("ListMCPServersByOrg: %v", err)
			}
			return aliasesOf(s)
		}
		byTeam := func(user string) map[string]bool {
			s, err := d.ListMCPServersByTeam(ctx, team.ID, f.org.ID, user)
			if err != nil {
				t.Fatalf("ListMCPServersByTeam: %v", err)
			}
			return aliasesOf(s)
		}
		for name, list := range map[string]func(string) map[string]bool{"org": byOrg, "team": byTeam} {
			if got := list(f.owner.ID); !got["owner-only"] || !got["org-srv"] || !got["global-srv"] || got["owner-off"] {
				t.Errorf("%s list for owner = %v", name, got)
			}
			for _, user := range []string{f.other.ID, ""} {
				if got := list(user); got["owner-only"] || !got["org-srv"] || !got["global-srv"] {
					t.Errorf("%s list for %q = %v, want no personal server", name, user, got)
				}
			}
		}

		own, err := d.ListMCPServersByOwner(ctx, f.owner.ID, f.org.ID)
		if err != nil {
			t.Fatalf("ListMCPServersByOwner: %v", err)
		}
		if got := aliasesOf(own); len(got) != 2 || !got["owner-only"] || !got["owner-off"] {
			t.Errorf("ListMCPServersByOwner = %v, want both personal servers incl. inactive", got)
		}
		if other, _ := d.ListMCPServersByOwner(ctx, f.other.ID, f.org.ID); len(other) != 0 {
			t.Errorf("other user owner list = %d servers, want 0", len(other))
		}
		if wrongOrg, _ := d.ListMCPServersByOwner(ctx, f.owner.ID, f.otherOrg.ID); len(wrongOrg) != 0 {
			t.Errorf("owner list in another org = %d servers, want 0", len(wrongOrg))
		}

		all, err := d.ListPersonalMCPServersByOrg(ctx, f.org.ID)
		if err != nil {
			t.Fatalf("ListPersonalMCPServersByOrg: %v", err)
		}
		plain := make([]MCPServer, len(all))
		for i := range all {
			plain[i] = all[i].MCPServer
			if all[i].OwnerEmail != f.owner.Email || all[i].OwnerName != f.owner.DisplayName {
				t.Errorf("owner of %q = %q/%q, want %q/%q", all[i].Alias,
					all[i].OwnerEmail, all[i].OwnerName, f.owner.Email, f.owner.DisplayName)
			}
		}
		if got := aliasesOf(plain); len(got) != 2 || !got["owner-only"] {
			t.Errorf("ListPersonalMCPServersByOrg = %v", got)
		}

		global, err := d.ListMCPServers(ctx)
		if err != nil {
			t.Fatalf("ListMCPServers: %v", err)
		}
		if got := aliasesOf(global); got["owner-only"] || got["org-srv"] {
			t.Errorf("global list = %v, want only global servers", got)
		}

		loaded, err := d.LoadAllActiveMCPServers(ctx)
		if err != nil {
			t.Fatalf("LoadAllActiveMCPServers: %v", err)
		}
		if got := aliasesOf(loaded); !got["owner-only"] || got["owner-off"] {
			t.Errorf("LoadAllActive = %v, want every active server incl. personal", got)
		}
	})
}

func TestGetMCPServerByAliasScoped_PersonalShadowing(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		f := newPersonalFixture(t, d)
		ctx := context.Background()
		team := mustCreateTeamForMCP(t, d, f.org.ID, "shadow")

		orgSrv := mustCreateMCPServer(t, d, orgScopedMCPParams("dup", f.org.ID))
		teamSrv := mustCreateMCPServer(t, d, teamScopedMCPParams("team-dup", f.org.ID, team.ID))
		mine := mustCreateMCPServer(t, d, personalParams("dup", f.org.ID, f.owner.ID))
		mineTeam := mustCreateMCPServer(t, d, personalParams("team-dup", f.org.ID, f.owner.ID))
		solo := mustCreateMCPServer(t, d, personalParams("solo", f.org.ID, f.owner.ID))

		check := func(alias, team, user, wantID string) {
			t.Helper()
			got, err := d.GetMCPServerByAliasScoped(ctx, alias, f.org.ID, team, user)
			if wantID == "" {
				if !errors.Is(err, ErrNotFound) {
					t.Errorf("%s user=%q: err = %v, want ErrNotFound", alias, user, err)
				}
				return
			}
			if err != nil || got.ID != wantID {
				t.Errorf("%s user=%q: got %v err %v, want %s", alias, user, got, err, wantID)
			}
		}
		check("dup", "", f.owner.ID, mine.ID)
		check("dup", "", f.other.ID, orgSrv.ID)
		check("dup", "", "", orgSrv.ID)
		// A personal server beats a team server of the same alias for its owner only.
		check("team-dup", team.ID, f.owner.ID, mineTeam.ID)
		check("team-dup", team.ID, f.other.ID, teamSrv.ID)
		check("solo", "", f.owner.ID, solo.ID)
		check("solo", "", f.other.ID, "")
		check("solo", "", "", "")
	})
}

func TestOrgMCPPersonalServersFlag(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		org := mustCreateOrg(t, d, CreateOrgParams{Name: "Flag Org", Slug: "flag-org"})
		if !org.MCPPersonalServersEnabled {
			t.Fatal("new org must default to personal servers enabled")
		}
		off := false
		updated, err := d.UpdateOrg(ctx, org.ID, UpdateOrgParams{MCPPersonalServersEnabled: &off})
		if err != nil || updated.MCPPersonalServersEnabled {
			t.Fatalf("UpdateOrg off: %v enabled=%v", err, updated != nil && updated.MCPPersonalServersEnabled)
		}
		counts, err := d.GetOrgWithCounts(ctx, org.ID)
		if err != nil || counts.MCPPersonalServersEnabled {
			t.Fatalf("GetOrgWithCounts: %v enabled=%v", err, counts != nil && counts.MCPPersonalServersEnabled)
		}
		list, err := d.ListOrgs(ctx, "", 10, false)
		if err != nil || len(list) != 1 || list[0].MCPPersonalServersEnabled {
			t.Fatalf("ListOrgs: %v %+v", err, list)
		}
		on := true
		if updated, err = d.UpdateOrg(ctx, org.ID, UpdateOrgParams{MCPPersonalServersEnabled: &on}); err != nil || !updated.MCPPersonalServersEnabled {
			t.Fatalf("UpdateOrg on: %v", err)
		}
	})
}

func TestMigration0028_DownThenUp(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		f := newPersonalFixture(t, d)
		ctx := context.Background()
		shared := mustCreateMCPServer(t, d, orgScopedMCPParams("keep", f.org.ID))
		personal := mustCreateMCPServer(t, d, personalParams("keep", f.org.ID, f.owner.ID))
		if _, err := d.CreateToolBlocklistEntry(ctx, personal.ID, "tool", "r", ""); err != nil {
			t.Fatalf("blocklist: %v", err)
		}

		execInTx(t, d, readMigration0020(t, "0028_mcp_user_oauth.down.sql"))
		for _, c := range []struct{ table, col string }{
			{"mcp_servers", "owner_user_id"}, {"mcp_servers", "oauth_client_mode"},
			{"organizations", "mcp_personal_servers_enabled"},
			{"mcp_user_tokens", "id"}, {"mcp_oauth_states", "id"}, {"mcp_oauth_clients", "id"},
		} {
			if columnExists(t, d, c.table, c.col) {
				t.Errorf("%s.%s still exists after the down migration", c.table, c.col)
			}
		}
		// The shared server survives and the old alias index is back.
		var n int
		if err := d.sql.QueryRowContext(ctx, "SELECT COUNT(*) FROM mcp_servers WHERE id = "+d.dialect.Placeholder(1), shared.ID).Scan(&n); err != nil || n != 1 {
			t.Fatalf("shared server after down: n=%d err=%v", n, err)
		}
		if err := d.sql.QueryRowContext(ctx, "SELECT COUNT(*) FROM mcp_servers WHERE id = "+d.dialect.Placeholder(1), personal.ID).Scan(&n); err != nil || n != 0 {
			t.Fatalf("personal server after down: n=%d err=%v", n, err)
		}

		execInTx(t, d, readMigration0020(t, "0028_mcp_user_oauth.up.sql"))
		again := mustCreateMCPServer(t, d, personalParams("keep", f.org.ID, f.owner.ID))
		if again.OwnerUserID == nil {
			t.Error("owner_user_id lost after down+up")
		}
		org, err := d.GetOrg(ctx, f.org.ID)
		if err != nil || !org.MCPPersonalServersEnabled {
			t.Errorf("org flag after down+up: %v enabled=%v", err, org != nil && org.MCPPersonalServersEnabled)
		}
	})
}

func ptrBool(b bool) *bool { return &b }

func TestCreateMCPServer_PersonalDisabledOrgInsideTx(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		f := newPersonalFixture(t, d)
		ctx := context.Background()
		off := false
		if _, err := d.UpdateOrg(ctx, f.org.ID, UpdateOrgParams{MCPPersonalServersEnabled: &off}); err != nil {
			t.Fatalf("UpdateOrg: %v", err)
		}
		if _, err := d.CreateMCPServer(ctx, personalParams("late", f.org.ID, f.owner.ID)); !errors.Is(err, ErrPersonalServersDisabled) {
			t.Errorf("err = %v, want ErrPersonalServersDisabled", err)
		}
		// Shared servers are unaffected by the switch.
		mustCreateMCPServer(t, d, orgScopedMCPParams("shared-ok", f.org.ID))
	})
}

func activePersonalAliases(t *testing.T, d *DB, orgID string) map[string]bool {
	t.Helper()
	servers, err := d.ListPersonalMCPServersByOrg(context.Background(), orgID)
	if err != nil {
		t.Fatalf("ListPersonalMCPServersByOrg: %v", err)
	}
	m := make(map[string]bool, len(servers))
	for _, s := range servers {
		m[s.Alias] = true
	}
	return m
}

func TestPersonalServersEndWithMembershipAndUser(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		f := newPersonalFixture(t, d)
		ctx := context.Background()
		mustCreateMCPServer(t, d, personalParams("owner-srv", f.org.ID, f.owner.ID))
		mustCreateMCPServer(t, d, personalParams("other-srv", f.org.ID, f.other.ID))
		mustCreateMCPServer(t, d, orgScopedMCPParams("org-srv", f.org.ID))

		ms, err := d.ListOrgMemberships(ctx, f.org.ID, "", 50)
		if err != nil {
			t.Fatalf("ListOrgMemberships: %v", err)
		}
		var ownerMembership string
		for _, m := range ms {
			if m.UserID == f.owner.ID {
				ownerMembership = m.ID
			}
		}
		if ownerMembership == "" {
			t.Fatal("owner membership not found")
		}
		if _, _, err := d.DeleteOrgMembership(ctx, ownerMembership); err != nil {
			t.Fatalf("DeleteOrgMembership: %v", err)
		}
		got := activePersonalAliases(t, d, f.org.ID)
		if got["owner-srv"] || !got["other-srv"] {
			t.Errorf("after membership removal personal = %v, want only other-srv", got)
		}
		if own, _ := d.ListMCPServersByOwner(ctx, f.owner.ID, f.org.ID); len(own) != 0 {
			t.Errorf("owner still lists %d personal servers", len(own))
		}
		if all, _ := d.LoadAllActiveMCPServers(ctx); aliasesOf(all)["owner-srv"] || !aliasesOf(all)["org-srv"] {
			t.Errorf("cache load = %v", aliasesOf(all))
		}
		// Without a membership a new personal server is refused.
		if _, err := d.CreateMCPServer(ctx, personalParams("again", f.org.ID, f.owner.ID)); !errors.Is(err, ErrInvalidOwner) {
			t.Errorf("create after removal: err = %v, want ErrInvalidOwner", err)
		}

		if _, _, err := d.DeleteUserAndCleanup(ctx, f.other.ID); err != nil {
			t.Fatalf("DeleteUserAndCleanup: %v", err)
		}
		if got := activePersonalAliases(t, d, f.org.ID); len(got) != 0 {
			t.Errorf("after user deletion personal = %v, want none", got)
		}
	})
}

func TestPersonalServerCreateRacesMembershipRemoval(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		f := newPersonalFixture(t, d)
		ctx := context.Background()
		ms, err := d.ListOrgMemberships(ctx, f.org.ID, "", 50)
		if err != nil {
			t.Fatalf("ListOrgMemberships: %v", err)
		}
		var membershipID string
		for _, m := range ms {
			if m.UserID == f.owner.ID {
				membershipID = m.ID
			}
		}

		done := make(chan struct{})
		go func() {
			defer close(done)
			for i := 0; i < 30; i++ {
				// Failures after the removal are expected; the invariant below is what counts.
				_, _ = d.CreateMCPServer(ctx, personalParams(fmt.Sprintf("race-%d", i), f.org.ID, f.owner.ID))
			}
		}()
		time.Sleep(5 * time.Millisecond)
		_, _, _ = d.DeleteOrgMembership(ctx, membershipID)
		<-done

		if got := activePersonalAliases(t, d, f.org.ID); len(got) != 0 {
			t.Errorf("personal servers of a removed member survived: %v", got)
		}
	})
}

func TestMCPUsageReportsRedactPersonalServers(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		org := mustCreateOrg(t, d, CreateOrgParams{Name: "Usage Org", Slug: "usage-org"})
		ms := func(v int) *int { return &v }
		calls := []MCPToolCall{
			{KeyID: "k", KeyType: "user_key", OrgID: org.ID, ServerAlias: "secret-alias", ToolName: "secret-tool", ServerPersonal: true, DurationMS: ms(1), Status: "success"},
			{KeyID: "k", KeyType: "user_key", OrgID: org.ID, ServerAlias: "secret-alias", ToolName: "secret-tool", ServerPersonal: true, DurationMS: ms(1), Status: "success"},
			{KeyID: "k", KeyType: "user_key", OrgID: org.ID, ServerAlias: "shared-alias", ToolName: "shared-tool", DurationMS: ms(1), Status: "success"},
		}
		if err := d.InsertMCPToolCalls(ctx, calls); err != nil {
			t.Fatalf("InsertMCPToolCalls: %v", err)
		}
		from, to := time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
		check := func(name string, groupBy string, wantShared string) {
			aggs, err := d.GetMCPUsageAggregates(ctx, org.ID, from, to, groupBy)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			counts := map[string]int64{}
			for _, a := range aggs {
				counts[a.GroupKey] = a.TotalCalls
			}
			if counts[PersonalReportLabel] != 2 || counts[wantShared] != 1 || len(counts) != 2 {
				t.Errorf("group by %s = %v, want %s=2 and %s=1 only", groupBy, counts, PersonalReportLabel, wantShared)
			}
		}
		check("org server", "server", "shared-alias")
		check("org tool", "tool", "shared-tool")

		scoped, err := d.GetScopedMCPUsageAggregates(ctx, MCPUsageFilter{OrgID: org.ID}, from, to, "server")
		if err != nil {
			t.Fatalf("scoped: %v", err)
		}
		for _, a := range scoped {
			if a.GroupKey == "secret-alias" {
				t.Errorf("scoped report leaks the personal alias")
			}
		}
		cross, err := d.GetCrossOrgMCPUsageAggregates(ctx, from, to, "tool")
		if err != nil {
			t.Fatalf("cross: %v", err)
		}
		for _, a := range cross {
			if a.GroupKey == "secret-tool" {
				t.Errorf("cross-org report leaks the personal tool name")
			}
		}
	})
}

func TestMigration0029_DownThenUp(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		execInTx(t, d, readMigration0020(t, "0029_mcp_tool_calls_personal.down.sql"))
		if columnExists(t, d, "mcp_tool_calls", "server_personal") {
			t.Fatal("server_personal still exists after the down migration")
		}
		execInTx(t, d, readMigration0020(t, "0029_mcp_tool_calls_personal.up.sql"))
		if !columnExists(t, d, "mcp_tool_calls", "server_personal") {
			t.Fatal("server_personal missing after the up migration")
		}
	})
}

func TestPersonalServerCreateRacesUserDeletion(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		f := newPersonalFixture(t, d)
		ctx := context.Background()

		done := make(chan struct{})
		go func() {
			defer close(done)
			for i := 0; i < 30; i++ {
				_, _ = d.CreateMCPServer(ctx, personalParams(fmt.Sprintf("urace-%d", i), f.org.ID, f.owner.ID))
			}
		}()
		time.Sleep(5 * time.Millisecond)
		if _, _, err := d.DeleteUserAndCleanup(ctx, f.owner.ID); err != nil {
			t.Fatalf("DeleteUserAndCleanup: %v", err)
		}
		<-done

		if got := activePersonalAliases(t, d, f.org.ID); len(got) != 0 {
			t.Errorf("personal servers of a deleted user survived: %v", got)
		}
	})
}

func TestDeleteOrgRemovesPersonalServers(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		f := newPersonalFixture(t, d)
		ctx := context.Background()
		mustCreateMCPServer(t, d, personalParams("mine", f.org.ID, f.owner.ID))
		mustCreateMCPServer(t, d, orgScopedMCPParams("org-srv", f.org.ID))
		keep := mustCreateMCPServer(t, d, orgScopedMCPParams("keep", f.otherOrg.ID))

		if _, err := d.DeleteOrg(ctx, f.org.ID); err != nil {
			t.Fatalf("DeleteOrg: %v", err)
		}
		if got := activePersonalAliases(t, d, f.org.ID); len(got) != 0 {
			t.Errorf("personal servers of a deleted org survived: %v", got)
		}
		all, err := d.LoadAllActiveMCPServers(ctx)
		if err != nil {
			t.Fatalf("LoadAllActiveMCPServers: %v", err)
		}
		got := aliasesOf(all)
		if got["mine"] || got["org-srv"] || !got[keep.Alias] {
			t.Errorf("cache load after org deletion = %v, want only the other org's server", got)
		}
	})
}
