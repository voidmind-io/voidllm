package db

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/mcp"
	"github.com/voidmind-io/voidllm/pkg/crypto"
)

// mustCreateMCPServer creates an MCP server and fails the test on error.
func mustCreateMCPServer(t *testing.T, d *DB, params CreateMCPServerParams) *MCPServer {
	t.Helper()
	s, err := d.CreateMCPServer(context.Background(), params)
	if err != nil {
		t.Fatalf("mustCreateMCPServer(%q): %v", params.Alias, err)
	}
	return s
}

// defaultMCPParams returns a minimal valid CreateMCPServerParams for the given alias.
// CreatedBy is intentionally left empty (maps to NULL) so that no users row is
// required — the FK is nullable. OrgID and TeamID are nil (global scope).
func defaultMCPParams(alias string) CreateMCPServerParams {
	return CreateMCPServerParams{
		Name:     "Test MCP " + alias,
		Alias:    alias,
		URL:      "https://mcp.example.com/" + alias,
		AuthType: "none",
	}
}

// mustCreateOrgForMCP creates an org for use in MCP server scope tests.
// It uses a unique slug derived from the provided suffix to avoid conflicts.
func mustCreateOrgForMCP(t *testing.T, d *DB, suffix string) *Org {
	t.Helper()
	return mustCreateOrg(t, d, CreateOrgParams{Name: "MCP Org " + suffix, Slug: "mcp-org-" + suffix})
}

// mustCreateTeamForMCP creates a team in the given org for use in MCP server scope tests.
func mustCreateTeamForMCP(t *testing.T, d *DB, orgID, suffix string) *Team {
	t.Helper()
	return mustCreateTeam(t, d, CreateTeamParams{OrgID: orgID, Name: "MCP Team " + suffix, Slug: "mcp-team-" + suffix})
}

// orgScopedMCPParams returns params for an org-scoped MCP server.
func orgScopedMCPParams(alias, orgID string) CreateMCPServerParams {
	p := defaultMCPParams(alias)
	p.OrgID = &orgID
	return p
}

// teamScopedMCPParams returns params for a team-scoped MCP server.
func teamScopedMCPParams(alias, orgID, teamID string) CreateMCPServerParams {
	p := defaultMCPParams(alias)
	p.OrgID = &orgID
	p.TeamID = &teamID
	return p
}

// ---- CreateMCPServer --------------------------------------------------------

func TestCreateMCPServer(t *testing.T) {
	t.Parallel()

	enc := "encrypted-token-value"

	tests := []struct {
		name      string
		params    CreateMCPServerParams
		wantErr   error
		checkFunc func(t *testing.T, got *MCPServer, params CreateMCPServerParams)
	}{
		{
			name: "all fields set returns populated server",
			params: CreateMCPServerParams{
				// CreatedBy is empty so we do not need a users row — the FK is nullable.
				Name:         "GitHub MCP",
				Alias:        "github",
				URL:          "https://mcp.github.com/v1",
				AuthType:     "bearer",
				AuthHeader:   "",
				AuthTokenEnc: &enc,
			},
			wantErr: nil,
			checkFunc: func(t *testing.T, got *MCPServer, params CreateMCPServerParams) {
				t.Helper()
				if got.ID == "" {
					t.Error("ID is empty, want non-empty UUID")
				}
				if got.Name != params.Name {
					t.Errorf("Name = %q, want %q", got.Name, params.Name)
				}
				if got.Alias != params.Alias {
					t.Errorf("Alias = %q, want %q", got.Alias, params.Alias)
				}
				if got.URL != params.URL {
					t.Errorf("URL = %q, want %q", got.URL, params.URL)
				}
				if got.AuthType != params.AuthType {
					t.Errorf("AuthType = %q, want %q", got.AuthType, params.AuthType)
				}
				if got.AuthTokenEnc == nil || *got.AuthTokenEnc != enc {
					t.Errorf("AuthTokenEnc = %v, want %q", got.AuthTokenEnc, enc)
				}
				// created_by is NULL because CreatedBy was empty.
				if got.CreatedBy != nil {
					t.Errorf("CreatedBy = %v, want nil", got.CreatedBy)
				}
				// OrgID and TeamID are nil for global servers.
				if got.OrgID != nil {
					t.Errorf("OrgID = %v, want nil for global server", got.OrgID)
				}
				if got.TeamID != nil {
					t.Errorf("TeamID = %v, want nil for global server", got.TeamID)
				}
				if !got.IsActive {
					t.Error("IsActive = false, want true for new server")
				}
				if got.CreatedAt == "" {
					t.Error("CreatedAt is empty")
				}
				if got.UpdatedAt == "" {
					t.Error("UpdatedAt is empty")
				}
				if got.DeletedAt != nil {
					t.Errorf("DeletedAt = %v, want nil", got.DeletedAt)
				}
			},
		},
		{
			name: "header auth type stores header name",
			params: CreateMCPServerParams{
				Name:       "Notion MCP",
				Alias:      "notion",
				URL:        "https://mcp.notion.so/v1",
				AuthType:   "header",
				AuthHeader: "X-Notion-Token",
			},
			wantErr: nil,
			checkFunc: func(t *testing.T, got *MCPServer, params CreateMCPServerParams) {
				t.Helper()
				if got.AuthHeader != params.AuthHeader {
					t.Errorf("AuthHeader = %q, want %q", got.AuthHeader, params.AuthHeader)
				}
			},
		},
		{
			name: "no auth token leaves AuthTokenEnc nil",
			params: CreateMCPServerParams{
				Name:     "Public MCP",
				Alias:    "public",
				URL:      "https://mcp.public.example.com",
				AuthType: "none",
			},
			wantErr: nil,
			checkFunc: func(t *testing.T, got *MCPServer, _ CreateMCPServerParams) {
				t.Helper()
				if got.AuthTokenEnc != nil {
					t.Errorf("AuthTokenEnc = %v, want nil", got.AuthTokenEnc)
				}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			d := openMigratedDB(t)
			got, err := d.CreateMCPServer(context.Background(), tc.params)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("CreateMCPServer() error = %v, wantErr %v", err, tc.wantErr)
			}
			if tc.wantErr == nil && tc.checkFunc != nil {
				tc.checkFunc(t, got, tc.params)
			}
		})
	}
}

