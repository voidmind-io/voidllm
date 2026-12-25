package health_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/voidmind-io/voidllm/internal/health"
	"github.com/voidmind-io/voidllm/internal/proxy"
)

// hasHealthSeries reports whether Prometheus holds a health series of key.
func hasHealthSeries(t *testing.T, key string) bool {
	t.Helper()
	families, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		t.Fatalf("Gather: %v", err)
	}
	for _, f := range families {
		if f.GetName() != "voidllm_model_health_status" && f.GetName() != "voidllm_model_health_latency_seconds" {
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

func TestChecker_PrunesRemovedTargets(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(srv.Close)

	single := func(name string) proxy.Model {
		return proxy.Model{Name: name, Provider: "openai", BaseURL: srv.URL}
	}
	balanced := func(name string, deployments ...string) proxy.Model {
		m := proxy.Model{Name: name, Strategy: "round-robin"}
		for _, d := range deployments {
			m.Deployments = append(m.Deployments, proxy.Deployment{Name: d, Provider: "openai", BaseURL: srv.URL})
		}
		return m
	}
	reg, err := proxy.NewRegistry(nil)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	reg.ReplaceAll(reg.Version(), []proxy.Model{
		single("prune-kept"), single("prune-gone"), single("prune-split"),
		balanced("prune-multi", "one", "two", ""),
	})
	checker := health.NewChecker(reg, cfg(true, false, false), newLogger())
	checker.RunHealthPassForTest()

	// A deployment can have an empty name.
	all := []string{"prune-kept", "prune-gone", "prune-split", "prune-multi/one", "prune-multi/two", "prune-multi/"}
	for _, key := range all {
		if _, ok := checker.GetHealth(key); !ok || !hasHealthSeries(t, key) {
			t.Fatalf("%s was not probed", key)
		}
	}

	reg.ReplaceAll(reg.Version(), []proxy.Model{
		single("prune-kept"), balanced("prune-split", "a"), balanced("prune-multi", "one", ""),
	})
	checker.RunHealthPassForTest()

	want := map[string]bool{
		"prune-kept": true, "prune-multi/one": true, "prune-multi/": true, "prune-split/a": true,
		"prune-gone": false, "prune-split": false, "prune-multi/two": false,
	}
	for key, present := range want {
		if _, ok := checker.GetHealth(key); ok != present {
			t.Errorf("result of %s present = %v, want %v", key, ok, present)
		}
		if got := hasHealthSeries(t, key); got != present {
			t.Errorf("series of %s present = %v, want %v", key, got, present)
		}
	}
}

// A pass works on the list it took at its start. The probe of one target
// changes a model in the registry while that pass runs.
func TestChecker_NoProbeForRemovedTarget(t *testing.T) {
	t.Parallel()

	// Each change takes the victim target out of the registry; url is where
	// its replacement points to.
	changes := []struct {
		name string
		// deployments says that the targets are deployments of one model.
		deployments bool
		remove      func(reg *proxy.Registry, victim, url string)
	}{
		{"model removed", false, func(reg *proxy.Registry, victim, _ string) {
			reg.RemoveModel(victim)
		}},
		{"model got deployments", false, func(reg *proxy.Registry, victim, url string) {
			reg.AddModel(proxy.Model{Name: victim, Deployments: []proxy.Deployment{
				{Name: "new", Provider: "openai", BaseURL: url},
			}})
		}},
		{"model got a deployment of its own name", false, func(reg *proxy.Registry, victim, url string) {
			reg.AddModel(proxy.Model{Name: victim, Deployments: []proxy.Deployment{
				{Name: victim, Provider: "openai", BaseURL: url},
			}})
		}},
		{"deployment removed", true, func(reg *proxy.Registry, victim, _ string) {
			m, _ := reg.Entry("noprobe-balanced")
			m.Deployments = slices.DeleteFunc(m.Deployments, func(d proxy.Deployment) bool { return d.Name == victim })
			reg.AddModel(m)
		}},
	}
	moments := []struct {
		name string
		// self changes the probed target; otherwise the other one changes.
		self       bool
		wantProbes int32
	}{
		{"before its turn", false, 1},
		{"while probed", true, 2},
	}
	for _, change := range changes {
		for _, moment := range moments {
			t.Run(change.name+" "+moment.name, func(t *testing.T) {
				t.Parallel()

				reg, err := proxy.NewRegistry(nil)
				if err != nil {
					t.Fatalf("NewRegistry: %v", err)
				}
				names := []string{"noprobe-a", "noprobe-b"}
				var probes atomic.Int32
				var urls [2]string
				for i := range names {
					srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
						probes.Add(1)
						victim := names[1-i]
						if moment.self {
							victim = names[i]
						}
						change.remove(reg, victim, urls[i])
					}))
					t.Cleanup(srv.Close)
					urls[i] = srv.URL
				}
				keys := names
				if change.deployments {
					m := proxy.Model{Name: "noprobe-balanced"}
					for i, name := range names {
						m.Deployments = append(m.Deployments,
							proxy.Deployment{Name: name, Provider: "openai", BaseURL: urls[i]})
					}
					reg.AddModel(m)
					keys = []string{"noprobe-balanced/noprobe-a", "noprobe-balanced/noprobe-b"}
				} else {
					for i, name := range names {
						reg.AddModel(proxy.Model{Name: name, Provider: "openai", BaseURL: urls[i]})
					}
				}
				checker := health.NewChecker(reg, cfg(true, false, false), newLogger())
				checker.RunHealthPassForTest()

				if got := probes.Load(); got != moment.wantProbes {
					t.Errorf("probes = %d, want %d", got, moment.wantProbes)
				}
				// Only a target that was probed and left alone has a result.
				stored := 0
				for _, key := range keys {
					if _, ok := checker.GetHealth(key); ok {
						stored++
					}
				}
				want := 0
				if !moment.self {
					want = 1
				}
				if stored != want {
					t.Errorf("stored results = %d, want %d", stored, want)
				}
			})
		}
	}
}
