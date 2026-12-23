package license

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestHeartbeatRequestBytes pins the request on the wire: without Kind and
// ParentInstanceID, as VoidLLM configures it, neither field is sent.
func TestHeartbeatRequestBytes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		cfg      HeartbeatConfig
		wantBody string
	}{
		{
			name:     "voidllm",
			cfg:      HeartbeatConfig{InstanceID: "inst", Version: "1.2.3"},
			wantBody: `{"key":"k","instance_id":"inst"}`,
		},
		{
			name: "helper without a parent yet",
			cfg: HeartbeatConfig{InstanceID: "inst", Version: "1.2.3", Kind: "ner-helper",
				ParentInstanceID: func() string { return "" }},
			wantBody: `{"key":"k","instance_id":"inst","kind":"ner-helper"}`,
		},
		{
			name: "helper with a parent",
			cfg: HeartbeatConfig{InstanceID: "inst", Version: "1.2.3", Kind: "ner-helper",
				ParentInstanceID: func() string { return "parent" }},
			wantBody: `{"key":"k","instance_id":"inst","kind":"ner-helper","parent_instance_id":"parent"}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var body, agent string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, err := io.ReadAll(r.Body)
				if err != nil {
					t.Errorf("read body: %v", err)
				}
				body, agent = string(b), r.UserAgent()
				if _, err := io.WriteString(w, `{"status":"active"}`); err != nil {
					t.Errorf("write response: %v", err)
				}
			}))
			defer srv.Close()

			cfg := tt.cfg
			cfg.ServerURL = srv.URL
			if _, err := sendVerifyRequest(context.Background(), "k", cfg); err != nil {
				t.Fatalf("sendVerifyRequest: %v", err)
			}
			if body != tt.wantBody {
				t.Errorf("body = %s, want %s", body, tt.wantBody)
			}
			if agent != "VoidLLM/1.2.3" {
				t.Errorf("User-Agent = %q, want VoidLLM/1.2.3", agent)
			}
		})
	}
}