func TestCreateMCPServer_OrgScoped(t *testing.T) {
	t.Parallel()

	d := openMigratedDB(t)
	org := mustCreateOrgForMCP(t, d, "orgscoped")

	params := CreateMCPServerParams{
		Name:     "Org MCP",
		Alias:    "org-scoped",
		URL:      "https://mcp.org.example.com",
		AuthType: "none",
		OrgID:    &org.ID,
	}

	got, err := d.CreateMCPServer(context.Background(), params)
	if err != nil {
		t.Fatalf("CreateMCPServer() error = %v", err)
	}
	if got.OrgID == nil || *got.OrgID != org.ID {
		t.Errorf("OrgID = %v, want %q", got.OrgID, org.ID)
	}
	if got.TeamID != nil {
		t.Errorf("TeamID = %v, want nil for org-scoped server", got.TeamID)
	}
}

func TestCreateMCPServer_TeamScoped(t *testing.T) {
	t.Parallel()

	d := openMigratedDB(t)
	org := mustCreateOrgForMCP(t, d, "teamscoped")
	team := mustCreateTeamForMCP(t, d, org.ID, "ts")

	params := CreateMCPServerParams{
		Name:     "Team MCP",
		Alias:    "team-scoped",
		URL:      "https://mcp.team.example.com",
		AuthType: "none",
		OrgID:    &org.ID,
		TeamID:   &team.ID,
	}

	got, err := d.CreateMCPServer(context.Background(), params)
	if err != nil {
		t.Fatalf("CreateMCPServer() error = %v", err)
	}
	if got.OrgID == nil || *got.OrgID != org.ID {
		t.Errorf("OrgID = %v, want %q", got.OrgID, org.ID)
	}
	if got.TeamID == nil || *got.TeamID != team.ID {
		t.Errorf("TeamID = %v, want %q", got.TeamID, team.ID)
	}
}

func TestCreateMCPServer_DuplicateAlias(t *testing.T) {
	t.Parallel()

	d := openMigratedDB(t)
	mustCreateMCPServer(t, d, defaultMCPParams("dup-alias"))

	_, err := d.CreateMCPServer(context.Background(), defaultMCPParams("dup-alias"))
	if !errors.Is(err, ErrConflict) {
		t.Errorf("CreateMCPServer() error = %v, want ErrConflict", err)
	}
}

// Same alias is allowed across different scopes because the unique index is on
// (ifnull(org_id,”), ifnull(team_id,”), alias) covering non-deleted rows.
func TestCreateMCPServer_SameAliasAcrossScopes(t *testing.T) {
	t.Parallel()

	d := openMigratedDB(t)
	org := mustCreateOrgForMCP(t, d, "crossscope")
	team := mustCreateTeamForMCP(t, d, org.ID, "cs")

	// Global server with alias "shared".
	mustCreateMCPServer(t, d, defaultMCPParams("shared"))

	// Org-scoped server with the same alias — should succeed.
	_, err := d.CreateMCPServer(context.Background(), orgScopedMCPParams("shared", org.ID))
	if err != nil {
		t.Errorf("CreateMCPServer() org-scoped with same alias error = %v, want nil", err)
	}

	// Team-scoped server with the same alias — should succeed.
	_, err = d.CreateMCPServer(context.Background(), teamScopedMCPParams("shared", org.ID, team.ID))
	if err != nil {
		t.Errorf("CreateMCPServer() team-scoped with same alias error = %v, want nil", err)
	}

	// Duplicate org-scoped server for same org — should fail.
	_, err = d.CreateMCPServer(context.Background(), orgScopedMCPParams("shared", org.ID))
	if !errors.Is(err, ErrConflict) {
		t.Errorf("CreateMCPServer() duplicate org-scoped error = %v, want ErrConflict", err)
	}
}

// ---- GetMCPServer -----------------------------------------------------------

func TestGetMCPServer(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		setup   func(t *testing.T, d *DB) string // returns id to look up
		wantErr error
	}{
		{
			name: "existing server returns server",
			setup: func(t *testing.T, d *DB) string {
				t.Helper()
				s := mustCreateMCPServer(t, d, defaultMCPParams("get-found"))
				return s.ID
			},
			wantErr: nil,
		},
		{
			name: "non-existent id returns ErrNotFound",
			setup: func(_ *testing.T, _ *DB) string {
				return "00000000-0000-0000-0000-000000000000"
			},
			wantErr: ErrNotFound,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			d := openMigratedDB(t)
			id := tc.setup(t, d)

			got, err := d.GetMCPServer(context.Background(), id)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("GetMCPServer() error = %v, wantErr %v", err, tc.wantErr)
			}
			if tc.wantErr == nil {
				if got == nil {
					t.Fatal("GetMCPServer() = nil, want non-nil")
				}
				if got.ID != id {
					t.Errorf("ID = %q, want %q", got.ID, id)
				}
			}
		})
	}
}

// ---- GetMCPServerByAlias ----------------------------------------------------

func TestGetMCPServerByAlias(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		setup   func(t *testing.T, d *DB) string // returns alias to look up
		wantErr error
	}{
		{
			name: "existing global alias returns server",
			setup: func(t *testing.T, d *DB) string {
				t.Helper()
				mustCreateMCPServer(t, d, defaultMCPParams("by-alias-ok"))
				return "by-alias-ok"
			},
			wantErr: nil,
		},
		{
			name: "unknown alias returns ErrNotFound",
			setup: func(_ *testing.T, _ *DB) string {
				return "does-not-exist"
			},
			wantErr: ErrNotFound,
		},
		{
			name: "soft-deleted server returns ErrNotFound",
			setup: func(t *testing.T, d *DB) string {
				t.Helper()
				s := mustCreateMCPServer(t, d, defaultMCPParams("by-alias-deleted"))
				if err := d.DeleteMCPServer(context.Background(), s.ID); err != nil {
					t.Fatalf("DeleteMCPServer: %v", err)
				}
				return "by-alias-deleted"
			},
			wantErr: ErrNotFound,
		},
		{
			name: "org-scoped server not returned by global lookup",
			setup: func(t *testing.T, d *DB) string {
				t.Helper()
				org := mustCreateOrgForMCP(t, d, "byalias-orgonly")
				mustCreateMCPServer(t, d, orgScopedMCPParams("org-only", org.ID))
				return "org-only"
			},
			wantErr: ErrNotFound,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			d := openMigratedDB(t)
			alias := tc.setup(t, d)

			got, err := d.GetMCPServerByAlias(context.Background(), alias)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("GetMCPServerByAlias() error = %v, wantErr %v", err, tc.wantErr)
			}
			if tc.wantErr == nil {
				if got == nil {
					t.Fatal("GetMCPServerByAlias() = nil, want non-nil")
				}
				if got.Alias != alias {
					t.Errorf("Alias = %q, want %q", got.Alias, alias)
				}
			}
		})
	}
}

