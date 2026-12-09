package proxy

import (
	"reflect"
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
)

// TestListAvailableModels checks the shared listing used by the admin API and
// the MCP tool: team allowlists filter entries, a concrete grant is its own
// item and does not repeat in a pattern's examples.
func TestListAvailableModels(t *testing.T) {
	t.Parallel()
	cat := expansionCatalog(t, claudeEntries())
	reg := expansionRegistry(t,
		config.ModelConfig{Name: "claude-*", Match: "prefix", Provider: "anthropic", BaseURL: "http://localhost:1"},
		config.ModelConfig{Name: "gpt-*", Match: "prefix", Provider: "openai", BaseURL: "http://localhost:1"},
		config.ModelConfig{Name: "plain", Provider: "vllm", BaseURL: "http://localhost:1"},
	)

	tests := []struct {
		name      string
		team      []string
		wantNames []string
		wantEx    map[string][]string
	}{
		{"unrestricted", nil, []string{"claude-*", "gpt-*", "plain"}, map[string][]string{"claude-*": {"claude-special", "claude-sonnet-5", "claude-opus-5", "claude-old"}, "gpt-*": {"gpt-5"}}},
		{"team allowlist filters", []string{"plain"}, []string{"plain"}, nil},
		{"concrete grant is own item", []string{"gpt-5"}, []string{"gpt-5"}, nil},
		{"pattern and concrete grant listed once", []string{"gpt-*", "gpt-5"}, []string{"gpt-*", "gpt-5"}, map[string][]string{"gpt-*": nil}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			access := NewModelAccessCache()
			access.SetPatternResolver(reg.IsPatternEntry)
			access.Load(nil, map[string][]string{"team-1": tc.team}, nil)

			got := ListAvailableModels(reg, access, nil, cat, "org-1", "team-1", "key-1")
			var names []string
			for _, m := range got {
				names = append(names, m.Name)
				if want, ok := tc.wantEx[m.Name]; ok && !reflect.DeepEqual(m.Examples, want) {
					t.Errorf("examples of %q = %v, want %v", m.Name, m.Examples, want)
				}
			}
			if !reflect.DeepEqual(names, tc.wantNames) {
				t.Errorf("names = %v, want %v", names, tc.wantNames)
			}
		})
	}
}
