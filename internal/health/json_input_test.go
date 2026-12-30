package health_test

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/health"
	"github.com/voidmind-io/voidllm/internal/mcp"
)

func TestMCPHealthCheckerInvalidUTF8(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.Unmarshal(b, &req)
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case "initialize":
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2025-03-26","capabilities":{},"serverInfo":{"name":"x","version":"1"}}}`, req.ID)
		case "tools/list":
			_, _ = fmt.Fprintf(w, "{\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{\"tools\":[{\"name\":\"t\",\"inputSchema\":{\"d\":\"\\\"b\xff\"}}]}}", req.ID)
		default:
			w.WriteHeader(http.StatusAccepted)
		}
	}))
	t.Cleanup(srv.Close)
	tr := mcp.NewHTTPTransport(srv.URL, "none", "", "", 5*time.Second, mcp.SSRFPolicy{AllowAll: true}, "", nil, nil,
		mcp.ClientInfo{Name: "x", Version: "1"}, mcp.V20250326, 5*time.Second)
	c := health.NewMCPHealthChecker(func() []health.MCPServerTarget {
		return []health.MCPServerTarget{{ID: "a", Name: "a", Alias: "a", Source: "api"}}
	}, func(string) (*mcp.HTTPTransport, bool) { return tr, true }, time.Hour, slog.New(slog.DiscardHandler))

	c.Start()()

	got := c.GetAllHealth()
	if len(got) != 1 || got[0].Status != "healthy" || got[0].ToolCount != 1 {
		t.Errorf("health = %+v", got)
	}
}