// ---- GetMCPServerByAliasScoped ----------------------------------------------

func TestGetMCPServerByAliasScoped(t *testing.T) {
	t.Parallel()

	t.Run("returns team-scoped server when team matches", func(t *testing.T) {
		t.Parallel()
		d := openMigratedDB(t)
		org := mustCreateOrgForMCP(t, d, "scoped-team-wins")
		team := mustCreateTeamForMCP(t, d, org.ID, "tw")

		mustCreateMCPServer(t, d, defaultMCPParams("tool"))
		mustCreateMCPServer(t, d, orgScopedMCPParams("tool", org.ID))
		mustCreateMCPServer(t, d, teamScopedMCPParams("tool", org.ID, team.ID))

		got, err := d.GetMCPServerByAliasScoped(context.Background(), "tool", org.ID, team.ID, "")
		if err != nil {
			t.Fatalf("GetMCPServerByAliasScoped() error = %v", err)
		}
		if got.TeamID == nil || *got.TeamID != team.ID {
			t.Errorf("TeamID = %v, want %q (team-scoped wins)", got.TeamID, team.ID)
		}
	})

	t.Run("falls back to org-scoped when no team match", func(t *testing.T) {
		t.Parallel()
		d := openMigratedDB(t)
		org := mustCreateOrgForMCP(t, d, "scoped-org-wins")

		mustCreateMCPServer(t, d, defaultMCPParams("tool2"))
		mustCreateMCPServer(t, d, orgScopedMCPParams("tool2", org.ID))

		got, err := d.GetMCPServerByAliasScoped(context.Background(), "tool2", org.ID, "nonexistent-team", "")
		if err != nil {
			t.Fatalf("GetMCPServerByAliasScoped() error = %v", err)
		}
		if got.OrgID == nil || *got.OrgID != org.ID {
			t.Errorf("OrgID = %v, want %q (org-scoped wins over global)", got.OrgID, org.ID)
		}
		if got.TeamID != nil {
			t.Errorf("TeamID = %v, want nil", got.TeamID)
		}
	})

	t.Run("falls back to global when no org or team match", func(t *testing.T) {
		t.Parallel()
		d := openMigratedDB(t)

		mustCreateMCPServer(t, d, defaultMCPParams("tool3"))

		got, err := d.GetMCPServerByAliasScoped(context.Background(), "tool3", "org-c", "team-c", "")
		if err != nil {
			t.Fatalf("GetMCPServerByAliasScoped() error = %v", err)
		}
		if got.OrgID != nil {
			t.Errorf("OrgID = %v, want nil (global server)", got.OrgID)
		}
		if got.TeamID != nil {
			t.Errorf("TeamID = %v, want nil (global server)", got.TeamID)
		}
	})

	t.Run("returns ErrNotFound when no matching server exists", func(t *testing.T) {
		t.Parallel()
		d := openMigratedDB(t)

		_, err := d.GetMCPServerByAliasScoped(context.Background(), "unknown", "org-z", "team-z", "")
		if !errors.Is(err, ErrNotFound) {
			t.Errorf("GetMCPServerByAliasScoped() error = %v, want ErrNotFound", err)
		}
	})

	t.Run("empty orgID and teamID still returns global server", func(t *testing.T) {
		t.Parallel()
		d := openMigratedDB(t)

		mustCreateMCPServer(t, d, defaultMCPParams("global-only"))

		got, err := d.GetMCPServerByAliasScoped(context.Background(), "global-only", "", "", "")
		if err != nil {
			t.Fatalf("GetMCPServerByAliasScoped() error = %v", err)
		}
		if got.OrgID != nil || got.TeamID != nil {
			t.Errorf("expected global server, got OrgID=%v TeamID=%v", got.OrgID, got.TeamID)
		}
	})
}

// ---- ListMCPServers ---------------------------------------------------------

func TestListMCPServers_OrderedByAlias(t *testing.T) {
	t.Parallel()

	d := openMigratedDB(t)

	// Insert in reverse alphabetical order to verify ORDER BY alias ASC.
	for _, alias := range []string{"zebra", "alpha", "mango"} {
		mustCreateMCPServer(t, d, defaultMCPParams(alias))
	}

	servers, err := d.ListMCPServers(context.Background())
	if err != nil {
		t.Fatalf("ListMCPServers() error = %v", err)
	}
	if len(servers) != 3 {
		t.Fatalf("ListMCPServers() count = %d, want 3", len(servers))
	}

	want := []string{"alpha", "mango", "zebra"}
	for i, s := range servers {
		if s.Alias != want[i] {
			t.Errorf("servers[%d].Alias = %q, want %q", i, s.Alias, want[i])
		}
	}
}

func TestListMCPServers_GlobalOnly(t *testing.T) {
	t.Parallel()

	d := openMigratedDB(t)
	org := mustCreateOrgForMCP(t, d, "listglobal")

	// Insert one global and one org-scoped server.
	mustCreateMCPServer(t, d, defaultMCPParams("global-vis"))
	mustCreateMCPServer(t, d, orgScopedMCPParams("org-vis", org.ID))

	servers, err := d.ListMCPServers(context.Background())
	if err != nil {
		t.Fatalf("ListMCPServers() error = %v", err)
	}

	for _, s := range servers {
		if s.OrgID != nil || s.TeamID != nil {
			t.Errorf("ListMCPServers() returned non-global server %q (org=%v, team=%v)",
				s.Alias, s.OrgID, s.TeamID)
		}
	}
}

func TestListMCPServers_ExcludesInactive(t *testing.T) {
	t.Parallel()

	d := openMigratedDB(t)

	// Create one active and one that we will deactivate by directly updating
	// the is_active flag (the DB layer's UpdateMCPServer does not expose is_active,
	// so we use raw SQL to simulate a deactivated record).
	mustCreateMCPServer(t, d, defaultMCPParams("list-active"))
	inactive := mustCreateMCPServer(t, d, defaultMCPParams("list-inactive"))

	_, err := d.SQL().ExecContext(context.Background(),
		"UPDATE mcp_servers SET is_active = 0 WHERE id = ?", inactive.ID)
	if err != nil {
		t.Fatalf("deactivate server: %v", err)
	}

	servers, err := d.ListMCPServers(context.Background())
	if err != nil {
		t.Fatalf("ListMCPServers() error = %v", err)
	}

	for _, s := range servers {
		if s.ID == inactive.ID {
			t.Errorf("ListMCPServers() returned inactive server %q, want it excluded", s.Alias)
		}
	}

	found := false
	for _, s := range servers {
		if s.Alias == "list-active" {
			found = true
		}
	}
	if !found {
		t.Error("ListMCPServers() did not return the active server")
	}
}

