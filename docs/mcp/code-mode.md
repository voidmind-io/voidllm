---
title: "Code Mode"
description: "WASM-sandboxed JavaScript execution for multi-tool orchestration"
section: mcp
order: 3
---
# Code Mode

Code Mode lets AI agents write JavaScript to orchestrate multiple MCP tool calls in a single execution. Instead of the agent calling tools one at a time (N round-trips), it writes a script that calls all the tools it needs and VoidLLM executes it in a WASM sandbox.

## Enable

Code Mode is **off by default**. Set `settings.mcp.code_mode.enabled: true` in `voidllm.yaml` and restart VoidLLM to turn it on. While it is off, the MCP page in the UI shows that state, the per-server Code Mode toggles are disabled, and the tool cache (including "Refresh tools" for external servers) is unavailable. The built-in VoidLLM server can still be tested and its tools listed.

```yaml
settings:
  mcp:
    code_mode:
      enabled: true
      memory_limit_mb: 16     # max memory per execution (default: 16)
      timeout: 30s            # execution timeout (default: 30s)
      pool_size: 8            # pre-warmed WASM runtimes (default: 8)
      max_tool_calls: 50      # max tool calls per execution (default: 50)
```

## How It Works

1. The AI agent receives a task that requires multiple tool calls
2. Instead of calling tools individually, it writes JavaScript via `execute_code`
3. VoidLLM executes the script in a QuickJS WASM sandbox (via Wazero, pure Go)
4. Tool calls inside the script go through a Go host function bridge - the WASM sandbox has no direct network access
5. Results are returned to the agent in a single response

## Three Tools

Code Mode exposes three tools on `/api/v1/mcp`:

| Tool | Description |
|---|---|
| `list_servers` | Available MCP servers with tool counts |
| `search_tools` | Find tools by keyword across servers |
| `execute_code` | Run JavaScript with MCP tools as async functions |

## Example Script

```javascript
// Fetch data from two different MCP servers
const docs = await tools.aws.search({ query: "IAM best practices" })
const related = await tools.exa.search({ query: docs[0].title })

console.log(`Found ${docs.length} docs and ${related.length} related results`)
return { docs: docs.slice(0, 3), related: related.slice(0, 5) }
```

Tools are available as `tools.<server_alias>.<tool_name>(args)`. They're async functions - use `await`.

Top-level `await` and `return` both work, and so does a script that ends in an expression or defines and calls its own `main()`. A script that returns nothing yields `null`. Once a script has a top-level `return`, a trailing expression is ignored; without one, the last expression (awaited if it is a Promise) is the result. An `Error` that is returned, resolved from a Promise, or nested in an object or array is returned as `{name, message}`; the one exception is a bare `Error` as the last expression of a script without `return`, which the engine reports as a script error. `Map`, `Set` and typed arrays are not JSON values and come back as `{}` or an index object, so convert them first (`[...map]`). A rejected Promise that nothing awaits is ignored. A Promise that never settles ends the run with an error. A bare BigInt is returned as its text. A value JSON cannot represent inside a result (a cyclic object, a nested BigInt, a `toJSON` that throws or returns nothing) makes the result `null`, and a warning is added to the logs either way; a finished run is never reported as failed because of how its result is encoded. A returned string stays a string, except one that holds a JSON object or array, which is returned as that object or array (so `return JSON.stringify(obj)` still works).

Tool results are unwrapped for you, never the MCP or JSON-RPC wrapper. You get the tool's `structuredContent` object when it returns one. Otherwise you get its text content: a single text block holding a JSON object or array is parsed, any other text stays a string, and several text blocks become an array of strings.

Property access never calls a tool whose name collides with a JavaScript protocol or prototype member (`then`, `toJSON`, `toString`, `valueOf`, `constructor`, `__proto__`, `hasOwnProperty` and the other `Object.prototype` names): `tools.alias.then` and `tools.alias.toJSON` read as `undefined`, the prototype members behave normally, and `await tools.alias`, `String(tools.alias)`, `console.log(tools.alias)` and `JSON.stringify(tools.alias)` make no tool call. To call such a tool, use `tools.call(alias, toolName, args)`, which dispatches any registered tool by name (a server whose alias is `call` shadows it).

A failed tool call rejects with a real `Error`, so `try { ... } catch (e) { e.message }`, `String(e)` and `Promise.allSettled` reasons all work. This covers a JSON-RPC error and a result flagged `isError` (the error text is the result's text; the flag outranks `structuredContent`). Error texts are cut at 1 KiB. A failed run returns its error together with the console logs and the tool calls that already ran, so you can see what happened before you retry. Error locations are reported as `code_mode.js:LINE` (no column) and count from the first line of your script; `e.stack` inside the script still shows the internal numbering; in a script with a top-level `return`, the engine may report the start of the script instead of the exact line.

`console.log/warn/error` output is captured and returned alongside the result.

## TypeScript Types

VoidLLM auto-generates TypeScript declarations from tool schemas and injects them at discovery time (`tools/list`). The AI agent sees typed function signatures with parameter names and return shapes before writing any code.

## Sandbox Restrictions

The WASM sandbox enforces:
- No filesystem access: each execution sees only its own empty, read-only directory, which is removed when the execution ends, so nothing carries over between executions
- No host modules: dynamic `import()` is rejected, and the built-in `qjs:*` modules cannot be loaded
- No network access (tool calls go through the Go host function, not HTTP)
- No `eval()` or `new Function()`
- Configurable memory limit (default 16MB). The limit applies to each single allocation; it does not cap the total memory an execution holds across many allocations. The time limit and the pool size bound that total
- Console output is capped (1000 entries, 256 KB in total, 64 KB per entry); once the cap is reached a final `[logs truncated]` entry is added and further output is dropped
- The tool bridge is not reachable from scripts as a global; tools are called through `tools`
- Enforced time limit (default 30s): an execution that is still running when the limit passes, including a tool call in progress, is stopped and reported as a timeout
- Failures inside the runtime (for example unbounded recursion) end that execution with an error and never affect other executions
- Configurable max tool calls (default 50)

## Per-Tool Blocklist

Not every tool should be available in Code Mode. Admins can block specific tools per server - blocked tools are invisible to Code Mode's `search_tools` and `execute_code` but still work through the regular MCP proxy.

See [MCP Server Setup](servers.md#tool-blocklist) for configuration.

## Performance

A pool of pre-initialized WASM runtimes eliminates cold start:
- **Warm eval:** ~32 microseconds
- **Pure JS execution:** ~3.3ms (empty script)
- **With tool call:** ~3.4ms + upstream response time
- **Pool cycle:** ~1.8ms (return runtime to pool + get fresh one)

The bottleneck is always the upstream MCP server response time, not the sandbox.

## IDE Setup

Point your MCP client at `/api/v1/mcp` to get Code Mode tools. Claude Code format shown (it needs `"type": "http"`); Cursor uses the same entry without `type`, see [IDE Integration](ide-integration.md) for each client's format:

```json
{
  "mcpServers": {
    "voidllm-code": {
      "type": "http",
      "url": "https://your-voidllm/api/v1/mcp",
      "headers": {
        "Authorization": "Bearer <your-api-key>"
      }
    }
  }
}
```

See [IDE Integration](ide-integration.md) for detailed setup per IDE.
