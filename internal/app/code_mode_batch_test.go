package app

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/jsonx"
	"github.com/voidmind-io/voidllm/internal/mcp"
)

// batchCounts holds how many batched DB lookups one surface issued.
type batchCounts struct{ access, blocked, schema int64 }

// codeModeBatchCounts builds n global servers (all granted to the caller's
// org, each with cached tools and a stored output schema) and returns how many
// batched lookups each Code Mode surface issued for them.
func codeModeBatchCounts(t *testing.T, n int) map[string]batchCounts {
	t.Helper()

	const orgID = "org-batch-count"
	servers := make([]db.MCPServer, 0, n)
	cache := make(map[string]*db.MCPServer, n)
	tools := make(map[string][]mcp.Tool, n)
	granted := make(map[string]bool, n)
	schemas := make(map[string]map[string]jsonx.RawMessage, n)
	for i := range n {
		sv := db.MCPServer{
			ID: fmt.Sprintf("sv-batch-%d", i), Alias: fmt.Sprintf("batch-%d", i),
			Name: fmt.Sprintf("Batch %d", i), CodeModeEnabled: true,
		}
		servers = append(servers, sv)
		cache[sv.ID] = &servers[len(servers)-1]
		tools[sv.ID] = []mcp.Tool{{Name: fmt.Sprintf("tool_%d", i), Description: "a tool"}}
		granted[sv.ID] = true
		schemas[sv.ID] = map[string]jsonx.RawMessage{fmt.Sprintf("tool_%d", i): jsonx.RawMessage(`{"type":"object"}`)}
	}

	mock := &mockCodeModeDB{
		servers:                 servers,
		orgServers:              map[string][]db.MCPServer{orgID: servers},
		accessAllowedByOrg:      map[string]map[string]bool{orgID: granted},
		outputSchemasByServerID: schemas,
	}
	svc := &codeModeService{
		executor:  newTestExecutor(t),
		toolCache: newPreloadedCache(t, tools),
		callMCPTool: func(_ context.Context, _ *auth.KeyInfo, _, _ string, _ jsonx.RawMessage, _ bool, _ string) (jsonx.RawMessage, error) {
			return jsonx.RawMessage(`"ok"`), nil
		},
		db:           mock,
		log:          newDiscardLogger(),
		maxToolCalls: 10,
		schemaTTL:    time.Hour,
		serverCache:  &staticServerCache{byID: cache},
	}
	ctx := ctxWithIdentity(mcp.KeyIdentity{OrgID: orgID, KeyID: "key-batch", Role: auth.RoleMember})

	counts := make(map[string]batchCounts)
	measure := func(name string, run func()) {
		before := batchCounts{mock.accessCalls.Load(), mock.blockedCalls.Load(), mock.schemaCalls.Load()}
		run()
		counts[name] = batchCounts{
			mock.accessCalls.Load() - before.access,
			mock.blockedCalls.Load() - before.blocked,
			mock.schemaCalls.Load() - before.schema,
		}
	}

	measure("accessibleServers", func() {
		got, err := svc.accessibleServers(ctx, true)
		if err != nil || len(got) != n {
			t.Fatalf("accessibleServers() = %d servers, %v, want %d", len(got), err, n)
		}
	})
	measure("ListAccessibleMCPServers", func() {
		got, err := svc.ListAccessibleMCPServers(ctx, true)
		if err != nil || len(got) != n {
			t.Fatalf("ListAccessibleMCPServers() = %d servers, %v, want %d", len(got), err, n)
		}
	})
	measure("SearchMCPTools", func() {
		if _, err := svc.SearchMCPTools(ctx, "tool", nil); err != nil {
			t.Fatalf("SearchMCPTools() error = %v", err)
		}
	})
	measure("ExecuteCode", func() {
		res, err := svc.ExecuteCode(ctx, `1 + 1`, nil)
		if err != nil || res.Error != "" {
			t.Fatalf("ExecuteCode() = %v, %v", res, err)
		}
	})
	measure("toolsListHook", func() {
		svc.toolsListHook()(ctx, []mcp.Tool{{Name: "execute_code", Description: "orig"}})
	})
	return counts
}

// TestCodeModeBatchedQueries_ConstantInServerCount proves the number of
// batched DB lookups every Code Mode surface issues does not depend on how
// many servers the caller can see, and that each lookup is a single call.
func TestCodeModeBatchedQueries_ConstantInServerCount(t *testing.T) {
	t.Parallel()

	small := codeModeBatchCounts(t, 2)
	large := codeModeBatchCounts(t, 60)

	for surface, want := range small {
		got := large[surface]
		if got != want {
			t.Errorf("%s: lookups for 60 servers = %+v, for 2 servers = %+v, want identical", surface, got, want)
		}
		if got.access > 1 || got.blocked > 1 || got.schema > 1 {
			t.Errorf("%s: lookups = %+v, want at most one call per kind", surface, got)
		}
	}
	if c := large["toolsListHook"]; c.access != 1 || c.blocked != 1 || c.schema != 1 {
		t.Errorf("toolsListHook lookups = %+v, want exactly one of each", c)
	}
}
