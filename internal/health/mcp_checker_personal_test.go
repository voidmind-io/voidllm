package health_test

import (
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/voidmind-io/voidllm/internal/health"
	"github.com/voidmind-io/voidllm/internal/mcp"
)

// metricLabelValues returns every label value of every voidllm_mcp_* series
// currently in the default registry, which /metrics serves unauthenticated.
func metricLabelValues(t *testing.T) []string {
	t.Helper()
	families, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	var out []string
	for _, f := range families {
		if !strings.HasPrefix(f.GetName(), "voidllm_mcp_") {
			continue
		}
		for _, m := range f.GetMetric() {
			for _, l := range m.GetLabel() {
				out = append(out, l.GetValue())
			}
		}
	}
	return out
}

func TestMCPHealthChecker_PersonalServersGetNoMetricSeries(t *testing.T) {
	t.Parallel()

	targets := []health.MCPServerTarget{
		{ID: "shared-1", Name: "Shared Display", Alias: "shared-metric-alias", Source: "builtin"},
		{ID: "personal-1", Name: "Secret Personal Name", Alias: "secret-personal-alias", Source: "builtin", Personal: true},
	}
	checker := health.NewMCPHealthChecker(
		func() []health.MCPServerTarget { return targets },
		func(string) (*mcp.HTTPTransport, bool) { return nil, false },
		time.Hour,
		slog.New(slog.NewTextHandler(io.Discard, nil)),
	)
	stop := checker.Start()
	defer stop()

	values := strings.Join(metricLabelValues(t), "|")
	if !strings.Contains(values, "shared-metric-alias") {
		t.Errorf("shared server must keep its series, labels = %s", values)
	}
	for _, secret := range []string{"secret-personal-alias", "Secret Personal Name"} {
		if strings.Contains(values, secret) {
			t.Errorf("personal server leaked %q into /metrics labels", secret)
		}
	}

}
