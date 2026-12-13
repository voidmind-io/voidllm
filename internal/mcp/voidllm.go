package mcp

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/voidmind-io/voidllm/internal/jsonx"
)

// mcpContextKey is a package-private type for context value keys, preventing
// collisions with other packages that use context.WithValue.
type mcpContextKey int

const (
	// keyInfoContextKey is the context key for the authenticated caller's identity,
	// stored as a KeyIdentity value by the MCP transport handler.
	keyInfoContextKey mcpContextKey = iota
	// pinnedServerContextKey carries the database ID of the MCP server a
	// Code Mode execution selected at discovery time.
	pinnedServerContextKey
)

// WithPinnedServerID returns a context that pins an MCP tool call to the
// server with the given database ID. The call dispatcher resolves the alias as
// usual and fails the call when the resolved server is not this one, so an
// execution never reaches a different server than the one it listed.
func WithPinnedServerID(ctx context.Context, serverID string) context.Context {
	return context.WithValue(ctx, pinnedServerContextKey, serverID)
}

// PinnedServerIDFromCtx returns the server ID set by WithPinnedServerID, or
// false when the context carries none.
func PinnedServerIDFromCtx(ctx context.Context) (string, bool) {
	id, ok := ctx.Value(pinnedServerContextKey).(string)
	return id, ok && id != ""
}

// codeModeDescription is the static, non-dynamic portion of the execute_code
// tool description. It contains the STRONG PREFERENCE, WORKFLOW, RULES,
// PATTERNS, and NOTE sections. The toolsListHook in internal/app/code_mode.go
// appends "## Available Tools" followed by live TypeScript type definitions.
// Having a single source prevents the static and dynamic descriptions from
// drifting apart.
const codeModeDescription = "Execute JavaScript that chains multiple MCP tool calls in a single turn. " +
	"Use this instead of calling tools individually - pass output from one tool as input to the next.\n\n" +
	"STRONG PREFERENCE: Whenever a task needs more than one downstream MCP tool call, use execute_code. " +
	"Sequential calls on your own side cost one LLM round-trip each; chained calls inside execute_code cost one round-trip total. " +
	"Two or more downstream MCP calls for the same task = use execute_code. One downstream call = call it directly. " +
	"(search_tools and list_servers are Code Mode control tools and do not count toward this rule.) " +
	"If the next call depends on the previous result, chain it here. If N calls are independent, Promise.allSettled them here.\n\n" +
	"WORKFLOW: Always call search_tools() first, then execute_code.\n\n" +
	"Step 1 - search_tools(\"your goal\") returns TypeScript signatures like:\n" +
	"  tools.sqlite.read_query(args: { query: string }): Promise<Array<{ id: number; name: string }>>\n" +
	"  tools.sqlite.write_query(args: { query: string }): Promise<string>\n\n" +
	"Step 2 - execute_code uses those signatures:\n" +
	"```js\n" +
	"await tools.sqlite.write_query({ query: \"INSERT INTO users (name) VALUES ('Alice')\" });\n" +
	"const rows = await tools.sqlite.read_query({ query: \"SELECT * FROM users\" });\n" +
	"return rows; // direct value, no wrapper\n" +
	"```\n\n" +
	"RULES:\n" +
	"- All calls return Promises (use await)\n" +
	"- Results are unwrapped values (objects, arrays, strings) - not MCP protocol wrappers; a tool's structuredContent is used when present, otherwise its text content\n" +
	"- Use tools.serverAlias.toolName(args) syntax\n" +
	"- Tools whose names collide with JS members (then, toJSON, toString, valueOf, constructor, ...) are not reachable by property access; use tools.call(alias, toolName, args)\n" +
	"- Use console.log() for debugging\n" +
	"- Top-level await and return are supported: return { key: value }. A script that returns nothing yields null. A trailing expression is ignored once the script has a top-level return. An Error that is returned, resolved from a Promise or nested in the result becomes {name, message}. Map, Set and typed arrays are not JSON: convert them first. A Promise that never settles ends the run with an error. A returned string is a string, except one holding a JSON object or array, which is returned as that object or array\n" +
	"- A failed tool call (a JSON-RPC error, or a result flagged isError) rejects with a real Error: use try/catch and e.message. Error texts are cut at 1 KiB. A failed run returns {error, logs, tool_calls}, so you can see which calls already ran before you retry\n" +
	"- Error locations are code_mode.js:LINE and count from the first line of your script (in a script with a top-level return the engine may report the start of the script instead of the exact line)\n\n" +
	"PATTERNS:\n" +
	"- Parallel fan-out (N calls, one turn):\n" +
	"  ```js\n" +
	"  const results = await Promise.allSettled(items.map(i => tools.x.do(i)));\n" +
	"  const failed = results.flatMap((r, idx) => r.status === \"rejected\" ? [{ i: idx, err: String(r.reason) }] : []);\n" +
	"  ```\n" +
	"- Continue on partial failure (sequential):\n" +
	"  ```js\n" +
	"  for (const i of items) { try { await tools.x.do(i); } catch (e) { console.log(\"skip\", i, e); } }\n" +
	"  ```\n" +
	"- Unhandled rejection aborts the run. The response still returns error + logs + tool_calls up to the failure, so you can retry next turn.\n\n" +
	"NOTE: Return types shown as Promise<any> mean the tool has not been called yet. " +
	"After the first call, the return type is inferred automatically and will show the actual structure on the next search_tools(). " +
	"When you see Promise<any>, use console.log() on the result to inspect its shape."