func TestListMCPServers_ExcludesSoftDeleted(t *testing.T) {
	t.Parallel()

	d := openMigratedDB(t)

	active := mustCreateMCPServer(t, d, defaultMCPParams("list-nodelete"))
	deleted := mustCreateMCPServer(t, d, defaultMCPParams("list-willdelete"))

	if err := d.DeleteMCPServer(context.Background(), deleted.ID); err != nil {
		t.Fatalf("DeleteMCPServer: %v", err)
	}

	servers, err := d.ListMCPServers(context.Background())
	if err != nil {
		t.Fatalf("ListMCPServers() error = %v", err)
	}

	for _, s := range servers {
		if s.ID == deleted.ID {
			t.Errorf("ListMCPServers() returned soft-deleted server %q", s.Alias)
		}
	}
	_ = active
}

// ---- ListMCPServersByOrg ----------------------------------------------------

func TestListMCPServersByOrg(t *testing.T) {
	t.Parallel()

	d := openMigratedDB(t)
	org1 := mustCreateOrgForMCP(t, d, "listorg1")
	org2 := mustCreateOrgForMCP(t, d, "listorg2")
	team1 := mustCreateTeamForMCP(t, d, org1.ID, "lo1")

	// Global servers visible to everyone.
	mustCreateMCPServer(t, d, defaultMCPParams("global-a"))
	mustCreateMCPServer(t, d, defaultMCPParams("global-b"))

	// Org-scoped for org1.
	mustCreateMCPServer(t, d, orgScopedMCPParams("org1-server", org1.ID))

	// Org-scoped for org2 — must not appear in org1 results.
	mustCreateMCPServer(t, d, orgScopedMCPParams("org2-server", org2.ID))

	// Team-scoped for org1 — must not appear (ListMCPServersByOrg excludes team-scoped).
	mustCreateMCPServer(t, d, teamScopedMCPParams("team-server", org1.ID, team1.ID))

	servers, err := d.ListMCPServersByOrg(context.Background(), org1.ID, "")
	if err != nil {
		t.Fatalf("ListMCPServersByOrg() error = %v", err)
	}

	aliases := make(map[string]bool, len(servers))
	for _, s := range servers {
		aliases[s.Alias] = true
	}

	for _, want := range []string{"global-a", "global-b", "org1-server"} {
		if !aliases[want] {
			t.Errorf("ListMCPServersByOrg() missing %q", want)
		}
	}
	for _, unwanted := range []string{"org2-server", "team-server"} {
		if aliases[unwanted] {
			t.Errorf("ListMCPServersByOrg() unexpectedly contains %q", unwanted)
		}
	}
}

// ---- ListMCPServersByTeam ---------------------------------------------------

func TestListMCPServersByTeam(t *testing.T) {
	t.Parallel()

	d := openMigratedDB(t)
	org1 := mustCreateOrgForMCP(t, d, "listteam1")
	org2 := mustCreateOrgForMCP(t, d, "listteam2")
	teamA := mustCreateTeamForMCP(t, d, org1.ID, "lt-a")
	teamB := mustCreateTeamForMCP(t, d, org1.ID, "lt-b")

	// Global servers.
	mustCreateMCPServer(t, d, defaultMCPParams("global-t"))

	// Org-scoped for org1.
	mustCreateMCPServer(t, d, orgScopedMCPParams("org1-t", org1.ID))

	// Org-scoped for org2 — must not appear.
	mustCreateMCPServer(t, d, orgScopedMCPParams("org2-t", org2.ID))

	// Team-scoped for (org1, teamA).
	mustCreateMCPServer(t, d, teamScopedMCPParams("team-a-server", org1.ID, teamA.ID))

	// Team-scoped for (org1, teamB) — must not appear.
	mustCreateMCPServer(t, d, teamScopedMCPParams("team-b-server", org1.ID, teamB.ID))

	servers, err := d.ListMCPServersByTeam(context.Background(), teamA.ID, org1.ID, "")
	if err != nil {
		t.Fatalf("ListMCPServersByTeam() error = %v", err)
	}

	aliases := make(map[string]bool, len(servers))
	for _, s := range servers {
		aliases[s.Alias] = true
	}

	for _, want := range []string{"global-t", "org1-t", "team-a-server"} {
		if !aliases[want] {
			t.Errorf("ListMCPServersByTeam() missing %q", want)
		}
	}
	for _, unwanted := range []string{"org2-t", "team-b-server"} {
		if aliases[unwanted] {
			t.Errorf("ListMCPServersByTeam() unexpectedly contains %q", unwanted)
		}
	}
}

// ---- UpdateMCPServer --------------------------------------------------------

func TestUpdateMCPServer(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		params    UpdateMCPServerParams
		wantErr   error
		checkFunc func(t *testing.T, original, got *MCPServer)
	}{
		{
			name: "partial update changes only supplied fields",
			params: UpdateMCPServerParams{
				Name: ptr("Updated Name"),
				URL:  ptr("https://new.example.com/mcp"),
			},
			wantErr: nil,
			checkFunc: func(t *testing.T, original, got *MCPServer) {
				t.Helper()
				if got.Name != "Updated Name" {
					t.Errorf("Name = %q, want %q", got.Name, "Updated Name")
				}
				if got.URL != "https://new.example.com/mcp" {
					t.Errorf("URL = %q, want %q", got.URL, "https://new.example.com/mcp")
				}
				// Alias must be unchanged.
				if got.Alias != original.Alias {
					t.Errorf("Alias = %q, want original %q", got.Alias, original.Alias)
				}
			},
		},
		{
			name:   "empty params returns server unchanged",
			params: UpdateMCPServerParams{
				// All nil — no-op update.
			},
			wantErr: nil,
			checkFunc: func(t *testing.T, original, got *MCPServer) {
				t.Helper()
				if got.Name != original.Name {
					t.Errorf("Name = %q, want original %q", got.Name, original.Name)
				}
				if got.URL != original.URL {
					t.Errorf("URL = %q, want original %q", got.URL, original.URL)
				}
			},
		},
		{
			name: "update auth token sets auth_token_enc",
			params: UpdateMCPServerParams{
				AuthTokenEnc: ptr("new-encrypted-token"),
			},
			wantErr: nil,
			checkFunc: func(t *testing.T, _ *MCPServer, got *MCPServer) {
				t.Helper()
				if got.AuthTokenEnc == nil || *got.AuthTokenEnc != "new-encrypted-token" {
					t.Errorf("AuthTokenEnc = %v, want %q", got.AuthTokenEnc, "new-encrypted-token")
				}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			d := openMigratedDB(t)
			original := mustCreateMCPServer(t, d, defaultMCPParams("update-test-"+tc.name))

			got, err := d.UpdateMCPServer(context.Background(), original.ID, tc.params)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("UpdateMCPServer() error = %v, wantErr %v", err, tc.wantErr)
			}
			if tc.wantErr == nil && tc.checkFunc != nil {
				tc.checkFunc(t, original, got)
			}
		})
	}
}

