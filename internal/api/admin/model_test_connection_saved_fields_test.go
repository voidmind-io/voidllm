package admin_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
)

// pathRecorder is an upstream that keeps the path of every request.
type pathRecorder struct {
	mu    sync.Mutex
	paths []string
}

func (p *pathRecorder) handle(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	p.paths = append(p.paths, r.URL.Path)
	p.mu.Unlock()
	_, _ = io.WriteString(w, `{}`)
}

func (p *pathRecorder) seen() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.paths...)
}

// A saved model is tested with the fields the form does not send: the Vertex
// project and location, and the probe model of a pattern entry.
func TestTestConnection_SavedModelFields(t *testing.T) {
	t.Parallel()

	const probeHint = "set a probe_model that matches the pattern"
	vertexModel := map[string]any{"provider": "vertex", "gcp_project": "proj", "gcp_location": "europe-west1"}
	geminiPattern := map[string]any{"provider": "gemini", "match_prefix": true, "probe_model": "gemini-2.5-flash"}

	tests := []struct {
		name    string
		model   map[string]any
		request map[string]any
		// wantPath is the path of the one probe; empty means no probe.
		wantPath string
		wantText string
	}{
		{
			name: "vertex with the stored key", model: vertexModel,
			request:  map[string]any{"provider": "vertex", "model_name": "gemini-pro"},
			wantPath: "/v1/v1/projects/proj/locations/europe-west1/publishers/google/models/gemini-pro:generateContent",
			wantText: "connected successfully",
		},
		{
			name: "vertex with a typed key", model: vertexModel,
			request:  map[string]any{"provider": "vertex", "model_name": "gemini-pro", "api_key": "typed"},
			wantPath: "/v1/v1/projects/proj/locations/europe-west1/publishers/google/models/gemini-pro:generateContent",
			wantText: "connected successfully",
		},
		{
			name: "vertex values of the request win", model: vertexModel,
			request:  map[string]any{"provider": "vertex", "model_name": "gemini-pro", "gcp_location": "us-central1"},
			wantPath: "/v1/v1/projects/proj/locations/us-central1/publishers/google/models/gemini-pro:generateContent",
			wantText: "connected successfully",
		},
		{
			name: "gemini pattern uses the stored probe model", model: geminiPattern,
			request:  map[string]any{"provider": "gemini", "model_name": "gemini-*"},
			wantPath: "/v1/v1beta/models/gemini-2.5-flash:generateContent",
			wantText: "connected successfully",
		},
		{
			name: "gemini pattern uses the probe model of the form", model: geminiPattern,
			request:  map[string]any{"provider": "gemini", "model_name": "gemini-*", "probe_model": "gemini-2.0-flash"},
			wantPath: "/v1/v1beta/models/gemini-2.0-flash:generateContent",
			wantText: "connected successfully",
		},
		{
			name: "gemini pattern without a probe model", model: map[string]any{"provider": "gemini", "match_prefix": true},
			request:  map[string]any{"provider": "gemini", "model_name": "gemini-*"},
			wantText: probeHint,
		},
		{
			name: "probe model outside the pattern", model: geminiPattern,
			request:  map[string]any{"provider": "gemini", "model_name": "gemini-*", "probe_model": "other/../x"},
			wantText: probeHint,
		},
		{
			name: "stored values of another provider are not used", model: vertexModel,
			request:  map[string]any{"provider": "gemini", "model_name": "gemini-pro", "api_key": "typed"},
			wantPath: "/v1/v1beta/models/gemini-pro:generateContent",
			wantText: "connected successfully",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			recorder := &pathRecorder{}
			upstream := newRecordingServer(t, recorder.handle)
			env := newStoredKeyEnv(t)

			model := map[string]any{"base_url": upstream.URL + "/v1", "api_key": storedUpstreamKey}
			for k, v := range tc.model {
				model[k] = v
			}
			name := "saved-model"
			if tc.model["match_prefix"] == true {
				name = "gemini-*"
			}
			model["name"] = name
			status, raw := env.post(t, "/api/v1/models", env.admin, model)
			if status != http.StatusCreated {
				t.Fatalf("create model: status %d: %s", status, raw)
			}
			var created map[string]any
			decodeBody(t, strings.NewReader(raw), &created)

			request := map[string]any{"base_url": upstream.URL + "/v1", "model_id": created["id"]}
			for k, v := range tc.request {
				request[k] = v
			}
			status, raw = env.post(t, modelTestConnectionURL(), env.admin, request)
			if status != http.StatusOK || !strings.Contains(raw, tc.wantText) {
				t.Errorf("status = %d, body %s, want %q", status, raw, tc.wantText)
			}
			paths := recorder.seen()
			if tc.wantPath == "" {
				if len(paths) != 0 {
					t.Errorf("probes sent: %v", paths)
				}
				return
			}
			if len(paths) != 1 || paths[0] != tc.wantPath {
				t.Errorf("paths = %v, want %q", paths, tc.wantPath)
			}
		})
	}
}