// CodeModeDescription returns the static part of the execute_code tool
// description (STRONG PREFERENCE, WORKFLOW, RULES, PATTERNS, NOTE). The
// dynamic toolsListHook in internal/app/code_mode.go appends
// "## Available Tools" followed by live TypeScript type definitions.
func CodeModeDescription() string {
	return codeModeDescription
}

// KeyIdentity holds the caller identity extracted from the authenticated request.
// It is stored in the context by the MCP transport handler and read by tool
// handlers via VoidLLMDeps.GetKeyInfo.
type KeyIdentity struct {
	// OrgID is the organization the caller belongs to.
	OrgID string
	// TeamID is the team this key is scoped to. Empty if not team-scoped.
	TeamID string
	// KeyID is the unique identifier of the API key used to authenticate.
	KeyID string
	// UserID is the user associated with the key, if any.
	UserID string
	// Role is the RBAC role of the caller.
	Role string
	// KeyHash is the HMAC-SHA256 hash the auth key cache is keyed by for this
	// caller — auth.KeyInfo.Hash, verbatim, at the moment this identity was
	// captured (see internal/api/admin/mcp_handler.go's handleMCPRequest,
	// which populates it from auth.KeyInfoFromCtx). It exists solely so a
	// long-lived subscriptions/listen Subscriber (internal/mcp/subscriptions.go)
	// can later re-run the identical cache lookup to revalidate that the same
	// key is still present, unexpired, and unchanged — see KeyValidator's own
	// doc. Empty for a request with no authenticated identity attached.
	KeyHash string
}

// WithKeyIdentity returns a new context carrying the given KeyIdentity.
// Call this in the MCP transport handler before invoking Server.Handle.
func WithKeyIdentity(ctx context.Context, id KeyIdentity) context.Context {
	return context.WithValue(ctx, keyInfoContextKey, id)
}

// keyIdentityFromCtx retrieves the KeyIdentity stored in ctx by WithKeyIdentity.
// Returns a zero-value KeyIdentity if none was set.
func keyIdentityFromCtx(ctx context.Context) KeyIdentity {
	if v, ok := ctx.Value(keyInfoContextKey).(KeyIdentity); ok {
		return v
	}
	return KeyIdentity{}
}