func TestUpdateMCPServer_NotFound(t *testing.T) {
	t.Parallel()

	d := openMigratedDB(t)

	_, err := d.UpdateMCPServer(context.Background(), "00000000-0000-0000-0000-000000000000",
		UpdateMCPServerParams{Name: ptr("ghost")})
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("UpdateMCPServer() error = %v, want ErrNotFound", err)
	}
}

func TestUpdateMCPServer_DuplicateAlias(t *testing.T) {
	t.Parallel()

	d := openMigratedDB(t)
	mustCreateMCPServer(t, d, defaultMCPParams("alias-taken"))
	second := mustCreateMCPServer(t, d, defaultMCPParams("alias-free"))

	_, err := d.UpdateMCPServer(context.Background(), second.ID,
		UpdateMCPServerParams{Alias: ptr("alias-taken")})
	if !errors.Is(err, ErrConflict) {
		t.Errorf("UpdateMCPServer() error = %v, want ErrConflict", err)
	}
}

// ---- DeleteMCPServer --------------------------------------------------------

func TestDeleteMCPServer(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		setup   func(t *testing.T, d *DB) string // returns id to delete
		wantErr error
	}{
		{
			name: "existing server is soft-deleted and deleted_at is set",
			setup: func(t *testing.T, d *DB) string {
				t.Helper()
				s := mustCreateMCPServer(t, d, defaultMCPParams("delete-ok"))
				return s.ID
			},
			wantErr: nil,
		},
		{
			name: "non-existent id returns ErrNotFound",
			setup: func(_ *testing.T, _ *DB) string {
				return "00000000-0000-0000-0000-000000000001"
			},
			wantErr: ErrNotFound,
		},
		{
			name: "already-deleted server returns ErrNotFound",
			setup: func(t *testing.T, d *DB) string {
				t.Helper()
				s := mustCreateMCPServer(t, d, defaultMCPParams("delete-twice"))
				if err := d.DeleteMCPServer(context.Background(), s.ID); err != nil {
					t.Fatalf("first DeleteMCPServer: %v", err)
				}
				return s.ID
			},
			wantErr: ErrNotFound,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			d := openMigratedDB(t)
			id := tc.setup(t, d)

			err := d.DeleteMCPServer(context.Background(), id)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("DeleteMCPServer() error = %v, wantErr %v", err, tc.wantErr)
			}

			if tc.wantErr == nil {
				// Verify soft-delete: GetMCPServer must return ErrNotFound.
				_, getErr := d.GetMCPServer(context.Background(), id)
				if !errors.Is(getErr, ErrNotFound) {
					t.Errorf("GetMCPServer() after delete error = %v, want ErrNotFound", getErr)
				}

				// Verify deleted_at is actually set in the underlying row.
				var deletedAt *string
				row := d.SQL().QueryRowContext(context.Background(),
					"SELECT deleted_at FROM mcp_servers WHERE id = ?", id)
				if scanErr := row.Scan(&deletedAt); scanErr != nil {
					t.Fatalf("scan deleted_at: %v", scanErr)
				}
				if deletedAt == nil {
					t.Error("deleted_at is NULL after delete, want non-NULL")
				}
			}
		})
	}
}

// ---- SyncYAMLMCPServers -----------------------------------------------------

// testSyncEncKey is a 32-byte AES-256 key used in SyncYAMLMCPServers tests.
var testSyncEncKey = []byte("12345678901234567890123456789012")

// mustParseCryptoKey parses a raw key string via crypto.ParseKey, failing on error.
func mustParseCryptoKey(t *testing.T, raw string) []byte {
	t.Helper()
	key, err := crypto.ParseKey(raw)
	if err != nil {
		t.Fatalf("crypto.ParseKey(%q): %v", raw, err)
	}
	return key
}

func TestSyncYAMLMCPServers_CreatesNew(t *testing.T) {
	t.Parallel()

	d := openMigratedDB(t)

	servers := []config.MCPServerConfig{
		{Name: "GitHub MCP", Alias: "github", URL: "https://mcp.github.com", AuthType: "none"},
	}

	if err := d.SyncYAMLMCPServers(context.Background(), servers, testSyncEncKey); err != nil {
		t.Fatalf("SyncYAMLMCPServers() error = %v, want nil", err)
	}

	got, err := d.GetMCPServerByAlias(context.Background(), "github")
	if err != nil {
		t.Fatalf("GetMCPServerByAlias() error = %v", err)
	}
	if got.Source != "yaml" {
		t.Errorf("Source = %q, want %q", got.Source, "yaml")
	}
	if got.Name != "GitHub MCP" {
		t.Errorf("Name = %q, want %q", got.Name, "GitHub MCP")
	}
	if got.URL != "https://mcp.github.com" {
		t.Errorf("URL = %q, want %q", got.URL, "https://mcp.github.com")
	}
}

func TestSyncYAMLMCPServers_UpdatesExisting(t *testing.T) {
	t.Parallel()

	d := openMigratedDB(t)

	// First sync — creates the record.
	initial := []config.MCPServerConfig{
		{Name: "Tool A", Alias: "tool-a", URL: "https://old.example.com", AuthType: "none"},
	}
	if err := d.SyncYAMLMCPServers(context.Background(), initial, testSyncEncKey); err != nil {
		t.Fatalf("first SyncYAMLMCPServers() error = %v", err)
	}

	// Second sync — same alias, different URL and name.
	updated := []config.MCPServerConfig{
		{Name: "Tool A v2", Alias: "tool-a", URL: "https://new.example.com", AuthType: "none"},
	}
	if err := d.SyncYAMLMCPServers(context.Background(), updated, testSyncEncKey); err != nil {
		t.Fatalf("second SyncYAMLMCPServers() error = %v", err)
	}

	got, err := d.GetMCPServerByAlias(context.Background(), "tool-a")
	if err != nil {
		t.Fatalf("GetMCPServerByAlias() error = %v", err)
	}
	if got.URL != "https://new.example.com" {
		t.Errorf("URL = %q, want %q", got.URL, "https://new.example.com")
	}
	if got.Name != "Tool A v2" {
		t.Errorf("Name = %q, want %q", got.Name, "Tool A v2")
	}
}

