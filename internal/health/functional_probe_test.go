package health_test

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/health"
	"github.com/voidmind-io/voidllm/internal/proxy"
)

// countingServer returns a test server that counts the POST requests it
// receives. Functional probes are POSTs; health probes are GETs and are not
// counted, so the counter reflects billable requests only.
func countingServer(t *testing.T) (*httptest.Server, *int32) {
	t.Helper()
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			atomic.AddInt32(&hits, 1)
		}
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
			srv, hits := countingServer(t)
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
				if got := atomic.LoadInt32(hits); got == 0 {
					t.Error("upstream received no functional request, want one")
				}
				return
			}
			if mh.FunctionalOK != nil {
				t.Errorf("FunctionalOK = %v, want nil (not checked)", mh.FunctionalOK)
			}
			if got := atomic.LoadInt32(hits); got != 0 {
				t.Errorf("upstream received %d functional requests, want 0", got)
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
		// nameA is the name of the first deployment; it can be empty.
		nameA string
	}{
		{"model off, deployment on", boolPtr(false), boolPtr(true), nil, [2]bool{true, false}, "a"},
		{"model off, unnamed deployment on", boolPtr(false), boolPtr(true), nil, [2]bool{true, false}, ""},
		{"model on, deployment off", boolPtr(true), boolPtr(false), nil, [2]bool{false, true}, "a"},
		{"model null, deployments mixed", nil, boolPtr(false), boolPtr(true), [2]bool{false, true}, "a"},
		{"all null inherit global", nil, nil, nil, [2]bool{true, true}, "a"},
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
					{Name: tc.nameA, Provider: "openai", BaseURL: srvA.URL, FunctionalProbe: tc.depA},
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
			}{{"multi/" + tc.nameA, hitsA}, {"multi/b", hitsB}} {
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

// TestChecker_FunctionalProbe_FlippedDuringPass verifies that a flag turned
// off while a pass is running stops the remaining billable request: target a
// switches target b to false from inside its handler, and b must receive none.
func TestChecker_FunctionalProbe_FlippedDuringPass(t *testing.T) {
	t.Parallel()

	// A deployment name can be empty.
	for name, nameB := range map[string]string{"named": "b", "unnamed": ""} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var reg *proxy.Registry
			var hitsB int32
			srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					m, ok := reg.Entry("multi")
					if ok {
						m.Deployments[1].FunctionalProbe = boolPtr(false)
						reg.ReplaceModel("multi", m)
					}
				}
				w.WriteHeader(http.StatusOK)
			}))
			t.Cleanup(srvA.Close)
			srvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					atomic.AddInt32(&hitsB, 1)
				}
				w.WriteHeader(http.StatusOK)
			}))
			t.Cleanup(srvB.Close)

			var err error
			reg, err = proxy.NewRegistry([]config.ModelConfig{{
				Name:     "multi",
				Strategy: "round-robin",
				Deployments: []config.DeploymentConfig{
					{Name: "a", Provider: "openai", BaseURL: srvA.URL},
					{Name: nameB, Provider: "openai", BaseURL: srvB.URL},
				},
			}})
			if err != nil {
				t.Fatalf("NewRegistry: %v", err)
			}
			c := health.NewChecker(reg, cfg(false, false, true), newLogger())
			c.RunFunctionalPassForTest()

			if got := atomic.LoadInt32(&hitsB); got != 0 {
				t.Errorf("target b received %d requests after being switched off, want 0", got)
			}
			if mh, ok := c.GetHealth("multi/" + nameB); ok && mh.FunctionalOK != nil {
				t.Errorf("multi/%s FunctionalOK = %v, want nil", nameB, mh.FunctionalOK)
			}
		})
	}
}

