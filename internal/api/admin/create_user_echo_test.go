package admin_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/voidmind-io/voidllm/internal/auth"
)

func TestCreateUser_OrgEchoMatrix(t *testing.T) {
	t.Parallel()
	app, database, keyCache := setupTestApp(t, "file:create_user_echo_matrix?mode=memory&cache=private")
	org := mustCreateOrg(t, database, "Acme", "acme-echo-matrix")
	other := mustCreateOrg(t, database, "Other", "other-echo-matrix")
	sysAdmin := addTestKey(t, keyCache, auth.RoleSystemAdmin, "")
	orgAdmin := addTestKey(t, keyCache, auth.RoleOrgAdmin, org.ID)

	tests := []struct {
		name     string
		key      *string
		orgID    string
		role     string
		status   int
		wantRole string
	}{
		{"default role is member", &orgAdmin, org.ID, "", http.StatusCreated, auth.RoleMember},
		{"explicit member", &orgAdmin, org.ID, "member", http.StatusCreated, auth.RoleMember},
		{"team admin is no org role", &orgAdmin, org.ID, "team_admin", http.StatusBadRequest, ""},
		{"system admin grants org admin", &sysAdmin, org.ID, "org_admin", http.StatusCreated, auth.RoleOrgAdmin},
		{"system admin may use any org", &sysAdmin, other.ID, "member", http.StatusCreated, auth.RoleMember},
		{"org admin cannot grant org admin", &orgAdmin, org.ID, "org_admin", http.StatusForbidden, ""},
		{"org admin cannot use another org", &orgAdmin, other.ID, "member", http.StatusForbidden, ""},
		{"missing org", &orgAdmin, "", "member", http.StatusBadRequest, ""},
		{"invalid role", &orgAdmin, org.ID, "owner", http.StatusBadRequest, ""},
	}
	for i, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			body := fmt.Sprintf(`{"email":"echo%d@example.com","display_name":"E","password":"correct-horse","org_id":%q,"role":%q}`, i, tc.orgID, tc.role)
			status, raw := patCall(t, app, "POST", "/api/v1/users", *tc.key, body)
			if status != tc.status {
				t.Fatalf("status = %d, want %d, body %s", status, tc.status, raw)
			}
			if tc.status != http.StatusCreated {
				var errBody map[string]any
				if err := json.Unmarshal([]byte(raw), &errBody); err != nil {
					t.Fatal(err)
				}
				if _, leaked := errBody["org_id"]; leaked {
					t.Errorf("error body echoes org_id: %s", raw)
				}
				return
			}
			var got map[string]any
			if err := json.Unmarshal([]byte(raw), &got); err != nil {
				t.Fatal(err)
			}
			if got["org_id"] != tc.orgID || got["org_role"] != tc.wantRole {
				t.Errorf("org_id/org_role = %v/%v, want %s/%s", got["org_id"], got["org_role"], tc.orgID, tc.wantRole)
			}
			for _, k := range []string{"id", "email", "display_name", "auth_provider", "is_system_admin", "created_at", "updated_at"} {
				if _, ok := got[k]; !ok {
					t.Errorf("user field %q missing from %s", k, raw)
				}
			}
			if _, ok := got["password"]; ok {
				t.Error("password echoed")
			}
			if _, ok := got["password_hash"]; ok {
				t.Error("password_hash echoed")
			}

			// The echo matches the stored membership.
			id, _ := got["id"].(string)
			ms, err := database.ListOrgMemberships(context.Background(), tc.orgID, "", 100)
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, m := range ms {
				if m.UserID == id {
					found = true
					if m.Role != tc.wantRole {
						t.Errorf("stored role = %q, echoed %q", m.Role, tc.wantRole)
					}
				}
			}
			if !found {
				t.Errorf("no membership for user %s in org %s", id, tc.orgID)
			}
		})
	}
}