func TestSyncYAMLMCPServers_SkipsAPICreated(t *testing.T) {
	t.Parallel()

	d := openMigratedDB(t)

	// Create a server directly via the DB with source="api".
	mustCreateMCPServer(t, d, CreateMCPServerParams{
		Name:     "API Server",
		Alias:    "api-server",
		URL:      "https://api-created.example.com",
		AuthType: "none",
		Source:   "api",
	})

	// Attempt to overwrite it via YAML sync.
	servers := []config.MCPServerConfig{
		{Name: "YAML Override Attempt", Alias: "api-server", URL: "https://yaml-override.example.com", AuthType: "none"},
	}
	if err := d.SyncYAMLMCPServers(context.Background(), servers, testSyncEncKey); err != nil {
		t.Fatalf("SyncYAMLMCPServers() error = %v", err)
	}

	// Verify the API-created record was NOT overwritten.
	got, err := d.GetMCPServerByAlias(context.Background(), "api-server")
	if err != nil {
		t.Fatalf("GetMCPServerByAlias() error = %v", err)
	}
	if got.URL != "https://api-created.example.com" {
		t.Errorf("URL = %q, want original %q (API-created must not be overwritten)", got.URL, "https://api-created.example.com")
	}
	if got.Source != "api" {
		t.Errorf("Source = %q, want %q", got.Source, "api")
	}
}

func TestSyncYAMLMCPServers_EncryptsToken(t *testing.T) {
	t.Parallel()

	d := openMigratedDB(t)

	// Use a 32-byte key parsed by the real crypto package. The literal below is
	// exactly 32 ASCII characters so ParseKey will SHA-256 derive it.
	key := mustParseCryptoKey(t, "test-enc-key-exactly-32-bytes!!!")

	servers := []config.MCPServerConfig{
		{Name: "Secure MCP", Alias: "secure-mcp", URL: "https://secure.example.com", AuthType: "bearer", AuthToken: "super-secret"},
	}
	if err := d.SyncYAMLMCPServers(context.Background(), servers, key); err != nil {
		t.Fatalf("SyncYAMLMCPServers() error = %v", err)
	}

	got, err := d.GetMCPServerByAlias(context.Background(), "secure-mcp")
	if err != nil {
		t.Fatalf("GetMCPServerByAlias() error = %v", err)
	}
	if got.AuthTokenEnc == nil {
		t.Fatal("AuthTokenEnc = nil, want non-nil (token must be encrypted)")
	}
	// The encrypted value must differ from the plaintext.
	if *got.AuthTokenEnc == "super-secret" {
		t.Error("AuthTokenEnc stores the plaintext, want the ciphertext")
	}
}

func TestSyncYAMLMCPServers_Idempotent(t *testing.T) {
	t.Parallel()

	d := openMigratedDB(t)

	servers := []config.MCPServerConfig{
		{Name: "Stable MCP", Alias: "stable", URL: "https://stable.example.com", AuthType: "none"},
	}

	// Sync twice with identical config.
	for i := range 2 {
		if err := d.SyncYAMLMCPServers(context.Background(), servers, testSyncEncKey); err != nil {
			t.Fatalf("SyncYAMLMCPServers() call %d error = %v", i+1, err)
		}
	}

	// Only one record must exist.
	all, err := d.ListMCPServers(context.Background())
	if err != nil {
		t.Fatalf("ListMCPServers() error = %v", err)
	}
	count := 0
	for _, s := range all {
		if s.Alias == "stable" {
			count++
		}
	}
	if count != 1 {
		t.Errorf("found %d servers with alias %q after two syncs, want 1", count, "stable")
	}
}

func TestSyncYAMLMCPServers_Empty(t *testing.T) {
	t.Parallel()

	d := openMigratedDB(t)

	if err := d.SyncYAMLMCPServers(context.Background(), nil, testSyncEncKey); err != nil {
		t.Errorf("SyncYAMLMCPServers(nil) error = %v, want nil", err)
	}
	if err := d.SyncYAMLMCPServers(context.Background(), []config.MCPServerConfig{}, testSyncEncKey); err != nil {
		t.Errorf("SyncYAMLMCPServers([]) error = %v, want nil", err)
	}
}

// ---- SyncYAMLMCPServers — protocol_version ----------------------------------

// TestSyncYAMLMCPServers_SetsProtocolVersion verifies that a pin present in
// the YAML config is persisted verbatim on the created row's create path,
// not silently dropped — this is the field the whole "protocol_version is
// unreachable" gap was about for YAML-sourced servers specifically.
func TestSyncYAMLMCPServers_SetsProtocolVersion(t *testing.T) {
	t.Parallel()

	d := openMigratedDB(t)

	servers := []config.MCPServerConfig{
		{Name: "Pinned MCP", Alias: "pinned-mcp", URL: "https://pinned.example.com", AuthType: "none", ProtocolVersion: "2025-11-25"},
	}
	if err := d.SyncYAMLMCPServers(context.Background(), servers, testSyncEncKey); err != nil {
		t.Fatalf("SyncYAMLMCPServers() error = %v, want nil", err)
	}

	got, err := d.GetMCPServerByAlias(context.Background(), "pinned-mcp")
	if err != nil {
		t.Fatalf("GetMCPServerByAlias() error = %v", err)
	}
	if got.ProtocolVersion != "2025-11-25" {
		t.Errorf("ProtocolVersion = %q, want %q", got.ProtocolVersion, "2025-11-25")
	}
}

