package admin_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/modelpattern"
	"github.com/voidmind-io/voidllm/internal/proxy"
)

// staticUpstream is an upstream model list source with fixed lists.
type staticUpstream struct {
	mu    sync.Mutex
	lists map[string][]string
}

func (s *staticUpstream) IDs(m *proxy.Model) ([]string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids, ok := s.lists[m.Name]
	return ids, ok
}

func (s *staticUpstream) Version() uint64 { return 1 }

type availableEntry struct {
	Name     string   `json:"name"`
	Type     string   `json:"type"`
	Pattern  bool     `json:"pattern"`
	Examples []string `json:"examples"`
}

func availableFor(t *testing.T, env *dropParamsEnv) map[string]availableEntry {
	t.Helper()
	status, body := patCallEnv(env, "GET", "/api/v1/me/available-models", "")
	if status != 200 {
		t.Fatalf("status %d %s", status, body)
	}
	var out struct {
		Models []availableEntry `json:"models"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatal(err)
	}
	byName := map[string]availableEntry{}
	for _, m := range out.Models {
		byName[m.Name] = m
	}
	return byName
}

// TestAvailableModels_ExamplesFollowUpstreamListAndAccess checks that the
// examples of a pattern entry (newest catalog release first) come from the entry's upstream model list, are
// sorted, exclude ids served by exact entries, and honour pattern grants,
// concrete grants and denials of the caller.
func TestAvailableModels_ExamplesFollowUpstreamListAndAccess(t *testing.T) {
	t.Parallel()
	env := newDropParamsEnv(t)
	env.reg.SetUpstreamModels(&staticUpstream{lists: map[string][]string{
		"gpt-*": {"gpt-5", "gpt-4o", "gpt-mini", "whisper-1"},
	}})
	for _, m := range []string{
		`{"name":"gpt-*","match_prefix":true,"provider":"openai","base_url":"https://api.openai.com/v1"}`,
		`{"name":"gpt-mini","provider":"openai","base_url":"https://api.openai.com/v1"}`,
		`{"name":"plain","provider":"vllm","base_url":"http://localhost:8000"}`,
	} {
		if status, body := patCallEnv(env, "POST", "/api/v1/models", m); status != 201 {
			t.Fatalf("create: %d %s", status, body)
		}
	}
	const keyID = "test-key-id-system_admin"

	tests := []struct {
		name         string
		allow        []string
		wantExamples []string
		wantPattern  bool
		wantNames    []string
	}{
		{"unrestricted", nil, []string{"gpt-5", "gpt-4o"}, true, []string{"gpt-*", "gpt-mini", "plain"}},
		{"pattern grant also grants the exact entries it matches", []string{"gpt-*", "plain"}, []string{"gpt-5", "gpt-4o"}, true, []string{"gpt-*", "gpt-mini", "plain"}},
		{"concrete grant", []string{"gpt-5"}, nil, false, []string{"gpt-5"}},
		{"concrete grant next to pattern entry grant", []string{"gpt-*", "gpt-5"}, []string{"gpt-4o"}, true, []string{"gpt-*", "gpt-mini", "gpt-5"}},
		{"other entry only", []string{"plain"}, nil, false, []string{"plain"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.allow == nil {
				env.access.Load(nil, nil, nil)
			} else {
				env.access.Load(nil, nil, map[string][]string{keyID: tc.allow})
			}
			got := availableFor(t, env)
			var names []string
			for n := range got {
				names = append(names, n)
			}
			if !sameSet(names, tc.wantNames) {
				t.Errorf("names = %v, want %v", names, tc.wantNames)
			}
			p, ok := got["gpt-*"]
			if ok != tc.wantPattern {
				t.Fatalf("pattern entry listed = %v, want %v", ok, tc.wantPattern)
			}
			if ok && !reflect.DeepEqual(p.Examples, tc.wantExamples) {
				t.Errorf("examples = %v, want %v", p.Examples, tc.wantExamples)
			}
			if ok && !p.Pattern {
				t.Error("pattern entry not flagged")
			}
			if plain, ok := got["plain"]; ok && (plain.Pattern || plain.Examples != nil) {
				t.Errorf("exact entry carries pattern data: %+v", plain)
			}
		})
	}
}

func sameSet(a, b []string) bool {
	m := map[string]int{}
	for _, x := range a {
		m[x]++
	}
	for _, x := range b {
		m[x]--
	}
	for _, n := range m {
		if n != 0 {
			return false
		}
	}
	return true
}

// TestTestConnection_ModelsField covers the models member of the
// test-connection response for provider shapes and list contents.
func TestTestConnection_ModelsField(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("m", modelpattern.MaxIDLength)
	tooLong := strings.Repeat("m", modelpattern.MaxIDLength+1)
	tests := []struct {
		name       string
		provider   string
		extra      string
		status     int
		body       string
		wantOK     bool
		wantModels []string // nil: the models member must be absent
	}{
		{
			name: "list is sorted and deduplicated", provider: "openai", status: 200,
			body:   `{"data":[{"id":"b"},{"id":"a"},{"id":"b"},{"id":""},{"id":"c"}]}`,
			wantOK: true, wantModels: []string{"a", "b", "c"},
		},
		{
			name: "ids over the valid id length are skipped, the maximum is kept", provider: "openai", status: 200,
			body:   fmt.Sprintf(`{"data":[{"id":%q},{"id":%q},{"id":"ok"}]}`, tooLong, long),
			wantOK: true, wantModels: []string{long, "ok"},
		},
		{
			name: "only unusable ids leaves no models member", provider: "openai", status: 200,
			body:   fmt.Sprintf(`{"data":[{"id":""},{"id":%q}]}`, tooLong),
			wantOK: true,
		},
		{
			name: "empty list", provider: "openai", status: 200, body: `{"data":[]}`, wantOK: true,
		},
		{
			name: "anthropic list", provider: "anthropic", status: 200,
			body:   `{"data":[{"id":"claude-b","type":"model"},{"id":"claude-a","type":"model"}],"has_more":false}`,
			wantOK: true, wantModels: []string{"claude-a", "claude-b"},
		},
		{
			name: "body that is not json", provider: "openai", status: 200, body: `<html>ok</html>`, wantOK: true,
		},
		{
			name: "azure uses a chat probe and never reports models", provider: "azure",
			extra:  `,"azure_deployment":"dep","azure_api_version":"2024-02-01"`,
			status: 200, body: `{"data":[{"id":"looks-like-a-list"}]}`, wantOK: true,
		},
		{
			name: "gemini uses a chat probe and never reports models", provider: "gemini",
			extra:  `,"model_name":"gemini-2"`,
			status: 200, body: `{"data":[{"id":"looks-like-a-list"}]}`, wantOK: true,
		},
		{
			name: "authentication failure has no models", provider: "openai", status: 401,
			body: `{"data":[{"id":"leaked"}]}`,
		},
		{
			name: "server error has no models", provider: "openai", status: 500,
			body: `{"data":[{"id":"leaked"}]}`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			t.Cleanup(upstream.Close)

			app, _, keyCache := setupModelTestApp(t, "file:TestTestConnection_ModelsField_"+strings.ReplaceAll(tc.name, " ", "_")+"?mode=memory&cache=private")
			key := addTestKey(t, keyCache, auth.RoleSystemAdmin, "")
			status, raw := patCall(t, app, "POST", modelTestConnectionURL(), key,
				fmt.Sprintf(`{"provider":%q,"base_url":%q%s}`, tc.provider, upstream.URL, tc.extra))
			if status != http.StatusOK {
				t.Fatalf("status = %d, body %s", status, raw)
			}
			var generic map[string]json.RawMessage
			if err := json.Unmarshal([]byte(raw), &generic); err != nil {
				t.Fatal(err)
			}
			var success bool
			_ = json.Unmarshal(generic["success"], &success)
			if success != tc.wantOK {
				t.Errorf("success = %v, want %v (%s)", success, tc.wantOK, raw)
			}
			rawModels, present := generic["models"]
			if tc.wantModels == nil {
				if present {
					t.Errorf("models member present: %s", rawModels)
				}
				return
			}
			var got []string
			if err := json.Unmarshal(rawModels, &got); err != nil {
				t.Fatalf("models: %v", err)
			}
			if !reflect.DeepEqual(got, tc.wantModels) {
				t.Errorf("models = %v, want %v", got, tc.wantModels)
			}
		})
	}
}

func TestTestConnection_ModelsCapBoundary(t *testing.T) {
	t.Parallel()
	for _, n := range []int{499, 500, 501} {
		t.Run(fmt.Sprintf("%d ids", n), func(t *testing.T) {
			t.Parallel()
			var b strings.Builder
			b.WriteString(`{"data":[`)
			for i := n - 1; i >= 0; i-- {
				if i != n-1 {
					b.WriteString(",")
				}
				fmt.Fprintf(&b, `{"id":"m-%04d"}`, i)
			}
			b.WriteString(`]}`)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, b.String())
			}))
			t.Cleanup(upstream.Close)
			app, _, keyCache := setupModelTestApp(t, fmt.Sprintf("file:TestTestConnection_Cap%d?mode=memory&cache=private", n))
			key := addTestKey(t, keyCache, auth.RoleSystemAdmin, "")
			status, raw := patCall(t, app, "POST", modelTestConnectionURL(), key,
				fmt.Sprintf(`{"provider":"openai","base_url":%q}`, upstream.URL))
			if status != http.StatusOK {
				t.Fatalf("status = %d: %s", status, raw)
			}
			var got struct {
				Models []string `json:"models"`
			}
			if err := json.Unmarshal([]byte(raw), &got); err != nil {
				t.Fatal(err)
			}
			want := n
			if want > 500 {
				want = 500
			}
			if len(got.Models) != want {
				t.Errorf("models = %d, want %d", len(got.Models), want)
			}
			if got.Models[0] != "m-0000" {
				t.Errorf("first = %q, want the smallest id (sorted before the cap)", got.Models[0])
			}
		})
	}
}
