package db

import (
	"context"
	"strings"
)

// MCPServerManageFilter describes which MCP servers the management view of one
// caller contains. It is used by ListMCPServersForManagement only and never
// decides which servers a caller may use.
type MCPServerManageFilter struct {
	// OrgID is the organization whose org, team and personal servers are
	// listed next to the global ones. When empty only global servers are
	// listed.
	OrgID string
	// UserID is the calling user. It selects the caller's own personal servers
	// (active and inactive) and, without OrgManager, the active servers of the
	// teams the user is a member of (see BoundTeamID). Empty selects neither.
	UserID string
	// OrgManager includes inactive org servers and every team server of the
	// organization, active and inactive.
	OrgManager bool
	// BoundTeamID is the team the calling key is bound to. When set, the
	// active team servers are those of this team only, whatever other teams
	// the user belongs to. It is ignored when OrgManager is set.
	BoundTeamID string
	// AdminTeamIDs lists the teams whose servers are included even when
	// inactive. It is ignored when OrgManager is set.
	AdminTeamIDs []string
	// InactiveGlobal includes inactive global servers.
	InactiveGlobal bool
}

// ListMCPServersForManagement returns the MCP servers selected by f, ordered by
// alias. Deleted servers and servers of deleted organizations or teams are
// never returned, and neither is another user's personal server or a team
// server whose organization is not that of its team.
func (d *DB) ListMCPServersForManagement(ctx context.Context, f MCPServerManageFilter) ([]MCPServer, error) {
	var args []any
	// param registers v and returns its placeholder. Calls must appear in the
	// order of the placeholders in the query because SQLite binds by position.
	param := func(v any) string {
		args = append(args, v)
		return d.dialect.Placeholder(len(args))
	}

	global := "org_id IS NULL AND team_id IS NULL AND owner_user_id IS NULL"
	if !f.InactiveGlobal {
		global += " AND is_active = 1"
	}
	scopes := []string{"(" + global + ")"}

	if f.OrgID != "" {
		org := "org_id = " + param(f.OrgID) + " AND team_id IS NULL AND owner_user_id IS NULL"
		if !f.OrgManager {
			org += " AND is_active = 1"
		}
		scopes = append(scopes, "("+org+")")

		if f.UserID != "" {
			scopes = append(scopes, "(org_id = "+param(f.OrgID)+" AND team_id IS NULL AND owner_user_id = "+param(f.UserID)+")")
		}

		teamScope := func() string {
			return "org_id = " + param(f.OrgID) + " AND owner_user_id IS NULL" +
				" AND team_id IN (SELECT id FROM teams WHERE org_id = " + param(f.OrgID) + ")"
		}
		switch {
		case f.OrgManager:
			scopes = append(scopes, "("+teamScope()+")")
		case f.UserID != "" && f.BoundTeamID != "":
			scopes = append(scopes, "("+teamScope()+" AND is_active = 1 AND team_id = "+param(f.BoundTeamID)+")")
		case f.UserID != "":
			scopes = append(scopes, "("+teamScope()+" AND is_active = 1"+
				" AND team_id IN (SELECT team_id FROM team_memberships WHERE user_id = "+param(f.UserID)+"))")
		}
		if !f.OrgManager && len(f.AdminTeamIDs) > 0 {
			scope := teamScope()
			placeholders := make([]string, len(f.AdminTeamIDs))
			for i, id := range f.AdminTeamIDs {
				placeholders[i] = param(id)
			}
			scopes = append(scopes, "("+scope+" AND team_id IN ("+strings.Join(placeholders, ", ")+"))")
		}
	}

	query := "SELECT " + mcpServerSelectColumns +
		" FROM mcp_servers" +
		" WHERE deleted_at IS NULL" +
		" AND " + mcpServerScopeLive +
		" AND (" + strings.Join(scopes, " OR ") + ")" +
		" ORDER BY alias ASC, id ASC"

	return queryMCPServers(ctx, d.sql, "list mcp servers for management", query, args...)
}
