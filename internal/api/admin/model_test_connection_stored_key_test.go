package admin_test

// model_test_connection_stored_key_test.go covers POST
// /api/v1/models/test-connection with a model_id: the stored API key is used
// for the saved destination only, and a test changes nothing.

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gofiber/fiber/v3"

	"github.com/voidmind-io/voidllm/internal/api/admin"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/cache"
	"github.com/voidmind-io/voidllm/internal/db"
)

const storedUpstreamKey = "sk-stored-zz-0123456789"

// recordingUpstream is a provider that records the headers of every request.
type recordingUpstream struct {
	*httptest.Server
	mu      sync.Mutex
	headers []http.Header
}

func newRecordingUpstream(t *testing.T) *recordingUpstream {
	t.Helper()
	return newRecordingServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[{"id":"gpt-4o"}]}`)
	})
}

// newRecordingServer records the headers of every request before respond
// answers it.
func newRecordingServer(t *testing.T, respond http.HandlerFunc) *recordingUpstream {
	t.Helper()
	u := &recordingUpstream{}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		u.headers = append(u.headers, r.Header.Clone())
		u.mu.Unlock()
		respond(w, r)
	}))
	t.Cleanup(u.Close)
	return u
}

func (u *recordingUpstream) requests() []http.Header {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]http.Header(nil), u.headers...)
}

type storedKeyEnv struct {
	app      *fiber.App
	db       *db.DB
	keyCache *cache.Cache[string, auth.KeyInfo]
	admin    string
	logs     *syncBuffer
}

func newStoredKeyEnv(t *testing.T) *storedKeyEnv {
	t.Helper()
	logs := &syncBuffer{}
	dsn := "file:" + strings.NewReplacer("/", "_", " ", "_").Replace(t.Name()) + "?mode=memory&cache=private"
	app, database, keyCache := setupModelTestApp(t, dsn,
		slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	return &storedKeyEnv{
		app: app, db: database, keyCache: keyCache, logs: logs,
		admin: addTestKey(t, keyCache, auth.RoleSystemAdmin, ""),
	}
}

func (e *storedKeyEnv) post(t *testing.T, path, token string, body map[string]any) (int, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, bodyJSON(t, body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := e.app.Test(req, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp.StatusCode, string(raw)
}

// createModel creates a model through the API, so that its key is encrypted the
// way production encrypts it, and returns its id.
func (e *storedKeyEnv) createModel(t *testing.T, body map[string]any) string {
	t.Helper()
	body["name"] = "saved-model"
	status, raw := e.post(t, "/api/v1/models", e.admin, body)
	if status != http.StatusCreated {
		t.Fatalf("create model: status %d: %s", status, raw)
	}
	var out map[string]any
	decodeBody(t, strings.NewReader(raw), &out)
	id, _ := out["id"].(string)
	return id
}

// row returns every column of the model row.
func (e *storedKeyEnv) row(t *testing.T, id string) string {
	t.Helper()
	rows, err := e.db.SQL().QueryContext(context.Background(), "SELECT * FROM models WHERE id = ?", id)
	if err != nil {
		t.Fatalf("query row: %v", err)
	}
	defer func() { _ = rows.Close() }()
	columns, err := rows.Columns()
	if err != nil {
		t.Fatalf("columns: %v", err)
	}
	var out strings.Builder
	for rows.Next() {
		values := make([]any, len(columns))
		targets := make([]any, len(columns))
		for i := range values {
			targets[i] = &values[i]
		}
		if err := rows.Scan(targets...); err != nil {
			t.Fatalf("scan: %v", err)
		}
		for i, c := range columns {
			fmt.Fprintf(&out, "%s=%#v\n", c, values[i])
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	return out.String()
}

func TestTestConnection_StoredKey(t *testing.T) {
	t.Parallel()

	const (
		changed = "Enter the API key to test a changed provider or address. The stored key is only used for the saved one."
		typed   = "sk-typed-key"
		azure   = "azure"
	)

	tests := []struct {
		name string
		// model is the create body; base_url "" stands for the saved server.
		model map[string]any
		// request builds the test body from the saved and another server URL.
		request func(saved, other string) map[string]any
		// prepare changes the stored row before the test.
		prepare    string
		modelID    string
		wantStatus int
		wantText   string
		// wantHeader and wantValue describe the one request the saved server
		// must receive; an empty wantHeader means no request at all.
		wantHeader string
		wantValue  string
	}{
		{
			name: "unchanged destination, api_key absent",
			request: func(saved, _ string) map[string]any {
				return map[string]any{"provider": "openai", "base_url": saved + "/v1"}
			},
			wantStatus: 200, wantText: "connected successfully", wantHeader: "Authorization", wantValue: "Bearer " + storedUpstreamKey,
		},
		{
			name: "unchanged destination, api_key empty",
			request: func(saved, _ string) map[string]any {
				return map[string]any{"provider": "openai", "base_url": saved + "/v1", "api_key": ""}
			},
			wantStatus: 200, wantText: "connected successfully", wantHeader: "Authorization", wantValue: "Bearer " + storedUpstreamKey,
		},
		{
			name: "same address spelled differently",
			request: func(saved, _ string) map[string]any {
				return map[string]any{"provider": "openai", "base_url": strings.Replace(saved, "http://", "HTTP://", 1) + "/v1/"}
			},
			wantStatus: 200, wantText: "connected successfully", wantHeader: "Authorization", wantValue: "Bearer " + storedUpstreamKey,
		},
		{
			name: "changed address",
			request: func(_, other string) map[string]any {
				return map[string]any{"provider": "openai", "base_url": other + "/v1"}
			},
			wantStatus: 200, wantText: changed,
		},
		{
			name: "changed path",
			request: func(saved, _ string) map[string]any {
				return map[string]any{"provider": "openai", "base_url": saved + "/v2"}
			},
			wantStatus: 200, wantText: changed,
		},
		{
			name: "added query",
			request: func(saved, _ string) map[string]any {
				return map[string]any{"provider": "openai", "base_url": saved + "/v1?a=1"}
			},
			wantStatus: 200, wantText: changed,
		},
		{
			name: "changed provider",
			request: func(saved, _ string) map[string]any {
				return map[string]any{"provider": "vllm", "base_url": saved + "/v1"}
			},
			wantStatus: 200, wantText: changed,
		},
		{
			name:  "azure deployment and version are not part of the destination",
			model: map[string]any{"provider": azure, "azure_deployment": "one"},
			request: func(saved, _ string) map[string]any {
				return map[string]any{"provider": azure, "base_url": saved + "/v1", "azure_deployment": "two", "azure_api_version": "2025-01-01"}
			},
			wantStatus: 200, wantText: "connected successfully", wantHeader: "api-key", wantValue: storedUpstreamKey,
		},
		{
			name:  "gemini",
			model: map[string]any{"provider": "gemini"},
			request: func(saved, _ string) map[string]any {
				return map[string]any{"provider": "gemini", "base_url": saved + "/v1", "model_name": "gemini-pro"}
			},
			wantStatus: 200, wantText: "connected successfully", wantHeader: "x-goog-api-key", wantValue: storedUpstreamKey,
		},
		{
			name:  "vertex",
			model: map[string]any{"provider": "vertex", "gcp_project": "proj", "gcp_location": "europe-west1"},
			request: func(saved, _ string) map[string]any {
				return map[string]any{
					"provider": "vertex", "base_url": saved + "/v1", "model_name": "gemini-pro",
					"gcp_project": "proj", "gcp_location": "europe-west1",
				}
			},
			wantStatus: 200, wantText: "connected successfully", wantHeader: "Authorization", wantValue: "Bearer " + storedUpstreamKey,
		},
		{
			name: "typed key wins and the stored one is not read",
			request: func(saved, _ string) map[string]any {
				return map[string]any{"provider": "openai", "base_url": saved + "/v1", "api_key": typed}
			},
			prepare:    "UPDATE models SET api_key_encrypted = 'broken' WHERE id = ?",
			wantStatus: 200, wantText: "connected successfully", wantHeader: "Authorization", wantValue: "Bearer " + typed,
		},
		{
			name: "typed key does not load the model",
			request: func(saved, _ string) map[string]any {
				return map[string]any{"provider": "openai", "base_url": saved + "/v1", "api_key": typed}
			},
			modelID: "nope", wantStatus: 200, wantText: "connected successfully", wantHeader: "Authorization", wantValue: "Bearer " + typed,
		},
		{
			name:  "no stored key",
			model: map[string]any{"provider": "openai", "api_key": ""},
			request: func(saved, _ string) map[string]any {
				return map[string]any{"provider": "openai", "base_url": saved + "/v1"}
			},
			wantStatus: 200, wantText: "connected successfully", wantHeader: "Authorization",
		},
		{
			name: "unknown model",
			request: func(saved, _ string) map[string]any {
				return map[string]any{"provider": "openai", "base_url": saved + "/v1"}
			},
			modelID: "nope", wantStatus: 404, wantText: "model not found",
		},
		{
			name: "deleted model",
			request: func(saved, _ string) map[string]any {
				return map[string]any{"provider": "openai", "base_url": saved + "/v1"}
			},
			prepare:    "UPDATE models SET deleted_at = '2026-01-01T00:00:00Z' WHERE id = ?",
			wantStatus: 404, wantText: "model not found",
		},
		{
			name: "stored key cannot be decrypted",
			request: func(saved, _ string) map[string]any {
				return map[string]any{"provider": "openai", "base_url": saved + "/v1"}
			},
			prepare:    "UPDATE models SET api_key_encrypted = 'broken' WHERE id = ?",
			wantStatus: 500, wantText: "failed to decrypt model api key",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := newStoredKeyEnv(t)
			saved, other := newRecordingUpstream(t), newRecordingUpstream(t)
			model := map[string]any{"provider": "openai", "api_key": storedUpstreamKey}
			for k, v := range tc.model {
				model[k] = v
			}
			model["base_url"] = saved.URL + "/v1"
			id := e.createModel(t, model)
			if tc.prepare != "" {
				if _, err := e.db.SQL().ExecContext(context.Background(), tc.prepare, id); err != nil {
					t.Fatalf("prepare: %v", err)
				}
			}
			before := e.row(t, id)

			body := tc.request(saved.URL, other.URL)
			body["model_id"] = id
			if tc.modelID != "" {
				body["model_id"] = tc.modelID
			}
			status, raw := e.post(t, modelTestConnectionURL(), e.admin, body)

			if status != tc.wantStatus || !strings.Contains(raw, tc.wantText) {
				t.Errorf("status = %d, body = %s; want %d with %q", status, raw, tc.wantStatus, tc.wantText)
			}
			if wantSuccess := tc.wantHeader != ""; status == 200 && strings.Contains(raw, `"success":true`) != wantSuccess {
				t.Errorf("success differs from %v: %s", wantSuccess, raw)
			}
			if n := len(other.requests()); n != 0 {
				t.Errorf("other server received %d requests, want 0", n)
			}
			got := saved.requests()
			switch {
			case tc.wantHeader == "":
				if len(got) != 0 {
					t.Errorf("saved server received %d requests, want 0", len(got))
				}
			case len(got) != 1:
				t.Errorf("saved server received %d requests, want 1", len(got))
			case got[0].Get(tc.wantHeader) != tc.wantValue:
				t.Errorf("header %s = %q, want %q", tc.wantHeader, got[0].Get(tc.wantHeader), tc.wantValue)
			}
			if after := e.row(t, id); after != before {
				t.Errorf("row changed:\n%s\nwas:\n%s", after, before)
			}
			if strings.Contains(raw, storedUpstreamKey) {
				t.Errorf("response contains the stored key: %s", raw)
			}
			if strings.Contains(e.logs.String(), storedUpstreamKey) {
				t.Error("log contains the stored key")
			}
		})
	}
}

// TestTestConnection_StoredKeyBedrockRegion covers the region, which selects the
// endpoint of a Bedrock model without base_url.
func TestTestConnection_StoredKeyBedrockRegion(t *testing.T) {
	t.Parallel()

	saved, other := newRecordingUpstream(t), newRecordingUpstream(t)
	admin.AWSTestRoute("ap-test-1", saved.URL)
	admin.AWSTestRoute("ap-test-2", other.URL)

	tests := []struct {
		name   string
		region string
		sent   bool
	}{
		{name: "saved region", region: "ap-test-1", sent: true},
		{name: "changed region", region: "ap-test-2"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := newStoredKeyEnv(t)
			id := e.createModel(t, map[string]any{
				"provider": "bedrock", "api_key": storedUpstreamKey,
				"region": "ap-test-1", "bedrock_model_id": bedrockTestModelID,
			})
			before := e.row(t, id)
			savedBefore := len(saved.requests())

			status, raw := e.post(t, modelTestConnectionURL(), e.admin, map[string]any{
				"provider": "bedrock", "model_id": id, "region": tc.region, "bedrock_model_id": bedrockTestModelID,
			})

			if status != http.StatusOK || strings.Contains(raw, `"success":true`) != tc.sent {
				t.Errorf("status = %d, body = %s; sent = %v", status, raw, tc.sent)
			}
			got := saved.requests()[savedBefore:]
			if (len(got) == 1) != tc.sent || len(other.requests()) != 0 {
				t.Fatalf("requests: saved %d, other %d", len(got), len(other.requests()))
			}
			if tc.sent && got[0].Get("Authorization") != "Bearer "+storedUpstreamKey {
				t.Errorf("Authorization = %q", got[0].Get("Authorization"))
			}
			if e.row(t, id) != before {
				t.Error("row changed")
			}
			if strings.Contains(raw+e.logs.String(), storedUpstreamKey) {
				t.Error("response or log contains the stored key")
			}
		})
	}
}

func TestTestConnection_StoredKeyNeedsSystemAdmin(t *testing.T) {
	t.Parallel()

	e := newStoredKeyEnv(t)
	upstream := newRecordingUpstream(t)
	id := e.createModel(t, map[string]any{"provider": "openai", "base_url": upstream.URL, "api_key": storedUpstreamKey})

	for _, role := range []string{auth.RoleOrgAdmin, auth.RoleTeamAdmin, auth.RoleMember} {
		status, raw := e.post(t, modelTestConnectionURL(), addTestKey(t, e.keyCache, role, ""),
			map[string]any{"provider": "openai", "base_url": upstream.URL, "model_id": id})
		if status != http.StatusForbidden {
			t.Errorf("%s: status = %d, want 403: %s", role, status, raw)
		}
	}
	if n := len(upstream.requests()); n != 0 {
		t.Errorf("provider received %d requests, want 0", n)
	}
}

func TestTestConnection_StoredKeyNotRedirected(t *testing.T) {
	t.Parallel()

	for _, code := range []int{http.StatusMovedPermanently, http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			t.Parallel()

			e := newStoredKeyEnv(t)
			other := newRecordingUpstream(t)
			redirect := newRecordingServer(t, func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, other.URL+"/models", code)
			})
			// api-key is a header net/http would keep across hosts.
			id := e.createModel(t, map[string]any{
				"provider": "azure", "azure_deployment": "dep", "base_url": redirect.URL, "api_key": storedUpstreamKey,
			})

			status, raw := e.post(t, modelTestConnectionURL(), e.admin, map[string]any{
				"provider": "azure", "azure_deployment": "dep", "base_url": redirect.URL, "model_id": id,
			})

			if status != http.StatusOK || strings.Contains(raw, storedUpstreamKey) {
				t.Errorf("status = %d, body = %s", status, raw)
			}
			first := redirect.requests()
			if len(first) != 1 {
				t.Fatalf("first server received %d requests, want 1", len(first))
			}
			if got := first[0].Get("api-key"); got != storedUpstreamKey {
				t.Errorf("first server api-key = %q, want the stored key", got)
			}
			if n := len(other.requests()); n != 0 {
				t.Errorf("redirect target received %d requests, want 0", n)
			}
		})
	}
}
