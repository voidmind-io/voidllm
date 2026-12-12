package admin_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/voidmind-io/voidllm/internal/api/admin"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/mcp"
	"github.com/voidmind-io/voidllm/pkg/crypto"
)

// executeScript runs code through the Code Mode executor with every tool call
// dispatched to handler.CallMCPTool as ki, exactly as execute_code does.
func executeScript(t *testing.T, handler *admin.Handler, ki *auth.KeyInfo, alias, tool, code string) *mcp.ExecuteResult {
	t.Helper()
	pool, err := mcp.NewRuntimePool(1, 32, 5_000_000_000)
	if err != nil {
		t.Fatalf("NewRuntimePool: %v", err)
	}
	t.Cleanup(pool.Close)
	res, err := mcp.NewExecutor(pool).Execute(context.Background(), mcp.ExecuteParams{
		Code:        code,
		ServerTools: map[string][]mcp.Tool{alias: {{Name: tool}}},
		CallTool: func(ctx context.Context, a, tn string, args json.RawMessage) (json.RawMessage, error) {
			return handler.CallMCPTool(ctx, ki, a, tn, args, true, "")
		},
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	return res
}

// TestCodeMode_SharedBearerServerModernDialect_ScriptSeesUnwrappedValue runs a
// script with a top-level return against a shared bearer-auth server that
// speaks the 2026-07-28 dialect and checks it receives the typed result, not
// the JSON-RPC envelope.
func TestCodeMode_SharedBearerServerModernDialect_ScriptSeesUnwrappedValue(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer shared-secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = fmt.Fprint(w, `{"jsonrpc":"2.0","id":1,"result":{"resultType":"complete","content":[{"type":"text","text":"{\"items\":[1,2]}"}],"structuredContent":{"items":[1,2,3]},"_meta":{}}}`)
	}))
	t.Cleanup(upstream.Close)

	handler, database := newCallMCPToolHandler(t, "file:TestCodeMode_SharedBearerModern?mode=memory&cache=private", nil)
	ctx := context.Background()
	s, err := database.CreateMCPServer(ctx, db.CreateMCPServerParams{
		Name: "Shared", Alias: "shared", URL: upstream.URL, AuthType: "none", ProtocolVersion: "2026-07-28",
	})
	if err != nil {
		t.Fatalf("CreateMCPServer: %v", err)
	}
	enc, err := crypto.EncryptString("shared-secret", testEncryptionKey, admin.MCPServerAAD(s.ID))
	if err != nil {
		t.Fatalf("EncryptString: %v", err)
	}
	authType := "bearer"
	if _, err := database.UpdateMCPServer(ctx, s.ID, db.UpdateMCPServerParams{AuthType: &authType, AuthTokenEnc: &enc}); err != nil {
		t.Fatalf("UpdateMCPServer: %v", err)
	}
	org := mustCreateTestOrg(t, database, "codemode-shared")
	if err := database.SetOrgMCPAccess(ctx, org.ID, []string{s.ID}); err != nil {
		t.Fatalf("SetOrgMCPAccess: %v", err)
	}

	res := executeScript(t, handler, newTestKeyInfo(org.ID, ""), "shared", "list_items",
		"const r = await tools.shared.list_items({})\nreturn { keys: Object.keys(r), count: r.items.length }")
	if res.Error != "" {
		t.Fatalf("script error: %s", res.Error)
	}
	if got, want := string(res.Result), `{"keys":["items"],"count":3}`; got != want {
		t.Errorf("Result = %s, want %s", got, want)
	}
}

// TestCodeMode_OAuthUserServerModernDialect_ScriptSeesUnwrappedValue is the
// same check for a per-user OAuth server, where the call runs with the
// caller's own token.
func TestCodeMode_OAuthUserServerModernDialect_ScriptSeesUnwrappedValue(t *testing.T) {
	t.Parallel()

	f := newOAuthFixture(t, "TestCodeMode_OAuthUserModern")
	f.world.structured = true
	srv := f.addServer(t, "family", nil)
	f.signIn(t, f.ownerKey, srv.ID, "owner-account")

	ki := userKeyInfo(f.owner.ID, auth.RoleMember, f.org1.ID)
	res := executeScript(t, f.handler, ki, "family", "t",
		"const r = await tools.family.t({})\nreturn { keys: Object.keys(r), who: r.who }")
	if res.Error != "" {
		t.Fatalf("script error: %s", res.Error)
	}
	if got, want := string(res.Result), `{"keys":["who"],"who":"owner-account"}`; got != want {
		t.Errorf("Result = %s, want %s", got, want)
	}
}
