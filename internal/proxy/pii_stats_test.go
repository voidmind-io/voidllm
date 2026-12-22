package proxy

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/metrics"
	"github.com/voidmind-io/voidllm/internal/piipolicy"
	"github.com/voidmind-io/voidllm/internal/usage"
)

// statsRig wraps a policyRig with a real usage logger on SQLite and a log
// buffer that captures everything the handler and the logger write.
type statsRig struct {
	*policyRig
	database *db.DB
	logs     *bytes.Buffer
	logger   *usage.Logger
}

func newStatsRig(t *testing.T, global piipolicy.Global, entries []piipolicy.Entry) *statsRig {
	t.Helper()
	rig := newPolicyRig(t, global, proLicense(), entries)
	database := openCostFormulaDB(t)
	logs := &bytes.Buffer{}
	log := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	ul := usage.NewLogger(database, config.UsageConfig{BufferSize: 16, FlushInterval: time.Hour}, log, nil)
	ul.Start()
	rig.h.UsageLogger = ul
	rig.h.Log = log
	return &statsRig{policyRig: rig, database: database, logs: logs, logger: ul}
}

// piiCounts flushes the usage logger and returns the detection counts per type.
func (r *statsRig) piiCounts(t *testing.T) map[string]int {
	t.Helper()
	r.logger.Stop()
	rows, err := r.database.SQL().QueryContext(context.Background(),
		"SELECT pii_type, SUM(detection_count) FROM pii_usage_hourly GROUP BY pii_type")
	if err != nil {
		t.Fatalf("query pii_usage_hourly: %v", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]int{}
	for rows.Next() {
		var typ string
		var n int
		if err := rows.Scan(&typ, &n); err != nil {
			t.Fatalf("scan: %v", err)
		}
		out[typ] = n
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	return out
}

// dumpTable returns every cell of a table as one string.
func dumpTable(t *testing.T, d *sql.DB, table string) string {
	t.Helper()
	rows, err := d.QueryContext(context.Background(), "SELECT * FROM "+table)
	if err != nil {
		t.Fatalf("dump %s: %v", table, err)
	}
	defer func() { _ = rows.Close() }()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatalf("columns: %v", err)
	}
	var sb strings.Builder
	for rows.Next() {
		cells := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range cells {
			ptrs[i] = &cells[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatalf("scan %s: %v", table, err)
		}
		for _, c := range cells {
			fmt.Fprintf(&sb, "%v|", c)
		}
		sb.WriteString("\n")
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows %s: %v", table, err)
	}
	return sb.String()
}

var piiAnyPseudonym = regexp.MustCompile(`PII_[A-Z]+_[0-9a-f]{24}`)

// TestPIIStats_PrivacyEndToEnd sends known PII values through the proxy under
// an org policy and checks that the statistics, the usage events, the logs and
// the metrics hold counts only: no original value and no pseudonym.
func TestPIIStats_PrivacyEndToEnd(t *testing.T) {
	entries := []piipolicy.Entry{entry("o1", "", piipolicy.Policy{
		Enabled:    policyBoolPtr(true),
		AlwaysMask: []piipolicy.Term{{Term: "Projekt Falke", Type: piipolicy.TypeCustom}},
	}, 1)}
	rig := newStatsRig(t, globalPolicy(false), entries)
	key := rig.key(t, "o1", "t1")

	const iban = "DE89370400440532013000"
	originals := []string{piiTestEmail, iban, "Projekt Falke"}
	content := "mail " + piiTestEmail + " and again " + piiTestEmail + ", iban " + iban + ", status of Projekt Falke"
	sent := rig.send(t, key, content)

	pseudonyms := piiAnyPseudonym.FindAllString(sent, -1)
	if len(pseudonyms) != 4 {
		t.Fatalf("upstream body holds %d pseudonyms, want 4: %s", len(pseudonyms), sent)
	}
	for _, o := range originals {
		if strings.Contains(sent, o) {
			t.Fatalf("original %q reached the upstream: %s", o, sent)
		}
	}

	got := rig.piiCounts(t)
	if got["EMAIL"] != 2 || got["IBAN"] != 1 || got["CUSTOM"] != 1 || len(got) != 3 {
		t.Errorf("counts = %v, want EMAIL 2, IBAN 1, CUSTOM 1", got)
	}

	metricsRec := httptest.NewRecorder()
	promhttp.Handler().ServeHTTP(metricsRec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	metricsText := metricsRec.Body.String()
	if !strings.Contains(metricsText, `voidllm_pii_detections_total{type="EMAIL"}`) ||
		!strings.Contains(metricsText, `voidllm_pii_requests_total{result="masked"}`) {
		t.Errorf("metrics lack the PII counters")
	}

	surfaces := map[string]string{
		"pii_usage_hourly": dumpTable(t, rig.database.SQL(), "pii_usage_hourly"),
		"usage_events":     dumpTable(t, rig.database.SQL(), "usage_events"),
		"usage_hourly":     dumpTable(t, rig.database.SQL(), "usage_hourly"),
		"logs":             rig.logs.String(),
		"metrics":          metricsText,
	}
	if surfaces["pii_usage_hourly"] == "" || surfaces["usage_events"] == "" {
		t.Fatal("expected stored rows")
	}
	for name, text := range surfaces {
		for _, secret := range append(append([]string{}, originals...), pseudonyms...) {
			if strings.Contains(text, secret) {
				t.Errorf("%s contains %q", name, secret)
			}
		}
		if strings.Contains(strings.ToLower(text), "falke") || strings.Contains(text, "piitest") {
			t.Errorf("%s contains a fragment of the request", name)
		}
	}
}

// TestPIIStats_CountingRuleAcrossHops pins the rule for requests that try more
// than one hop: anonymization runs once and every anonymizing hop is sent that
// one body, so the counts are the counts of that body, recorded once, and only
// when the hop that answered received the anonymized body.
func TestPIIStats_CountingRuleAcrossHops(t *testing.T) {
	const content = "mail " + piiTestEmail + " and " + piiTestEmail

	tests := []struct {
		name         string
		fallbackPriv bool
		wantEmail    int
	}{
		{name: "anonymizing fallback answers: counted once, not per hop", fallbackPriv: false, wantEmail: 2},
		{name: "private fallback answers with the original: nothing counted", fallbackPriv: true, wantEmail: 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			failing, _, failCalls := captureUpstream(t, http.StatusServiceUnavailable, `{"error":"down"}`, map[string]string{"Content-Type": "application/json"})
			ok, _, okCalls := captureUpstream(t, http.StatusOK, okChatResponse, map[string]string{"Content-Type": "application/json"})

			primary := &Model{Name: "ext-model", Provider: "openai", Type: "chat", BaseURL: failing.URL, APIKey: "k1", FallbackModelName: "fb-model"}
			fallback := &Model{Name: "fb-model", Provider: "openai", Type: "chat", BaseURL: ok.URL, APIKey: "k2", destPrivate: tc.fallbackPriv}
			rig := newStatsRig(t, globalPolicy(false), []piipolicy.Entry{entry("o1", "", piipolicy.Policy{Enabled: policyBoolPtr(true)}, 1)})
			rig.h.Registry = &Registry{models: map[string]*Model{"ext-model": primary, "fb-model": fallback}, aliases: map[string]string{}}
			rig.h.Registry.rebuildSorted()
			rig.h.FallbackMaxDepth = 1

			rig.send(t, rig.key(t, "o1", ""), content)
			if *failCalls != 1 || *okCalls != 1 {
				t.Fatalf("calls primary %d, fallback %d, want 1 and 1", *failCalls, *okCalls)
			}
			got := rig.piiCounts(t)
			if got["EMAIL"] != tc.wantEmail {
				t.Errorf("EMAIL count = %d, want %d (all: %v)", got["EMAIL"], tc.wantEmail, got)
			}
		})
	}
}

// TestPIIStats_BlockedCounted checks a request refused by the PII policy is
// counted as blocked and writes no detection counts.
func TestPIIStats_BlockedCounted(t *testing.T) {
	rig := newStatsRig(t, globalPolicy(false), []piipolicy.Entry{entry("o1", "", piipolicy.Policy{Enabled: policyBoolPtr(true)}, 1)})
	key := rig.key(t, "o1", "")

	before := blockedCount(t)
	// Duplicate JSON keys make the anonymizer fail closed.
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
		strings.NewReader(`{"model":"ext-model","model":"ext-model","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := rig.app.Test(req, testTimeout)
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422: %s", resp.StatusCode, body)
	}
	if got := blockedCount(t) - before; got != 1 {
		t.Errorf("blocked counter rose by %v, want 1", got)
	}
	if got := rig.piiCounts(t); len(got) != 0 {
		t.Errorf("counts = %v, want none", got)
	}
}

// blockedCount reads voidllm_pii_requests_total{result="blocked"}.
func blockedCount(t *testing.T) float64 {
	t.Helper()
	return testutil.ToFloat64(metrics.PIIRequestsTotal.WithLabelValues("blocked"))
}
