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

	"github.com/prometheus/client_golang/prometheus"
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
	ul := usage.NewLogger(database, config.UsageConfig{BufferSize: 16, FlushInterval: 20 * time.Millisecond}, log, nil)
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

// dumpTable returns every cell of a known table as one string.
func dumpTable(t *testing.T, d *sql.DB, table string) string {
	t.Helper()
	var query string
	switch table {
	case "pii_usage_hourly":
		query = "SELECT * FROM pii_usage_hourly"
	case "usage_events":
		query = "SELECT * FROM usage_events"
	case "usage_hourly":
		query = "SELECT * FROM usage_hourly"
	default:
		t.Fatalf("dumpTable: unknown table %q", table)
	}
	rows, err := d.QueryContext(context.Background(), query)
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

// TestPIIStats_TokenInputCountedAsBlocked checks a refused token id request is
// counted as blocked and writes no detection counts. It does not run in
// parallel: the counter is process wide.
func TestPIIStats_TokenInputCountedAsBlocked(t *testing.T) {
	rig := newStatsRig(t, globalPolicy(false), []piipolicy.Entry{entry("o1", "", piipolicy.Policy{Enabled: policyBoolPtr(true)}, 1)})
	key := rig.key(t, "o1", "")

	before := blockedCount(t)
	status, body := rig.post(t, "/v1/embeddings", `{"model":"ext-model","input":[9906,1917]}`, key)
	if status != http.StatusBadRequest || errorCode(t, body) != "token_input_not_anonymizable" {
		t.Fatalf("status = %d body %s, want 400 token_input_not_anonymizable", status, body)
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

// post sends body to path with key and returns the status and response body.
func (r *statsRig) post(t *testing.T, path, body, key string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := r.app.Test(req, testTimeout)
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// useModels replaces the registry of the rig with entries built from cfgs.
func (r *statsRig) useModels(t *testing.T, cfgs ...config.ModelConfig) {
	t.Helper()
	reg, err := NewRegistry(cfgs)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	r.h.Registry = reg
}

// upstreamServer answers every request with status, content type and body.
func upstreamServer(t *testing.T, status int, contentType, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

const (
	sseChunk = "data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":null}]}\n\n" +
		"data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5,\"total_tokens\":15}}\n\n"
	sseDone = "data: [DONE]\n\n"
)

func piiTrue() *bool { v := true; return &v }

func chatModelCfg(name, url string) config.ModelConfig {
	return config.ModelConfig{Name: name, Provider: "openai", BaseURL: url, PIIFilter: piiTrue()}
}

func piiOrgPolicy() []piipolicy.Entry {
	return []piipolicy.Entry{entry("o1", "", piipolicy.Policy{Enabled: policyBoolPtr(true)}, 1)}
}

func metricDelta(vec *prometheus.CounterVec, label string) func() float64 {
	before := testutil.ToFloat64(vec.WithLabelValues(label))
	return func() float64 { return testutil.ToFloat64(vec.WithLabelValues(label)) - before }
}

// TestPIIStats_WildcardModelStoredByEntryName checks the requested model id of
// a wildcard entry never reaches pii_usage_hourly or the stats groups.
func TestPIIStats_WildcardModelStoredByEntryName(t *testing.T) {
	rig := newStatsRig(t, globalPolicy(false), piiOrgPolicy())
	srv := upstreamServer(t, 200, "application/json", okChatResponse)
	cfg := chatModelCfg("gpt-*", srv.URL)
	cfg.Match = "prefix"
	rig.useModels(t, cfg)

	const requested = "gpt-leak@example.com"
	status, body := rig.post(t, "/v1/chat/completions", chatBody(requested, "mail "+piiTestEmail), rig.key(t, "o1", ""))
	if status != 200 {
		t.Fatalf("status = %d: %s", status, body)
	}
	rig.logger.Stop()
	dump := dumpTable(t, rig.database.SQL(), "pii_usage_hourly")
	if strings.Contains(dump, "leak") || !strings.Contains(dump, "gpt-*") {
		t.Errorf("pii_usage_hourly = %q, want the entry name and no requested id", dump)
	}
	totals, _, err := rig.database.PIIUsageStats(context.Background(),
		db.PIIUsageFilter{OrgID: "o1", From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour)}, db.PIIGroupModel)
	if err != nil || len(totals) != 1 || totals[0].Key != "gpt-*" {
		t.Errorf("model groups = %+v, %v", totals, err)
	}
}

// TestPIIStats_StoredCountsRule pins which responses store counts: 2xx and
// complete only. Prometheus counts every forwarded request.
func TestPIIStats_StoredCountsRule(t *testing.T) {
	const content = "mail " + piiTestEmail + " and " + piiTestEmail
	tests := []struct {
		name       string
		status     int
		ctype      string
		body       string
		stream     bool
		path       string
		cfg        func(url string) config.ModelConfig
		reqBody    string
		wantStored int
	}{
		{name: "buffered 2xx", status: 200, ctype: "application/json", body: okChatResponse, wantStored: 2},
		{name: "buffered 5xx", status: 500, ctype: "application/json", body: `{"error":"x"}`, wantStored: 0},
		{name: "streaming 2xx", status: 200, ctype: "text/event-stream", body: sseChunk + sseDone, stream: true, wantStored: 2},
		{name: "streaming truncated", status: 200, ctype: "text/event-stream", body: sseChunk, stream: true, wantStored: 0},
		{name: "streaming 5xx", status: 500, ctype: "text/event-stream", body: sseChunk + sseDone, stream: true, wantStored: 0},
		{
			name: "count_tokens 2xx", status: 200, ctype: "application/json", body: `{"input_tokens":5}`, wantStored: 2,
			path: "/v1/messages/count_tokens",
			cfg: func(url string) config.ModelConfig {
				return config.ModelConfig{Name: "ext-model", Provider: "anthropic", BaseURL: url, PIIFilter: piiTrue()}
			},
			reqBody: `{"model":"ext-model","messages":[{"role":"user","content":"` + content + `"}]}`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rig := newStatsRig(t, globalPolicy(false), piiOrgPolicy())
			srv := upstreamServer(t, tc.status, tc.ctype, tc.body)
			cfg := chatModelCfg("ext-model", srv.URL)
			if tc.cfg != nil {
				cfg = tc.cfg(srv.URL)
			}
			rig.useModels(t, cfg)
			path, reqBody := tc.path, tc.reqBody
			if path == "" {
				path = "/v1/chat/completions"
				reqBody = fmt.Sprintf(`{"model":"ext-model","stream":%t,"messages":[{"role":"user","content":%q}]}`, tc.stream, content)
			}
			masked := metricDelta(metrics.PIIRequestsTotal, "masked")
			detections := metricDelta(metrics.PIIDetectionsTotal, "EMAIL")

			rig.post(t, path, reqBody, rig.key(t, "o1", ""))
			if tc.stream {
				// The stream writer logs after the response ended.
				rig.waitForUsageEvent(t)
			}

			if got := rig.piiCounts(t)["EMAIL"]; got != tc.wantStored {
				t.Errorf("stored EMAIL = %d, want %d", got, tc.wantStored)
			}
			if masked() != 1 || detections() != 2 {
				t.Errorf("prometheus masked %v detections %v, want 1 and 2 (every forwarded request)", masked(), detections())
			}
		})
	}
}