// Fields of the saved model are checked like fields of the request: a value
// from the config file, which the API did not check, sends no probe.
func TestTestConnection_SavedPathFieldsAreChecked(t *testing.T) {
	t.Parallel()
	recorder := &pathRecorder{}
	upstream := newRecordingServer(t, recorder.handle)
	env := newStoredKeyEnv(t)
	id := env.createModel(t, map[string]any{
		"provider": "vertex", "base_url": upstream.URL + "/v1", "api_key": storedUpstreamKey,
		"gcp_project": "proj", "gcp_location": "europe-west1",
	})
	if _, err := env.db.SQL().ExecContext(context.Background(),
		"UPDATE models SET gcp_project = 'a/../b' WHERE id = ?", id); err != nil {
		t.Fatal(err)
	}
	status, raw := env.post(t, modelTestConnectionURL(), env.admin, map[string]any{
		"provider": "vertex", "base_url": upstream.URL + "/v1", "model_name": "gemini-pro", "model_id": id,
	})
	if status != http.StatusBadRequest || !strings.Contains(raw, "gcp_project") {
		t.Errorf("status = %d, body %s, want 400 about gcp_project", status, raw)
	}
	if paths := recorder.seen(); len(paths) != 0 {
		t.Errorf("probes sent: %v", paths)
	}
}

// A saved exact entry whose name ends with "*" is probed under that name, as
// every exact entry is. A pattern written in the form still needs a probe model.
func TestTestConnection_SavedLiteralWildcardName(t *testing.T) {
	t.Parallel()
	recorder := &pathRecorder{}
	upstream := newRecordingServer(t, recorder.handle)
	env := newStoredKeyEnv(t)
	id := env.createModel(t, map[string]any{"provider": "gemini", "base_url": upstream.URL + "/v1", "api_key": storedUpstreamKey})
	if _, err := env.db.SQL().ExecContext(context.Background(), "UPDATE models SET name = 'gem-*' WHERE id = ?", id); err != nil {
		t.Fatal(err)
	}
	for _, extra := range []map[string]any{
		{},
		{"api_key": "typed"},
		{"api_key": "typed", "probe_model": "gem-x"},
	} {
		request := map[string]any{"provider": "gemini", "base_url": upstream.URL + "/v1", "model_name": "gem-*", "model_id": id}
		for k, v := range extra {
			request[k] = v
		}
		status, raw := env.post(t, modelTestConnectionURL(), env.admin, request)
		if status != http.StatusOK || !strings.Contains(raw, "connected successfully") {
			t.Errorf("%v: status = %d, body %s", extra, status, raw)
		}
	}
	const literal = "/v1/v1beta/models/gem-*:generateContent"
	if paths := recorder.seen(); len(paths) != 3 || paths[0] != literal || paths[1] != literal || paths[2] != literal {
		t.Errorf("paths = %v, want the literal name three times", paths)
	}

	_, raw := env.post(t, modelTestConnectionURL(), env.admin, map[string]any{
		"provider": "gemini", "base_url": upstream.URL + "/v1", "model_name": "other-*", "model_id": id,
	})
	if !strings.Contains(raw, "set a probe_model") || len(recorder.seen()) != 3 {
		t.Errorf("new pattern name: body %s, probes %v", raw, recorder.seen())
	}
}