// KeyIdentityFromCtx retrieves the KeyIdentity stored in ctx by WithKeyIdentity.
// Returns a zero-value KeyIdentity if none was set. This exported variant allows
// dependency closures wired in other packages to read caller identity from the
// context without importing fiber or auth packages.
func KeyIdentityFromCtx(ctx context.Context) KeyIdentity {
	return keyIdentityFromCtx(ctx)
}

// KeyIdentityPresent reports whether ctx carries a KeyIdentity set by
// WithKeyIdentity. Unlike KeyIdentityFromCtx, this distinguishes "no identity
// was ever set" from "an identity with zero-value fields was set", which
// callers use to fail closed when the transport did not authenticate the
// caller before dispatching the request.
func KeyIdentityPresent(ctx context.Context) bool {
	_, ok := ctx.Value(keyInfoContextKey).(KeyIdentity)
	return ok
}

// VoidLLMDeps holds the injectable dependencies for the built-in VoidLLM MCP
// tools. Each field is a function so the mcp package has no compile-time
// dependency on VoidLLM internal packages. All fields must be non-nil when
// RegisterVoidLLMTools is called.
type VoidLLMDeps struct {
	// ListModels returns metadata for all registered models as JSON-serializable
	// maps. The maps must not include sensitive fields such as API keys or
	// base URLs. It is called for system_admin and org_admin callers.
	ListModels func(ctx context.Context) ([]map[string]any, error)

	// ListAvailableModels returns models accessible to the caller (name, type,
	// pattern flag and, for pattern entries, example ids). It is called for
	// member and team_admin callers so that strategy, deployment details, and
	// provider information are not exposed.
	ListAvailableModels func(ctx context.Context) ([]map[string]any, error)

	// GetAllHealth returns health state for all probe targets. Each map must
	// contain at least a "name" key (string) and a "status" key (string).
	GetAllHealth func() []map[string]any

	// GetHealth returns health state for a single model or deployment key.
	// key is the canonical model name for single-deployment models, or
	// "modelName/deploymentName" for a specific deployment.
	GetHealth func(key string) (map[string]any, bool)

	// GetUsage returns usage statistics aggregated according to the supplied
	// filter parameters. from and to are optional RFC 3339 timestamps.
	// groupBy is an optional aggregation dimension (e.g. "model", "key").
	// orgID and keyID scope the query to the caller's context.
	GetUsage func(ctx context.Context, from, to, groupBy, orgID, keyID string) (any, error)

	// ListKeys returns API keys visible to the caller, scoped by org and role.
	// Each map must not include the key hash or plaintext.
	ListKeys func(ctx context.Context, orgID, role string) ([]map[string]any, error)

	// CreateKey creates a temporary API key on behalf of the caller and returns
	// a map that includes the plaintext key under the "key" field. expiresIn of
	// zero means no expiry.
	CreateKey func(ctx context.Context, orgID, userID, name string, expiresIn time.Duration) (map[string]any, error)

	// ListDeployments returns the deployment records for the given model ID.
	// Sensitive fields such as API keys must be omitted from the returned maps.
	ListDeployments func(ctx context.Context, modelID string) ([]map[string]any, error)

	// ExecuteCode runs JavaScript in the Code Mode sandbox with MCP tools
	// injected as async functions. code is the JS source, serverAliases
	// optionally restricts which servers' tools are available (nil = all
	// accessible). Returns nil when Code Mode is disabled.
	ExecuteCode func(ctx context.Context, code string, serverAliases []string) (*ExecuteResult, error)

	// ListAccessibleMCPServers returns MCP servers the caller can access.
	// When codeModeOnly is true, only servers with code_mode_enabled are
	// returned. Returns nil when Code Mode is disabled.
	ListAccessibleMCPServers func(ctx context.Context, codeModeOnly bool) ([]map[string]any, error)

	// SearchMCPTools searches tool schemas across accessible servers by
	// keyword and returns a rendered TypeScript text block. query is matched
	// case-insensitively against tool names and descriptions. serverAliases
	// optionally restricts the search scope (nil = all accessible). Returns
	// an empty string when Code Mode is disabled.
	SearchMCPTools func(ctx context.Context, query string, serverAliases []string) (string, error)
}