// TestSyncYAMLMCPServers_EmptyProtocolVersionNormalizesToAuto verifies the
// create path's default: an omitted protocol_version in YAML must resolve to
// the stored value "auto" — the sentinel HTTPTransport treats as "probe the
// upstream" — not to an empty string that downstream code would have to
// special-case separately from an explicit "auto".
func TestSyncYAMLMCPServers_EmptyProtocolVersionNormalizesToAuto(t *testing.T) {
	t.Parallel()

	d := openMigratedDB(t)

	servers := []config.MCPServerConfig{
		{Name: "Default Proto MCP", Alias: "default-proto-mcp", URL: "https://default-proto.example.com", AuthType: "none"},
	}
	if err := d.SyncYAMLMCPServers(context.Background(), servers, testSyncEncKey); err != nil {
		t.Fatalf("SyncYAMLMCPServers() error = %v, want nil", err)
	}

	got, err := d.GetMCPServerByAlias(context.Background(), "default-proto-mcp")
	if err != nil {
		t.Fatalf("GetMCPServerByAlias() error = %v", err)
	}
	if got.ProtocolVersion != "auto" {
		t.Errorf("ProtocolVersion = %q, want %q", got.ProtocolVersion, "auto")
	}
}

// TestSyncYAMLMCPServers_UpdatesProtocolVersion verifies the update path (a
// second sync against an existing source="yaml" row): changing only the pin
// in YAML must be reflected in the DB on re-sync, exercising the separate
// UpdateMCPServerParams.ProtocolVersion assignment in the update branch of
// SyncYAMLMCPServers, distinct from the create-path coverage above.
func TestSyncYAMLMCPServers_UpdatesProtocolVersion(t *testing.T) {
	t.Parallel()

	d := openMigratedDB(t)

	initial := []config.MCPServerConfig{
		{Name: "Repin MCP", Alias: "repin-mcp", URL: "https://repin.example.com", AuthType: "none", ProtocolVersion: "auto"},
	}
	if err := d.SyncYAMLMCPServers(context.Background(), initial, testSyncEncKey); err != nil {
		t.Fatalf("first SyncYAMLMCPServers() error = %v", err)
	}

	updated := []config.MCPServerConfig{
		{Name: "Repin MCP", Alias: "repin-mcp", URL: "https://repin.example.com", AuthType: "none", ProtocolVersion: "2025-06-18"},
	}
	if err := d.SyncYAMLMCPServers(context.Background(), updated, testSyncEncKey); err != nil {
		t.Fatalf("second SyncYAMLMCPServers() error = %v", err)
	}

	got, err := d.GetMCPServerByAlias(context.Background(), "repin-mcp")
	if err != nil {
		t.Fatalf("GetMCPServerByAlias() error = %v", err)
	}
	if got.ProtocolVersion != "2025-06-18" {
		t.Errorf("ProtocolVersion = %q, want %q", got.ProtocolVersion, "2025-06-18")
	}
}

// TestSyncYAMLMCPServers_RemovingPinOnUpdateResetsToAuto verifies that
// removing a protocol_version pin from YAML (going back to the empty value)
// and re-syncing actually clears the pin back to "auto" on the update path,
// rather than leaving the previous pin silently in effect forever because
// SyncYAMLMCPServers treated an empty incoming value as "leave unchanged".
func TestSyncYAMLMCPServers_RemovingPinOnUpdateResetsToAuto(t *testing.T) {
	t.Parallel()

	d := openMigratedDB(t)

	initial := []config.MCPServerConfig{
		{Name: "Unpin MCP", Alias: "unpin-mcp", URL: "https://unpin.example.com", AuthType: "none", ProtocolVersion: "2025-11-25"},
	}
	if err := d.SyncYAMLMCPServers(context.Background(), initial, testSyncEncKey); err != nil {
		t.Fatalf("first SyncYAMLMCPServers() error = %v", err)
	}

	updated := []config.MCPServerConfig{
		{Name: "Unpin MCP", Alias: "unpin-mcp", URL: "https://unpin.example.com", AuthType: "none", ProtocolVersion: ""},
	}
	if err := d.SyncYAMLMCPServers(context.Background(), updated, testSyncEncKey); err != nil {
		t.Fatalf("second SyncYAMLMCPServers() error = %v", err)
	}

	got, err := d.GetMCPServerByAlias(context.Background(), "unpin-mcp")
	if err != nil {
		t.Fatalf("GetMCPServerByAlias() error = %v", err)
	}
	if got.ProtocolVersion != "auto" {
		t.Errorf("ProtocolVersion = %q, want %q (removing the pin from YAML must clear it, not leave the previous pin in effect)", got.ProtocolVersion, "auto")
	}
}

// ---- CreateMCPServer / UpdateMCPServer — protocol_version validation -------
//
// These are the DB-layer regression tests for the validation promise
// migration 0019_mcp_protocol_version.up.sql documents but never itself
// enforced: "Validation of the allowed set lives in Go instead." Before this
// fix, that Go-side validation existed only in internal/api/admin and
// internal/config — a direct DB caller bypassing both, or a future bug in
// either validator, could still persist a protocol_version value nothing
// else in VoidLLM knows how to interpret.

// TestCreateMCPServer_RejectsInvalidProtocolVersion verifies that an
// unrecognized protocol_version value is rejected outright — a Go error, not
// a silent normalization to "auto" the way the empty string is handled.
func TestCreateMCPServer_RejectsInvalidProtocolVersion(t *testing.T) {
	t.Parallel()

	d := openMigratedDB(t)

	params := defaultMCPParams("invalid-protocol-create")
	params.ProtocolVersion = "not-a-real-mcp-revision"

	_, err := d.CreateMCPServer(context.Background(), params)
	if !errors.Is(err, ErrInvalidProtocolVersion) {
		t.Fatalf("CreateMCPServer() error = %v, want ErrInvalidProtocolVersion", err)
	}

	if _, getErr := d.GetMCPServerByAlias(context.Background(), "invalid-protocol-create"); !errors.Is(getErr, ErrNotFound) {
		t.Errorf("GetMCPServerByAlias() error = %v, want ErrNotFound (the rejected row must never have been inserted)", getErr)
	}
}

// TestCreateMCPServer_AcceptsValidProtocolVersions verifies every value the
// validator must accept: the empty string, "auto", and every entry in
// mcp.SupportedVersions() — a table so a future revision added to
// mcp.SupportedVersions() is automatically covered here too.
func TestCreateMCPServer_AcceptsValidProtocolVersions(t *testing.T) {
	t.Parallel()

	d := openMigratedDB(t)

	valid := []string{"", "auto"}
	for _, v := range mcp.SupportedVersions() {
		valid = append(valid, string(v))
	}

	for i, v := range valid {
		alias := fmt.Sprintf("valid-protocol-%d", i)
		params := defaultMCPParams(alias)
		params.ProtocolVersion = v
		if _, err := d.CreateMCPServer(context.Background(), params); err != nil {
			t.Errorf("CreateMCPServer(protocol_version=%q) error = %v, want nil", v, err)
		}
	}
}

