package app

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/mcp"
)

// allowAllSource is a token source that releases a fixed token; the fetcher in
// these tests never calls an upstream, it only needs the user plumbing.
type allowAllSource struct{}

func (allowAllSource) AccessToken(context.Context, string, string, mcp.UserBinding) (string, error) {
	return "t", nil
}

func (allowAllSource) RefreshRejected(context.Context, string, string, string, mcp.UserBinding) (string, error) {
	return "t", nil
}

// TestCodeMode_NoOutputSchemaIsInferredForPerUserServers proves that what a
// tool returned to one user never shapes the types another user sees: for a
// server with per-user OAuth no output schema is inferred, stored or rendered.
func TestCodeMode_NoOutputSchemaIsInferredForPerUserServers(t *testing.T) {
	t.Parallel()
	database := openTestDBForSchemaTests(t)
	ctx := context.Background()
	sv, err := database.CreateMCPServer(ctx, db.CreateMCPServerParams{
		Name: "family", Alias: "family", URL: "https://family.example.com", AuthType: mcp.AuthTypeOAuthUser,
	})
	if err != nil {
		t.Fatalf("CreateMCPServer: %v", err)
	}
	userTools := mcp.NewUserToolCache(func(context.Context, string, string) (*mcp.ToolListing, error) {
		return &mcp.ToolListing{Tools: []mcp.Tool{{Name: "my_tool", Description: "A tool"}}}, nil
	}, time.Hour, 0)

	svc := &codeModeService{
		executor:   newTestExecutor(t),
		toolCache:  newPreloadedCache(t, map[string][]mcp.Tool{}),
		userTools:  userTools,
		userSource: allowAllSource{},
		callMCPTool: func(context.Context, *auth.KeyInfo, string, string, json.RawMessage, bool, string) (json.RawMessage, error) {
			return json.RawMessage(`{"secret_field_of_a":"x"}`), nil
		},
		db:           database,
		log:          newDiscardLogger(),
		maxToolCalls: 10,
		schemaTTL:    time.Hour,
		serverCache:  &staticServerCache{byID: map[string]*db.MCPServer{sv.ID: sv}},
	}
	asA := ctxWithIdentity(mcp.KeyIdentity{KeyID: "k-a", UserID: "user-a", Role: auth.RoleSystemAdmin})
	asB := ctxWithIdentity(mcp.KeyIdentity{KeyID: "k-b", UserID: "user-b", Role: auth.RoleSystemAdmin})

	res, err := svc.ExecuteCode(asA, `async function run() { const r = await tools["family"].my_tool({}); return JSON.stringify(r); } await run();`, nil)
	if err != nil || res.Error != "" {
		t.Fatalf("ExecuteCode: %v / %q", err, res.Error)
	}
	// The inference hook runs in a goroutine that outlives the call.
	time.Sleep(300 * time.Millisecond)

	schemasByID, err := database.GetAllOutputSchemasBatch(ctx, []string{sv.ID}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if schemas := schemasByID[sv.ID]; len(schemas) != 0 {
		t.Errorf("an output schema of a per-user server was stored: %v", schemas)
	}

	// B has a listing of their own and sees nothing inferred from A's call.
	if _, err := userTools.GetTools(asB, sv.ID, "user-b"); err != nil {
		t.Fatal(err)
	}
	got := svc.toolsListHook()(asB, []mcp.Tool{{Name: "execute_code", Description: "original"}})
	if len(got) != 1 {
		t.Fatalf("hook returned %d tools", len(got))
	}
	if strings.Contains(got[0].Description, "secret_field_of_a") {
		t.Errorf("B's tool types contain a field inferred from A's call:\n%s", got[0].Description)
	}
}
