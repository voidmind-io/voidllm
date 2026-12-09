package mcp_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/voidmind-io/voidllm/internal/mcp"
)

// TestVoidLLM_ListModels_MemberPatternShape checks that the member path hands
// the pattern flag and example ids of ListAvailableModels through unchanged,
// and never includes the admin-only fields.
func TestVoidLLM_ListModels_MemberPatternShape(t *testing.T) {
	t.Parallel()

	deps := defaultDeps()
	deps.ListAvailableModels = func(_ context.Context) ([]map[string]any, error) {
		return []map[string]any{
			{"name": "claude-*", "type": "chat", "pattern": true, "examples": []string{"claude-opus-5", "claude-sonnet-5"}},
			{"name": "local-*", "type": "chat", "pattern": true},
			{"name": "mine", "type": "chat", "pattern": false},
		}, nil
	}
	s := buildVoidLLMServer(deps)

	for _, role := range []string{"member", "team_admin"} {
		ctx := mcp.WithKeyIdentity(context.Background(), mcp.KeyIdentity{Role: role})
		tr := callTool(t, s, ctx, "list_models", nil)
		if tr.IsError {
			t.Fatalf("%s: unexpected error: %s", role, tr.Content[0].Text)
		}
		var got []struct {
			Name     string   `json:"name"`
			Type     string   `json:"type"`
			Pattern  bool     `json:"pattern"`
			Examples []string `json:"examples"`
		}
		if err := json.Unmarshal([]byte(tr.Content[0].Text), &got); err != nil {
			t.Fatalf("%s: decode %q: %v", role, tr.Content[0].Text, err)
		}
		if len(got) != 3 {
			t.Fatalf("%s: %d models, want 3", role, len(got))
		}
		if !got[0].Pattern || len(got[0].Examples) != 2 || got[0].Examples[0] != "claude-opus-5" {
			t.Errorf("%s: pattern entry = %+v", role, got[0])
		}
		if !got[1].Pattern || got[1].Examples != nil {
			t.Errorf("%s: pattern entry without examples = %+v", role, got[1])
		}
		if got[2].Pattern || got[2].Examples != nil {
			t.Errorf("%s: exact entry = %+v", role, got[2])
		}
	}
}
