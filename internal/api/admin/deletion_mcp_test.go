package admin_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/voidmind-io/voidllm/internal/api/admin"
	"github.com/voidmind-io/voidllm/internal/apierror"
	"github.com/voidmind-io/voidllm/internal/audit"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/mcp"
	"github.com/voidmind-io/voidllm/internal/proxy"
)

// TestDeletion_RemovesMCPServers checks, for each way a server goes away with
// something else, the server cache, the scope notifications, the 404 by id and
// alias and one audit entry per server.
func TestDeletion_RemovesMCPServers(t *testing.T) {
	t.Parallel()

	for _, scenario := range []string{"org", "user", "membership"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			_, database, keyCache := setupTestApp(t, "file:TestDeletionMCP_"+scenario+"?mode=memory&cache=private")
			ctx := context.Background()
			org := mustCreateOrg(t, database, "Del Org", "del-org")
			otherOrg := mustCreateOrg(t, database, "Other Org", "other-org")
			actorOrg := mustCreateOrg(t, database, "Actor Org", "actor-org")
			team := mustCreateTeam(t, database, org.ID, "Del", "del")
			user, err := database.CreateUser(ctx, db.CreateUserParams{Email: "owner@example.com", DisplayName: "Owner"})
			if err != nil {
				t.Fatalf("create user: %v", err)
			}
			membership, err := database.CreateOrgMembership(ctx, db.CreateOrgMembershipParams{OrgID: org.ID, UserID: user.ID, Role: "member"})
			if err != nil {
				t.Fatalf("create membership: %v", err)
			}

			create := func(alias, orgID string, teamID, ownerID *string) db.MCPServer {
				t.Helper()
				s, err := database.CreateMCPServer(ctx, db.CreateMCPServerParams{
					Name: alias, Alias: alias, URL: "https://mcp.example.com/secret-path",
					AuthType: "none", OrgID: &orgID, TeamID: teamID, OwnerUserID: ownerID,
				})
				if err != nil {
					t.Fatalf("create server: %v", err)
				}
				return *s
			}
			personal := create("mine", org.ID, nil, &user.ID)
			orgServer := create("org-wide", org.ID, nil, nil)
			teamServer := create("team-wide", org.ID, &team.ID, nil)
			other := create("elsewhere", otherOrg.ID, nil, nil)

			var path, reason, reasonID string
			removed := []db.MCPServer{personal}
			switch scenario {
			case "org":
				path, reason, reasonID = "/api/v1/orgs/"+org.ID, "removed_with_org", org.ID
				removed = []db.MCPServer{personal, orgServer, teamServer}
			case "user":
				path, reason, reasonID = "/api/v1/users/"+user.ID, "removed_with_user", user.ID
			case "membership":
				path, reason, reasonID = "/api/v1/orgs/"+org.ID+"/members/"+membership.ID, "removed_with_membership", membership.ID
			}

			serverCache := proxy.NewMCPServerCache()
			serverCache.LoadAll([]db.MCPServer{personal, orgServer, teamServer, other})
			var notified []string
			logger := audit.NewLogger(database, config.AuditConfig{BufferSize: 10, FlushInterval: time.Hour},
				slog.New(slog.NewTextHandler(io.Discard, nil)))
			logger.Start()
			app := fiber.New()
			app.Use(apierror.RequestIDMiddleware())
			admin.RegisterRoutes(app, &admin.Handler{
				Resolver:       noLookupResolver{},
				DB:             database,
				HMACSecret:     testHMACSecret,
				KeyCache:       keyCache,
				MCPServerCache: serverCache,
				AuditLogger:    logger,
				License:        license.NewHolder(license.Verify("", true)),
				Log:            slog.New(slog.NewTextHandler(io.Discard, nil)),
				NotifyMCPServerScopeChange: func(before *mcp.NotifiedServerScope, _ string) {
					notified = append(notified, before.ID)
				},
			}, keyCache, testHMACSecret, logger)
			key := addTestKey(t, keyCache, auth.RoleSystemAdmin, actorOrg.ID)

			resp := mcpServerRequest(t, app, http.MethodDelete, path, key, nil)
			_ = resp.Body.Close()
			if resp.StatusCode != fiber.StatusNoContent {
				t.Fatalf("delete status = %d, want 204", resp.StatusCode)
			}

			// The delete reloaded the key cache, which dropped the unstored test key.
			key = addTestKey(t, keyCache, auth.RoleSystemAdmin, actorOrg.ID)

			if left := serverCache.List(); len(left) != 4-len(removed) {
				t.Errorf("server cache holds %d servers, want %d", len(left), 4-len(removed))
			}
			if len(notified) != len(removed) {
				t.Errorf("notified %v, want %d servers", notified, len(removed))
			}
			want := map[string]string{}
			for _, s := range removed {
				want[s.ID] = *s.OrgID
				if _, err := database.GetMCPServerByAliasScoped(ctx, s.Alias, org.ID, team.ID, user.ID); !errors.Is(err, db.ErrNotFound) {
					t.Errorf("%s by alias: err = %v, want ErrNotFound", s.Alias, err)
				}
				get := mcpServerRequest(t, app, http.MethodGet, "/api/v1/mcp-servers/"+s.ID, key, nil)
				_ = get.Body.Close()
				if get.StatusCode != fiber.StatusNotFound {
					t.Errorf("%s by id: status = %d, want 404", s.Alias, get.StatusCode)
				}
			}
			if _, err := database.GetMCPServer(ctx, other.ID); err != nil {
				t.Errorf("server of another org: %v", err)
			}

			logger.Stop()
			for _, e := range auditEntries(t, database) {
				if e.resourceType != "mcp_server" {
					continue
				}
				if e.action != "delete" || e.orgID != want[e.resourceID] || e.actorKeyID == "" || e.requestID == "" ||
					e.description != `{"`+reason+`":"`+reasonID+`"}` {
					t.Errorf("server entry = %+v", e)
				}
				delete(want, e.resourceID)
			}
			if len(want) != 0 {
				t.Errorf("no audit entry for %v", want)
			}
		})
	}
}

