package mcp_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/mcp"
)

func TestListenManagerInvalidUTF8(t *testing.T) {
	withShrunkListenTimings(t)
	connected := make(chan time.Time, 8)
	srv := newRecordingServer(t, connected, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, ackEvent(true))
		_, _ = fmt.Fprint(w, strings.Replace(listChangedEventCorrectSubID, `"_meta"`, "\"x\":[\"\\\"b\xff\"],\"_meta\"", 1))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	refreshed := make(chan struct{}, 8)
	manager := mcp.NewListenManager(func(context.Context, string) { refreshed <- struct{}{} })
	t.Cleanup(func() { stopWithin(t, manager) })

	manager.Reconcile([]mcp.ListenTarget{{ServerID: "a", Transport: newModernTransport(srv.URL, "none", "", "")}})

	recvWithin(t, refreshed, 2*time.Second, "the refresh")
}