// TestChecker_FunctionalProbe_OffClearsFunctionalLatency verifies that the
// latency sample taken by a functional probe is dropped once the target is
// switched off, so latency-based routing does not keep a frozen value.
func TestChecker_FunctionalProbe_OffClearsFunctionalLatency(t *testing.T) {
	t.Parallel()

	// The handler sleeps so the measured latency is never rounded down to 0.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(5 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	reg := newRegistryWithConfig(t, config.ModelConfig{Provider: "openai", BaseURL: srv.URL})
	c := health.NewChecker(reg, cfg(false, false, true), newLogger())

	c.RunFunctionalPassForTest()
	mh, ok := c.GetHealth("test-model")
	if !ok || mh.LatencyMs <= 0 {
		t.Fatalf("after functional probe: ok=%v latency=%d, want a latency sample", ok, mh.LatencyMs)
	}

	m, found := reg.Entry("test-model")
	if !found {
		t.Fatal("entry missing")
	}
	m.FunctionalProbe = boolPtr(false)
	reg.ReplaceModel("test-model", m)

	c.RunFunctionalPassForTest()
	mh, _ = c.GetHealth("test-model")
	if mh.LatencyMs != 0 {
		t.Errorf("LatencyMs = %d after switching off, want 0", mh.LatencyMs)
	}
	if mh.FunctionalOK != nil {
		t.Errorf("FunctionalOK = %v, want nil", mh.FunctionalOK)
	}
}

// latencyGaugeExists reports whether the latency gauge has a series for key.
func latencyGaugeExists(t *testing.T, key string) bool {
	t.Helper()
	families, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		t.Fatalf("gather metrics: %v", err)
	}
	for _, f := range families {
		if f.GetName() != "voidllm_model_health_latency_seconds" {
			continue
		}
		for _, m := range f.GetMetric() {
			for _, l := range m.GetLabel() {
				if l.GetName() == "model" && l.GetValue() == key {
					return true
				}
			}
		}
	}
	return false
}

// slowServer answers after a short delay so measured latencies are positive.
func slowServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(5 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestChecker_FunctionalProbe_OffKeepsHealthLatency verifies that switching
// the functional probe off drops only the functional sample: the health
// sample stays usable for routing and the gauge series stays exposed.
func TestChecker_FunctionalProbe_OffKeepsHealthLatency(t *testing.T) {
	t.Parallel()

	srv := slowServer(t)
	reg := newRegistryWithConfig(t, config.ModelConfig{Name: "lat-keep-model", Provider: "openai", BaseURL: srv.URL})
	c := health.NewChecker(reg, cfg(true, false, true), newLogger())

	c.RunHealthPassForTest()
	c.RunFunctionalPassForTest()

	m, _ := reg.Entry("lat-keep-model")
	m.FunctionalProbe = boolPtr(false)
	reg.ReplaceModel("lat-keep-model", m)
	c.RunFunctionalPassForTest()

	mh, ok := c.GetHealth("lat-keep-model")
	if !ok {
		t.Fatal("no health result")
	}
	if mh.LatencyMs <= 0 {
		t.Errorf("LatencyMs = %d, want the health sample to remain", mh.LatencyMs)
	}
	if !latencyGaugeExists(t, "lat-keep-model") {
		t.Error("latency gauge series missing, want it kept")
	}
}

// TestChecker_FunctionalProbe_OffDeletesLatencyGauge verifies that a target
// left without any latency sample loses its gauge series.
func TestChecker_FunctionalProbe_OffDeletesLatencyGauge(t *testing.T) {
	t.Parallel()

	srv := slowServer(t)
	reg := newRegistryWithConfig(t, config.ModelConfig{Name: "lat-gauge-model", Provider: "openai", BaseURL: srv.URL})
	c := health.NewChecker(reg, cfg(false, false, true), newLogger())

	c.RunFunctionalPassForTest()
	if !latencyGaugeExists(t, "lat-gauge-model") {
		t.Fatal("latency gauge series missing after a functional probe")
	}

	m, _ := reg.Entry("lat-gauge-model")
	m.FunctionalProbe = boolPtr(false)
	reg.ReplaceModel("lat-gauge-model", m)
	c.RunFunctionalPassForTest()

	if mh, _ := c.GetHealth("lat-gauge-model"); mh.LatencyMs != 0 {
		t.Errorf("LatencyMs = %d, want 0", mh.LatencyMs)
	}
	if latencyGaugeExists(t, "lat-gauge-model") {
		t.Error("latency gauge series still exposed after the sample was dropped")
	}
}