// RegisterVoidLLMTools registers the VoidLLM management tools on the given MCP
// server. The tools cover model listing, health inspection, usage statistics,
// key management, and deployment inspection.
//
// Dependencies are injected via deps so the mcp package remains decoupled from
// VoidLLM internals. All function fields in deps must be non-nil.
//
// Caller identity is read from the request context via WithKeyIdentity; the
// MCP transport handler is responsible for populating the context before
// invoking Server.Handle.
//
// Returns a non-nil, errors.Join-aggregated error if ANY tool's schema
// violates the x-mcp-header constraints RegisterTool now enforces at
// registration time (MCP 2026-07-28 §4.3; see that method's own doc,
// docs/mcp-v2.md review round Fund 6). None of the tools below declares an
// x-mcp-header annotation today, so this is unreachable in practice — but a
// non-nil return here is a VoidLLM programming error, not attacker input, and
// callers are expected to treat it as fatal to process startup (see
// internal/app's own wiring) rather than start serving with a tool silently
// unregistered or, worse, registered without the header/body validation its
// schema was supposed to require.
func RegisterVoidLLMTools(s *Server, deps VoidLLMDeps) error {
	var errs error

	errs = errors.Join(errs, s.RegisterTool(Tool{
		Name:        "list_models",
		Description: "List all registered models with their metadata and current health status.",
		InputSchema: ObjectSchema(nil),
	}, makeListModels(deps)))

	errs = errors.Join(errs, s.RegisterTool(Tool{
		Name:        "get_model_health",
		Description: "Get the current health state for a specific model or deployment. Use \"modelName/deploymentName\" to target a specific deployment within a multi-deployment model.",
		InputSchema: ObjectSchema(map[string]SchemaProp{
			"model": {
				Type:        "string",
				Description: "Canonical model name, or \"modelName/deploymentName\" for a specific deployment.",
			},
		}, "model"),
	}, makeGetModelHealth(deps)))

	errs = errors.Join(errs, s.RegisterTool(Tool{
		Name:        "get_usage",
		Description: "Get usage statistics for the caller's organization. Results can be filtered by time range and grouped by a dimension.",
		InputSchema: ObjectSchema(map[string]SchemaProp{
			"from": {
				Type:        "string",
				Description: "Start of the time range as an RFC 3339 timestamp. Defaults to the start of the current day.",
			},
			"to": {
				Type:        "string",
				Description: "End of the time range as an RFC 3339 timestamp. Defaults to now.",
			},
			"group_by": {
				Type:        "string",
				Description: "Aggregation dimension, e.g. \"model\" or \"key\".",
			},
		}),
	}, makeGetUsage(deps)))

	errs = errors.Join(errs, s.RegisterTool(Tool{
		Name:        "list_keys",
		Description: "List API keys visible to the caller. Org admins and above see all keys in the org; members see only their own keys.",
		InputSchema: ObjectSchema(nil),
	}, makeListKeys(deps)))

	errs = errors.Join(errs, s.RegisterTool(Tool{
		Name:        "create_key",
		Description: "Create a temporary API key in the caller's organization. The plaintext key is returned once and cannot be retrieved again.",
		InputSchema: ObjectSchema(map[string]SchemaProp{
			"name": {
				Type:        "string",
				Description: "Human-readable label for the key.",
			},
			"expires_in": {
				Type:        "string",
				Description: "Go duration until expiry, e.g. \"24h\" or \"168h\". Omit for no expiry.",
			},
		}, "name"),
	}, makeCreateKey(deps)))

	errs = errors.Join(errs, s.RegisterTool(Tool{
		Name:        "list_deployments",
		Description: "List the backend deployments configured for a model. Requires system_admin role.",
		InputSchema: ObjectSchema(map[string]SchemaProp{
			"model_id": {
				Type:        "string",
				Description: "UUID of the model whose deployments should be listed.",
			},
		}, "model_id"),
	}, makeListDeployments(deps)))

	return errs
}

