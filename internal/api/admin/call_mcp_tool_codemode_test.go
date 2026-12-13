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

func TestExtractToolCallResult(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		body    string
		want    string
		wantErr string
	}{
		{"Result", `{"jsonrpc":"2.0","id":1,"result":{"content":[]}}`, `{"content":[]}`, ""},
		{"ErrorWithIntegerCode", `{"jsonrpc":"2.0","id":1,"error":{"code":-32602,"message":"bad args"}}`, "", "src returned JSON-RPC error -32602: bad args"},
		{"ErrorNullIsAbsent", `{"jsonrpc":"2.0","id":1,"error":null,"result":{"a":1}}`, `{"a":1}`, ""},
		{"ErrorWithFractionalCode", `{"jsonrpc":"2.0","id":1,"error":{"code":1.5,"message":"x"}}`, "", "src returned a malformed error"},
		{"ErrorWithStringCode", `{"jsonrpc":"2.0","id":1,"error":{"code":"x","message":"x"}}`, "", "src returned a malformed error"},
		{"ErrorNotAnObject", `{"jsonrpc":"2.0","id":1,"error":"boom"}`, "", "src returned a malformed error"},
		{"ResultNull", `{"jsonrpc":"2.0","id":1,"result":null}`, "", "src returned neither a result nor an error"},
		{"NeitherResultNorError", `{"jsonrpc":"2.0","id":1}`, "", "src returned neither a result nor an error"},
		{"EmptyBody", ``, "", "src returned an empty response"},
		{"NotJSON", `<html>`, "", "src returned a response that is not a JSON-RPC message"},
		{"NotAnEnvelope", `{"content":[]}`, "", "src returned a response that is not a JSON-RPC message"},
		{"WrongVersion", `{"jsonrpc":"1.0","id":1,"result":{"a":1}}`, "", "src returned a response that is not a JSON-RPC message"},
		{"MissingVersion", `{"id":1,"result":{"a":1}}`, "", "src returned a response that is not a JSON-RPC message"},
		{"WrongID", `{"jsonrpc":"2.0","id":2,"result":{"a":1}}`, "", "src returned a response to a different request"},
		{"MissingID", `{"jsonrpc":"2.0","result":{"a":1}}`, "", "src returned a response to a different request"},
		{"NumericIDOtherForm", `{"jsonrpc":"2.0","id":1.0,"result":{"a":1}}`, `{"a":1}`, ""},
		{"NumericIDExponentForm", `{"jsonrpc":"2.0","id":1e0,"result":{"a":1}}`, `{"a":1}`, ""},
		{"ErrorWithNullID", `{"jsonrpc":"2.0","id":null,"error":{"code":-32700,"message":"Parse error"}}`, "", "src returned JSON-RPC error -32700: Parse error"},
		{"ErrorWithMissingID", `{"jsonrpc":"2.0","error":{"code":-32600,"message":"Invalid Request"}}`, "", "src returned JSON-RPC error -32600: Invalid Request"},
		{"ErrorWithWrongID", `{"jsonrpc":"2.0","id":7,"error":{"code":-32600,"message":"x"}}`, "", "src returned a response to a different request"},
		{"ResultWithNullID", `{"jsonrpc":"2.0","id":null,"result":{"a":1}}`, "", "src returned a response to a different request"},
		{"StringID", `{"jsonrpc":"2.0","id":"1","result":{"a":1}}`, "", "src returned a response to a different request"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := admin.ExtractToolCallResult([]byte(tt.body), "src")
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("err = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || string(got) != tt.want {
				t.Errorf("got %s, %v, want %s", got, err, tt.want)
			}
		})
	}
}