// TestPIIStats_CleanRequest checks a forwarded request with nothing to replace
// counts as clean and stores nothing.
func TestPIIStats_CleanRequest(t *testing.T) {
	rig := newStatsRig(t, globalPolicy(false), piiOrgPolicy())
	clean := metricDelta(metrics.PIIRequestsTotal, "clean")
	masked := metricDelta(metrics.PIIRequestsTotal, "masked")

	rig.send(t, rig.key(t, "o1", ""), "hello there")

	if clean() != 1 || masked() != 0 {
		t.Errorf("clean %v masked %v, want 1 and 0", clean(), masked())
	}
	if got := rig.piiCounts(t); len(got) != 0 {
		t.Errorf("stored counts = %v, want none", got)
	}
}

// TestPIIStats_DroppedParamNotCounted checks a detection that only sits in a
// field removed by drop_params after anonymization is not counted.
func TestPIIStats_DroppedParamNotCounted(t *testing.T) {
	rig := newStatsRig(t, globalPolicy(false), piiOrgPolicy())
	srv := upstreamServer(t, 200, "application/json", okChatResponse)
	cfg := chatModelCfg("ext-model", srv.URL)
	cfg.DropParams = []string{"stop"}
	rig.useModels(t, cfg)
	masked := metricDelta(metrics.PIIRequestsTotal, "masked")
	clean := metricDelta(metrics.PIIRequestsTotal, "clean")

	body := fmt.Sprintf(`{"model":"ext-model","stop":[%q],"messages":[{"role":"user","content":"hello"}]}`, piiTestEmail)
	if status, resp := rig.post(t, "/v1/chat/completions", body, rig.key(t, "o1", "")); status != 200 {
		t.Fatalf("status = %d: %s", status, resp)
	}
	if masked() != 0 || clean() != 1 {
		t.Errorf("masked %v clean %v, want 0 and 1", masked(), clean())
	}
	if got := rig.piiCounts(t); len(got) != 0 {
		t.Errorf("stored counts = %v, want none", got)
	}
}

// waitForUsageEvent waits until a usage event of the request has been stored.
func (r *statsRig) waitForUsageEvent(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var n int
		if err := r.database.SQL().QueryRowContext(context.Background(), "SELECT COUNT(*) FROM usage_events").Scan(&n); err != nil {
			t.Fatalf("count usage_events: %v", err)
		}
		if n > 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("no usage event was stored")
}