// RegisterCodeModeTools registers the Code Mode tools (list_servers,
// search_tools, execute_code) on the given MCP server. These tools are
// only registered when deps.ExecuteCode is non-nil (Code Mode enabled); it
// returns nil in that case, having registered nothing. Otherwise it returns
// a non-nil, errors.Join-aggregated error under the same circumstances, and
// with the same "treat as fatal to startup" expectation, as
// RegisterVoidLLMTools — see that function's own doc.
func RegisterCodeModeTools(s *Server, deps VoidLLMDeps) error {
	if deps.ExecuteCode == nil {
		return nil
	}

	var errs error

	errs = errors.Join(errs, s.RegisterTool(Tool{
		Name:        "list_servers",
		Description: "List MCP servers available for Code Mode execution. Shows server names, aliases, and tool counts. For tool signatures and parameter shapes, use search_tools instead.",
		InputSchema: ObjectSchema(nil),
	}, makeListServers(deps)))

	errs = errors.Join(errs, s.RegisterTool(Tool{
		Name:        "search_tools",
		Description: "Discover tool signatures before using execute_code. Always call this first to learn parameter names, types, and return values. Returns matching tools with full TypeScript definitions including inferred return types from previous calls. Search by keyword across tool names and descriptions, or by server name via the optional \"server\" parameter. If no results are returned, no MCP servers are accessible to this caller yet — ask an admin to register or grant access. After search_tools() returns signatures, use execute_code to call them — especially if the task needs more than one tool call. Calling tools individually after searching wastes round-trips; chain them inside execute_code instead.",
		InputSchema: ObjectSchema(map[string]SchemaProp{
			"query": {
				Type:        "string",
				Description: "Search keyword to match against tool names and descriptions.",
			},
			"server": {
				Type:        "string",
				Description: "Optional server alias to restrict search scope.",
			},
		}, "query"),
	}, makeSearchTools(deps)))

	// execute_code — registered with the static codeModeDescription, but at
	// runtime the app-package toolsListHook rewrites this description on every
	// tools/list call, appending the live "## Available Tools" TypeScript block
	// via mcp.CodeModeDescription() + generated defs. Edits to codeModeDescription
	// flow through automatically because the hook calls CodeModeDescription().
	errs = errors.Join(errs, s.RegisterTool(Tool{
		Name:        "execute_code",
		Description: codeModeDescription,
		InputSchema: ObjectSchema(map[string]SchemaProp{
			"code": {
				Type:        "string",
				Description: "JavaScript code to execute. MCP tools are available as async functions under tools.serverAlias.toolName(args).",
			},
			"servers": {
				Type:        "array",
				Description: "Optional list of server aliases to include. Omit for all accessible servers.",
			},
		}, "code"),
	}, makeExecuteCode(deps)))

	return errs
}

// makeListModels returns the handler for the list_models tool. Callers with
// the system_admin or org_admin role receive full model metadata (name,
// provider, type, aliases, max_context_tokens, strategy, deployment_count)
// merged with live health data. All other callers (team_admin, member) receive
// only name and type for the models accessible to them.
func makeListModels(deps VoidLLMDeps) ToolHandler {
	return func(ctx context.Context, _ jsonx.RawMessage) (*ToolResult, error) {
		id := keyIdentityFromCtx(ctx)
		if id.Role == "system_admin" || id.Role == "org_admin" {
			models, err := deps.ListModels(ctx)
			if err != nil {
				return nil, fmt.Errorf("list models: %w", err)
			}

			healthSlice := deps.GetAllHealth()
			healthByName := make(map[string]map[string]any, len(healthSlice))
			for _, h := range healthSlice {
				if name, ok := h["name"].(string); ok {
					healthByName[name] = h
				}
			}
			for i, m := range models {
				name, _ := m["name"].(string)
				if h, ok := healthByName[name]; ok {
					models[i]["health"] = h["status"]
					models[i]["latency_ms"] = h["latency_ms"]
				}
			}

			out, _ := jsonx.MarshalIndent(models, "", "  ")
			return TextResult(string(out)), nil
		}

		// team_admin and member: return only name + type for accessible models.
		models, err := deps.ListAvailableModels(ctx)
		if err != nil {
			return nil, fmt.Errorf("list available models: %w", err)
		}
		out, _ := jsonx.MarshalIndent(models, "", "  ")
		return TextResult(string(out)), nil
	}
}