// TestUpdateMCPServer_RejectsInvalidProtocolVersion verifies the same
// rejection on the update path, and that the row's previously valid value is
// left untouched by the rejected update.
func TestUpdateMCPServer_RejectsInvalidProtocolVersion(t *testing.T) {
	t.Parallel()

	d := openMigratedDB(t)

	created := mustCreateMCPServer(t, d, defaultMCPParams("invalid-protocol-update"))

	bogus := "not-a-real-mcp-revision"
	_, err := d.UpdateMCPServer(context.Background(), created.ID, UpdateMCPServerParams{ProtocolVersion: &bogus})
	if !errors.Is(err, ErrInvalidProtocolVersion) {
		t.Fatalf("UpdateMCPServer() error = %v, want ErrInvalidProtocolVersion", err)
	}

	got, getErr := d.GetMCPServer(context.Background(), created.ID)
	if getErr != nil {
		t.Fatalf("GetMCPServer() error = %v", getErr)
	}
	if got.ProtocolVersion != "auto" {
		t.Errorf("ProtocolVersion = %q, want %q (the rejected update must not have changed it)", got.ProtocolVersion, "auto")
	}
}

// ---- EnsureBuiltinMCPServer -------------------------------------------------

// TestEnsureBuiltinMCPServer_CreatesNew verifies that the first call creates a
// global server with source="builtin" and alias="voidllm".
func TestEnsureBuiltinMCPServer_CreatesNew(t *testing.T) {
	t.Parallel()

	d := openMigratedDB(t)

	got, err := d.EnsureBuiltinMCPServer(context.Background())
	if err != nil {
		t.Fatalf("EnsureBuiltinMCPServer() error = %v, want nil", err)
	}
	if got == nil {
		t.Fatal("EnsureBuiltinMCPServer() = nil, want non-nil server")
	}
	if got.Alias != "voidllm" {
		t.Errorf("Alias = %q, want %q", got.Alias, "voidllm")
	}
	if got.Source != "builtin" {
		t.Errorf("Source = %q, want %q", got.Source, "builtin")
	}
	if got.Name != "VoidLLM" {
		t.Errorf("Name = %q, want %q", got.Name, "VoidLLM")
	}
	if !got.IsActive {
		t.Error("IsActive = false, want true")
	}
	if got.OrgID != nil {
		t.Errorf("OrgID = %v, want nil (global server)", got.OrgID)
	}
	if got.TeamID != nil {
		t.Errorf("TeamID = %v, want nil (global server)", got.TeamID)
	}
	if got.ID == "" {
		t.Error("ID is empty, want non-empty UUID")
	}
}

// TestEnsureBuiltinMCPServer_Idempotent verifies that calling
// EnsureBuiltinMCPServer twice returns the same record.
func TestEnsureBuiltinMCPServer_Idempotent(t *testing.T) {
	t.Parallel()

	d := openMigratedDB(t)

	first, err := d.EnsureBuiltinMCPServer(context.Background())
	if err != nil {
		t.Fatalf("EnsureBuiltinMCPServer() first call error = %v", err)
	}

	second, err := d.EnsureBuiltinMCPServer(context.Background())
	if err != nil {
		t.Fatalf("EnsureBuiltinMCPServer() second call error = %v", err)
	}

	if first.ID != second.ID {
		t.Errorf("second call returned different ID: first=%q second=%q", first.ID, second.ID)
	}
	if second.Source != "builtin" {
		t.Errorf("second call Source = %q, want %q", second.Source, "builtin")
	}
}

// TestEnsureBuiltinMCPServer_ReactivatesInactive verifies that when the builtin
// server has been deactivated, EnsureBuiltinMCPServer reactivates it.
func TestEnsureBuiltinMCPServer_ReactivatesInactive(t *testing.T) {
	t.Parallel()

	d := openMigratedDB(t)

	// Create the builtin server.
	created, err := d.EnsureBuiltinMCPServer(context.Background())
	if err != nil {
		t.Fatalf("EnsureBuiltinMCPServer() create error = %v", err)
	}

	// Deactivate it.
	falseVal := false
	if _, err := d.UpdateMCPServer(context.Background(), created.ID, UpdateMCPServerParams{IsActive: &falseVal}); err != nil {
		t.Fatalf("UpdateMCPServer(deactivate) error = %v", err)
	}

	// Calling again should reactivate it.
	reactivated, err := d.EnsureBuiltinMCPServer(context.Background())
	if err != nil {
		t.Fatalf("EnsureBuiltinMCPServer() reactivate error = %v", err)
	}
	if !reactivated.IsActive {
		t.Error("IsActive = false after EnsureBuiltinMCPServer reactivation, want true")
	}
	if reactivated.ID != created.ID {
		t.Errorf("reactivated ID = %q, want original ID %q", reactivated.ID, created.ID)
	}
}

// TestEnsureBuiltinMCPServer_DoesNotOverrideAPI verifies that when a server
// with alias "voidllm" already exists with source="api", EnsureBuiltinMCPServer
// returns it unchanged and does not overwrite its source.
func TestEnsureBuiltinMCPServer_DoesNotOverrideAPI(t *testing.T) {
	t.Parallel()

	d := openMigratedDB(t)

	// Create an API-sourced server with the same alias first.
	apiServer, err := d.CreateMCPServer(context.Background(), CreateMCPServerParams{
		Name:     "Custom VoidLLM",
		Alias:    "voidllm",
		URL:      "https://custom.example.com/mcp",
		AuthType: "none",
		Source:   "api",
	})
	if err != nil {
		t.Fatalf("CreateMCPServer(api) error = %v", err)
	}

	// EnsureBuiltinMCPServer must find the existing row and return it as-is.
	got, err := d.EnsureBuiltinMCPServer(context.Background())
	if err != nil {
		t.Fatalf("EnsureBuiltinMCPServer() error = %v", err)
	}
	if got.ID != apiServer.ID {
		t.Errorf("returned ID = %q, want original API server ID %q", got.ID, apiServer.ID)
	}
	if got.Source != "api" {
		t.Errorf("Source = %q, want %q (must not overwrite API server)", got.Source, "api")
	}
	if got.URL != "https://custom.example.com/mcp" {
		t.Errorf("URL = %q, want original URL to be preserved", got.URL)
	}
}
