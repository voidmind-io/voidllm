// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package app

import (
	"time"

	"github.com/voidmind-io/voidllm/internal/audit"
	"github.com/voidmind-io/voidllm/internal/mcp/userauth"
)

// mcpOAuthAuditSink returns the callback that records per-user MCP sign-in
// lifecycle events in the audit log. An event carries who, which server and
// what happened, never token material, URLs or provider text. It returns nil
// when audit logging is disabled.
func mcpOAuthAuditSink(logger *audit.Logger) func(userauth.Event) {
	if logger == nil {
		return nil
	}
	return func(ev userauth.Event) {
		logger.Log(audit.Event{
			Timestamp:    time.Now().UTC(),
			OrgID:        ev.OrgID,
			ActorID:      ev.UserID,
			ActorType:    "user",
			Action:       ev.Kind,
			ResourceType: "mcp_oauth_connection",
			ResourceID:   ev.ServerID,
			StatusCode:   200,
		})
	}
}