// makeGetModelHealth returns the handler for the get_model_health tool.
func makeGetModelHealth(deps VoidLLMDeps) ToolHandler {
	return func(_ context.Context, args jsonx.RawMessage) (*ToolResult, error) {
		var input struct {
			Model string `json:"model"`
		}
		if err := jsonx.Unmarshal(args, &input); err != nil || input.Model == "" {
			return ErrorResult("model parameter is required"), nil
		}

		h, ok := deps.GetHealth(input.Model)
		if !ok {
			return ErrorResult(fmt.Sprintf("no health data for model %q", input.Model)), nil
		}

		out, _ := jsonx.MarshalIndent(h, "", "  ")
		return TextResult(string(out)), nil
	}
}

// makeGetUsage returns the handler for the get_usage tool. All parameters are
// optional; the caller's org and key IDs are appended automatically from the
// request context so results are always scoped to the caller's organization.
func makeGetUsage(deps VoidLLMDeps) ToolHandler {
	return func(ctx context.Context, args jsonx.RawMessage) (*ToolResult, error) {
		var input struct {
			From    string `json:"from"`
			To      string `json:"to"`
			GroupBy string `json:"group_by"`
		}
		// All fields are optional; ignore unmarshal error for empty/null args.
		_ = jsonx.Unmarshal(args, &input)

		id := keyIdentityFromCtx(ctx)
		data, err := deps.GetUsage(ctx, input.From, input.To, input.GroupBy, id.OrgID, id.KeyID)
		if err != nil {
			return nil, fmt.Errorf("get usage: %w", err)
		}

		out, _ := jsonx.MarshalIndent(data, "", "  ")
		return TextResult(string(out)), nil
	}
}

// makeListKeys returns the handler for the list_keys tool.
func makeListKeys(deps VoidLLMDeps) ToolHandler {
	return func(ctx context.Context, _ jsonx.RawMessage) (*ToolResult, error) {
		id := keyIdentityFromCtx(ctx)
		keys, err := deps.ListKeys(ctx, id.OrgID, id.Role)
		if err != nil {
			return nil, fmt.Errorf("list keys: %w", err)
		}

		out, _ := jsonx.MarshalIndent(keys, "", "  ")
		return TextResult(string(out)), nil
	}
}

// makeCreateKey returns the handler for the create_key tool.
func makeCreateKey(deps VoidLLMDeps) ToolHandler {
	return func(ctx context.Context, args jsonx.RawMessage) (*ToolResult, error) {
		var input struct {
			Name      string `json:"name"`
			ExpiresIn string `json:"expires_in"`
		}
		if err := jsonx.Unmarshal(args, &input); err != nil || input.Name == "" {
			return ErrorResult("name parameter is required"), nil
		}

		var expiry time.Duration
		if input.ExpiresIn != "" {
			d, err := time.ParseDuration(input.ExpiresIn)
			if err != nil {
				return ErrorResult(fmt.Sprintf("invalid expires_in %q: %v", input.ExpiresIn, err)), nil
			}
			expiry = d
		}

		id := keyIdentityFromCtx(ctx)
		if id.UserID == "" || id.OrgID == "" {
			return ErrorResult("keys can only be created by user keys"), nil
		}
		result, err := deps.CreateKey(ctx, id.OrgID, id.UserID, input.Name, expiry)
		if err != nil {
			return nil, fmt.Errorf("create key: %w", err)
		}

		out, _ := jsonx.MarshalIndent(result, "", "  ")
		return TextResult(string(out)), nil
	}
}