// TestOAuthCallback_MembershipRemovedDuringExchange removes the membership
// while the authorization server answers the code exchange.
func TestOAuthCallback_MembershipRemovedDuringExchange(t *testing.T) {
	t.Parallel()
	f := newOAuthFixture(t, "TestOAuthCallback_MembershipRemoved")
	ctx := context.Background()
	srv := f.addServer(t, "leaving", nil)
	memberships, err := f.database.ListOrgMemberships(ctx, f.org1.ID, "", 50)
	if err != nil {
		t.Fatalf("list memberships: %v", err)
	}
	var exchanges atomic.Int32
	f.world.as.Config.Handler = http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			exchanges.Add(1)
			for _, m := range memberships {
				if m.UserID == f.owner.ID {
					if _, _, err := f.database.DeleteOrgMembership(r.Context(), m.ID); err != nil {
						t.Errorf("delete membership: %v", err)
					}
				}
			}
		}
		f.world.serveAS(rw, r)
	})

	authURL, cookies, status := f.connect(t, f.ownerKey, srv.ID)
	if status != fiber.StatusOK {
		t.Fatalf("connect status = %d", status)
	}
	resp := f.callback(t, f.browse(t, authURL, "leaver"), cookies)
	defer func() { _ = resp.Body.Close() }()
	if loc := resp.Header.Get("Location"); !strings.Contains(loc, "code=server_unavailable") {
		t.Errorf("callback location = %q, want code=server_unavailable", loc)
	}
	if _, err := f.database.GetMCPUserToken(ctx, srv.ID, f.owner.ID); !errors.Is(err, db.ErrNotFound) {
		t.Errorf("token of the removed member: err = %v, want ErrNotFound", err)
	}
	if n := exchanges.Load(); n != 1 {
		t.Errorf("token endpoint reached %d times, want 1", n)
	}
	left, err := f.database.ListOrgMemberships(ctx, f.org1.ID, "", 50)
	if err != nil {
		t.Fatalf("list memberships: %v", err)
	}
	for _, m := range left {
		if m.UserID == f.owner.ID {
			t.Error("the membership is still there")
		}
	}
}