// TestCodeMode_ToolFailuresReachScriptAndStatus checks, through CallMCPTool and
// a real script, that a JSON-RPC error and an isError result both reject the
// call with their text and are recorded with status "error", while a normal
// result is recorded as "success".
func TestCodeMode_ToolFailuresReachScriptAndStatus(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		body       string
		wantResult string
		wantStatus string
	}{
		{"Success", `{"jsonrpc":"2.0","id":1,"result":{"resultType":"complete","content":[{"type":"text","text":"fine"}]}}`, `"resolved:fine"`, "success"},
		{"JSONRPCError", `{"jsonrpc":"2.0","id":1,"error":{"code":-32602,"message":"no such kid"}}`, `"rejected:upstream server returned JSON-RPC error -32602: no such kid"`, "error"},
		{"IsErrorResult", `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"not allowed"}],"isError":true}}`, `"rejected:not allowed"`, "error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			upstream := upstreamToolCallServer(t, tt.body)
			logger := &mockCodeModeMCPLogger{}
			handler, database := newCallMCPToolHandler(t, "file:TestCodeMode_ToolFailures_"+tt.name+"?mode=memory&cache=private", logger)
			s, err := database.CreateMCPServer(context.Background(), db.CreateMCPServerParams{
				Name: "Failing", Alias: "failing", URL: upstream.URL, AuthType: "none", ProtocolVersion: "2026-07-28",
			})
			if err != nil {
				t.Fatalf("CreateMCPServer: %v", err)
			}
			org := mustCreateTestOrg(t, database, "codemode-fail-"+tt.name)
			if err := database.SetOrgMCPAccess(context.Background(), org.ID, []string{s.ID}); err != nil {
				t.Fatalf("SetOrgMCPAccess: %v", err)
			}

			res := executeScript(t, handler, newTestKeyInfo(org.ID, ""), "failing", "tool",
				"try { return 'resolved:' + await tools.failing.tool({}) } catch (e) { return 'rejected:' + e.message }")
			if res.Error != "" {
				t.Fatalf("script error: %s", res.Error)
			}
			if string(res.Result) != tt.wantResult {
				t.Errorf("Result = %s, want %s", res.Result, tt.wantResult)
			}
			if len(logger.events) != 1 || logger.events[0].Status != tt.wantStatus {
				t.Errorf("logged events = %+v, want one with status %q", logger.events, tt.wantStatus)
			}
		})
	}
}

// TestCodeMode_LegacyDialectServer_ScriptSeesUnwrappedValue runs a script
// against an upstream that speaks the legacy (session based) dialect.
func TestCodeMode_LegacyDialectServer_ScriptSeesUnwrappedValue(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "sess-1")
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2025-03-26","capabilities":{},"serverInfo":{"name":"legacy","version":"1"}}}`, req.ID)
		case "tools/call":
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"content":[{"type":"text","text":"{\"items\":[1,2]}"}]}}`, req.ID)
		default:
			w.WriteHeader(http.StatusAccepted)
		}
	}))
	t.Cleanup(upstream.Close)

	handler, database := newCallMCPToolHandler(t, "file:TestCodeMode_LegacyDialect?mode=memory&cache=private", nil)
	s, err := database.CreateMCPServer(context.Background(), db.CreateMCPServerParams{
		Name: "Legacy", Alias: "legacy", URL: upstream.URL, AuthType: "none", ProtocolVersion: "2025-03-26",
	})
	if err != nil {
		t.Fatalf("CreateMCPServer: %v", err)
	}
	org := mustCreateTestOrg(t, database, "codemode-legacy")
	if err := database.SetOrgMCPAccess(context.Background(), org.ID, []string{s.ID}); err != nil {
		t.Fatalf("SetOrgMCPAccess: %v", err)
	}

	res := executeScript(t, handler, newTestKeyInfo(org.ID, ""), "legacy", "list_items",
		"const r = await tools.legacy.list_items({})\nreturn r.items.length")
	if res.Error != "" {
		t.Fatalf("script error: %s", res.Error)
	}
	if string(res.Result) != "2" {
		t.Errorf("Result = %s, want 2", res.Result)
	}
}

// TestCodeMode_BuiltinServer_ScriptSeesUnwrappedValue runs a script against the
// built-in VoidLLM management server.
func TestCodeMode_BuiltinServer_ScriptSeesUnwrappedValue(t *testing.T) {
	t.Parallel()

	handler, _ := newCallMCPToolHandler(t, "file:TestCodeMode_Builtin?mode=memory&cache=private", nil)
	ki := newTestKeyInfo("org-builtin-script", "key-builtin-script")

	res := executeScript(t, handler, ki, "voidllm", "list_models",
		"const r = await tools.voidllm.list_models({})\nreturn Array.isArray(r) ? r.length : typeof r")
	if res.Error != "" {
		t.Fatalf("script error: %s", res.Error)
	}
	if string(res.Result) != "2" {
		t.Errorf("Result = %s, want 2 models as an array", res.Result)
	}
}