// makeListDeployments returns the handler for the list_deployments tool.
// Access is restricted to callers with the system_admin role.
func makeListDeployments(deps VoidLLMDeps) ToolHandler {
	return func(ctx context.Context, args jsonx.RawMessage) (*ToolResult, error) {
		id := keyIdentityFromCtx(ctx)
		if id.Role != "system_admin" {
			return ErrorResult("system_admin role required"), nil
		}

		var input struct {
			ModelID string `json:"model_id"`
		}
		if err := jsonx.Unmarshal(args, &input); err != nil || input.ModelID == "" {
			return ErrorResult("model_id parameter is required"), nil
		}

		deployments, err := deps.ListDeployments(ctx, input.ModelID)
		if err != nil {
			return nil, fmt.Errorf("list deployments: %w", err)
		}

		out, _ := jsonx.MarshalIndent(deployments, "", "  ")
		return TextResult(string(out)), nil
	}
}

// makeListServers returns the handler for the list_servers tool. It returns
// only servers with Code Mode enabled, as seen by the authenticated caller.
func makeListServers(deps VoidLLMDeps) ToolHandler {
	return func(ctx context.Context, _ jsonx.RawMessage) (*ToolResult, error) {
		servers, err := deps.ListAccessibleMCPServers(ctx, true)
		if err != nil {
			return nil, fmt.Errorf("list accessible mcp servers: %w", err)
		}

		out, _ := jsonx.MarshalIndent(servers, "", "  ")
		return TextResult(string(out)), nil
	}
}

// makeSearchTools returns the handler for the search_tools tool. It searches
// tool schemas across accessible MCP servers by a caller-supplied keyword.
func makeSearchTools(deps VoidLLMDeps) ToolHandler {
	return func(ctx context.Context, args jsonx.RawMessage) (*ToolResult, error) {
		var input struct {
			Query  string `json:"query"`
			Server string `json:"server"`
		}
		if err := jsonx.Unmarshal(args, &input); err != nil || input.Query == "" {
			return ErrorResult("query parameter is required"), nil
		}

		var serverAliases []string
		if input.Server != "" {
			serverAliases = []string{input.Server}
		}

		rendered, err := deps.SearchMCPTools(ctx, input.Query, serverAliases)
		if err != nil {
			return nil, fmt.Errorf("search mcp tools: %w", err)
		}
		return TextResult(rendered), nil
	}
}

// makeExecuteCode returns the handler for the execute_code tool. It runs
// caller-supplied JavaScript in the Code Mode WASM sandbox with the requested
// MCP servers' tools injected as async functions.
// maxCodeSize is the maximum allowed length of JavaScript code submitted to
// execute_code. This prevents resource exhaustion during string concatenation
// and WASM compilation before the sandbox memory limit takes effect.
const maxCodeSize = 256 * 1024 // 256 KB

func makeExecuteCode(deps VoidLLMDeps) ToolHandler {
	return func(ctx context.Context, args jsonx.RawMessage) (*ToolResult, error) {
		var input struct {
			Code    string   `json:"code"`
			Servers []string `json:"servers"`
		}
		if err := jsonx.Unmarshal(args, &input); err != nil || input.Code == "" {
			return ErrorResult("code parameter is required"), nil
		}
		if len(input.Code) > maxCodeSize {
			return ErrorResult("code exceeds maximum size (256 KB)"), nil
		}

		result, err := deps.ExecuteCode(ctx, input.Code, input.Servers)
		if err != nil {
			return nil, fmt.Errorf("execute code: %w", err)
		}

		out, mErr := jsonx.MarshalIndent(result, "", "  ")
		if mErr != nil {
			return ErrorResult("execute code: encode result"), nil
		}
		// A failed run still reports its logs and the tool calls that already
		// ran, so the caller can see what happened before it retries.
		if result.Error != "" {
			return ErrorResult(string(out)), nil
		}
		return TextResult(string(out)), nil
	}
}
