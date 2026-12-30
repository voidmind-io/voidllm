package mcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/mcp"
	"github.com/voidmind-io/voidllm/internal/recovery"
	"github.com/voidmind-io/voidllm/internal/recovery/recoverytest"
)

func TestListenManagerRecovers(t *testing.T) {
	withShrunkListenTimings(t)
	logs := recoverytest.CaptureDefault(t)

	var acks atomic.Int32
	mcp.SetListenAckHookForTest(func(string) {
		if acks.Add(1) == 1 {
			panic(recoverytest.Marker)
		}
	})
	t.Cleanup(func() { mcp.SetListenAckHookForTest(nil) })

	var rounds atomic.Int32
	manager := mcp.NewListenManager(func(context.Context, string) {
		rounds.Add(1)
		panic(recoverytest.Marker)
	})
	first, second := make(chan struct{}), make(chan struct{})
	connected := make(chan time.Time, 8)
	srv := newToolsChangedListenServer(t, connected, []chan struct{}{first, second})
	t.Cleanup(func() { stopWithin(t, manager) })
	manager.Reconcile([]mcp.ListenTarget{{ServerID: "a", Transport: newModernTransport(srv.URL, "none", "", "")}})

	// The listener connects again after the failed round.
	recvWithin(t, connected, 2*time.Second, "the first connection")
	logs.Wait(t, "mcp.listen_stream", 1)
	recvWithin(t, connected, 2*time.Second, "the next connection")

	// A failed refresh does not stop the next one.
	close(first)
	logs.Wait(t, "mcp.tools_changed_refresh", 1)
	close(second)
	logs.Wait(t, "mcp.tools_changed_refresh", 2)
}

func TestToolListFetchRecovers(t *testing.T) {
	logs := recoverytest.CaptureDefault(t)
	var calls atomic.Int32
	cache := mcp.NewToolCache(func(context.Context, string) (*mcp.ToolListing, error) {
		if calls.Add(1) == 1 {
			panic(recoverytest.Marker)
		}
		return &mcp.ToolListing{Tools: []mcp.Tool{{Name: "t"}}}, nil
	}, time.Hour)

	if err := cache.RefreshServer(context.Background(), "a"); !errors.Is(err, recovery.ErrRecovered) {
		t.Fatalf("first refresh error = %v, want ErrRecovered", err)
	}
	// The fetch slot and the singleflight key are free again.
	if err := cache.RefreshServer(context.Background(), "a"); err != nil {
		t.Fatalf("second refresh: %v", err)
	}
	logs.Wait(t, "mcp.tool_list_fetch", 1)
}

func TestToolResultHookRecovers(t *testing.T) {
	logs := recoverytest.CaptureDefault(t)
	res, err := newTestExecutor(t).Execute(context.Background(), mcp.ExecuteParams{
		Code:        "return await tools.svc.read({})",
		ServerTools: map[string][]mcp.Tool{"svc": {{Name: "read"}}},
		CallTool: func(context.Context, string, string, json.RawMessage) (json.RawMessage, error) {
			return json.RawMessage(`{"structuredContent":{"ok":true},"content":[]}`), nil
		},
		OnToolResult: func(string, string, json.RawMessage) { panic(recoverytest.Marker) },
	})
	if err != nil || res.Error != "" {
		t.Fatalf("Execute() = %v / %q", err, res.Error)
	}
	logs.Wait(t, "mcp.tool_result_hook", 1)
}
