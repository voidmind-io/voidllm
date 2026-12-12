package health_test

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/health"
	"github.com/voidmind-io/voidllm/internal/proxy"
)

// countingServer returns a test server that counts every request it receives.
func countingServer(t *testing.T) (*httptest.Server, *int32) {
	t.Helper()
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

// TestChecker_FunctionalProbeFlag_SingleDeployment covers the model-level flag
// on a model without deployments: null follows the global switch, false skips
// the probe without sending a request, true probes when the global switch is
// on and never when it is off.
func TestChecker_FunctionalProbeFlag_SingleDeployment(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		flag       *bool
		global     bool
		wantProbed bool
	}{
		{"null inherits global on", nil, true, true},
		{"null inherits global off", nil, false, false},
		{"true with global on", boolPtr(true), true, true},
		{"false with global on", boolPtr(false), true, false},
		{"true with global off stays off", boolPtr(true), false, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, _ := countingServer(t)
			reg := newRegistryWithConfig(t, config.ModelConfig{
				Provider:        "openai",
				BaseURL:         srv.URL,
				FunctionalProbe: tc.flag,
			})
			c := health.NewChecker(reg, cfg(true, false, tc.global), newLogger())
			stop := c.Start()
			t.Cleanup(stop)

			mh, ok := c.GetHealth("test-model")
			if !ok {
				t.Fatal("GetHealth returned false; probe cycle did not run")
			}
			if tc.wantProbed {
				if mh.FunctionalOK == nil || !*mh.FunctionalOK {
					t.Errorf("FunctionalOK = %v, want true", mh.FunctionalOK)
				}
				return
			}
			if mh.FunctionalOK != nil {
				t.Errorf("FunctionalOK = %v, want nil (not checked)", mh.FunctionalOK)
			}
		})
	}
}

// TestChecker_FunctionalProbeFlag_DeploymentOverridesModel verifies that a
// deployment value wins over the model value per probe target.
func TestChecker_FunctionalProbeFlag_DeploymentOverridesModel(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		model     *bool
		depA      *bool
		depB      *bool
		wantProbe [2]bool
	}{
		{"model off, deployment on", boolPtr(false), boolPtr(true), nil, [2]bool{true, false}},
		{"model on, deployment off", boolPtr(true), boolPtr(false), nil, [2]bool{false, true}},
		{"model null, deployments mixed", nil, boolPtr(false), boolPtr(true), [2]bool{false, true}},
		{"all null inherit global", nil, nil, nil, [2]bool{true, true}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srvA, hitsA := countingServer(t)
			srvB, hitsB := countingServer(t)
			reg, err := proxy.NewRegistry([]config.ModelConfig{{
				Name:            "multi",
				Strategy:        "round-robin",
				FunctionalProbe: tc.model,
				Deployments: []config.DeploymentConfig{
					{Name: "a", Provider: "openai", BaseURL: srvA.URL, FunctionalProbe: tc.depA},
					{Name: "b", Provider: "openai", BaseURL: srvB.URL, FunctionalProbe: tc.depB},
				},
			}})
			if err != nil {
				t.Fatalf("NewRegistry: %v", err)
			}
			c := health.NewChecker(reg, cfg(false, false, true), newLogger())
			stop := c.Start()
			t.Cleanup(stop)

			for i, tg := range []struct {
				key  string
				hits *int32
			}{{"multi/a", hitsA}, {"multi/b", hitsB}} {
				mh, ok := c.GetHealth(tg.key)
				if !ok {
					t.Fatalf("GetHealth(%q) returned false", tg.key)
				}
				probed := atomic.LoadInt32(tg.hits) > 0
				if probed != tc.wantProbe[i] {
					t.Errorf("%s: probed = %v, want %v", tg.key, probed, tc.wantProbe[i])
				}
				if (mh.FunctionalOK != nil) != tc.wantProbe[i] {
					t.Errorf("%s: FunctionalOK = %v, want set = %v", tg.key, mh.FunctionalOK, tc.wantProbe[i])
				}
			}
		})
	}
}
