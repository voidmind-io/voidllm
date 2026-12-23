package proxy

// pii_ner_test.go drives the proxy with the model based PII detector against
// a fake helper process (internal/pii/ner/testdata/fakehelper): the helper is
// built in TestMain and speaks the /v1/detect contract on a Unix socket.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/voidmind-io/voidllm/internal/pii"
	"github.com/voidmind-io/voidllm/internal/pii/ner"
	"github.com/voidmind-io/voidllm/internal/pii/ner/nertest"
)

// fakeHelperBin is the fake helper binary built for this package's tests.
var fakeHelperBin string

func TestMain(m *testing.M) {
	os.Exit(runTests(m))
}

func runTests(m *testing.M) int {
	dir, err := os.MkdirTemp("", "proxy-ner-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "tempdir:", err)
		return 1
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			fmt.Fprintln(os.Stderr, "cleanup:", err)
		}
	}()
	fakeHelperBin, err = nertest.BuildFakeHelper(dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return m.Run()
}

// nerHarness is a started fake helper with a detection service.
type nerHarness struct {
	model *nertest.Model
	sup   *ner.Supervisor
	svc   *ner.Service
}

// startNER starts the fake helper. timeout is the detection deadline.
func startNER(t *testing.T, timeout time.Duration, setup func(m *nertest.Model)) *nerHarness {
	t.Helper()
	m := nertest.NewModel(t)
	m.SetNames(t, "PERSON\tFrieda Quast\t0.95")
	if setup != nil {
		setup(m)
	}
	short, err := os.MkdirTemp("", "pn")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(short); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	})
	labels := []string{"PERSON", "ORG", "LOCATION", "ADDRESS"}
	sup := ner.NewSupervisor(ner.SupervisorOptions{
		Binary:        fakeHelperBin,
		ModelDir:      m.Dir,
		ModelKind:     "tokcls",
		SocketDir:     filepath.Join(short, "s"),
		Labels:        labels,
		MinScore:      0.5,
		StartTimeout:  5 * time.Second,
		StopGrace:     2 * time.Second,
		ProbeInterval: 100 * time.Millisecond,
		BackoffMin:    50 * time.Millisecond,
		BackoffMax:    200 * time.Millisecond,
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := sup.Start(context.Background()); err != nil {
		t.Fatalf("start fake helper: %v", err)
	}
	cache := ner.NewCache([]byte("proxy-test-cache-secret-32-bytes"), ner.CacheOptions{TTL: time.Minute, MaxEntries: 100})
	svc := ner.NewService(sup, ner.ServiceOptions{Timeout: timeout, Cache: cache})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := svc.Close(ctx); err != nil {
			t.Errorf("close service: %v", err)
		}
	})
	return &nerHarness{model: m, sup: sup, svc: svc}
}

// nerHandler returns a proxy handler whose PII engine uses the helper.
func nerHandler(t *testing.T, h *nerHarness, reg *Registry) *ProxyHandler {
	t.Helper()
	d, err := pii.NewRegexDetector(pii.DefaultPatterns())
	if err != nil {
		t.Fatalf("NewRegexDetector: %v", err)
	}
	engine := pii.NewEngine(piiTestSecret, []pii.Detector{d}).WithModel(h.svc, pii.ModelOptions{})
	ph := NewProxyHandler(reg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ph.PIIEngine = engine
	return ph
}

// echoUpstream records the bodies it receives and answers with a fixed reply.
func echoUpstream(t *testing.T) (*httptest.Server, *atomic.Int32, *atomic.Value) {
	t.Helper()
	var calls atomic.Int32
	var last atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		b, _ := io.ReadAll(r.Body)
		last.Store(string(b))
		pseudo := nerPseudonymPattern.FindString(string(b))
		w.Header().Set("Content-Type", "application/json")
		if _, err := fmt.Fprintf(w, `{"id":"c","object":"chat.completion","choices":[{"message":{"role":"assistant","content":%q}}]}`, "Hallo "+pseudo); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &calls, &last
}

// nerPseudonymPattern matches the pseudonym of a name.
var nerPseudonymPattern = regexp.MustCompile(`PII_NM_[0-9a-f]{24}`)

// doChat posts one chat request for ext-model and returns the status and body.
func doChat(t *testing.T, app *fiber.App, content string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(chatBody("ext-model", content)))
	req.Header.Set("Content-Type", "application/json")
	resp, err := app.Test(req, testTimeout)
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer closeBody(t, resp.Body)
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	return resp.StatusCode, string(b)
}

// requireUnavailable checks the fail-closed answer: 503, the fixed code and
// message, and no content in the body.
func requireUnavailable(t *testing.T, status int, body string) {
	t.Helper()
	if status != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503; body %s", status, body)
	}
	var env struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &env); err != nil {
		t.Fatalf("decode error body: %v: %s", err, body)
	}
	if env.Error.Code != "pii_detector_unavailable" || env.Error.Message != piiDetectorUnavailableMessage {
		t.Errorf("error = %+v", env.Error)
	}
	if strings.Contains(body, "Frieda") || strings.Contains(body, "Quast") {
		t.Errorf("error body holds request content: %s", body)
	}
}

func TestPIINER_NameIsReplacedAndRestored(t *testing.T) {
	h := startNER(t, 3*time.Second, nil)
	upstream, calls, last := echoUpstream(t)
	app := testApp(t, nerHandler(t, h, piiRegistryExternal(t, upstream.URL)))

	status, body := doChat(t, app, "Hallo, ich bin Frieda Quast.")
	if status != http.StatusOK {
		t.Fatalf("status = %d: %s", status, body)
	}
	sent, _ := last.Load().(string)
	if strings.Contains(sent, "Frieda") || strings.Contains(sent, "Quast") {
		t.Errorf("SECURITY: upstream received the name: %s", sent)
	}
	if !nerPseudonymPattern.MatchString(sent) {
		t.Errorf("upstream body holds no name pseudonym: %s", sent)
	}
	if got := extractContentFromResponse(t, []byte(body)); !strings.Contains(got, "Frieda Quast") {
		t.Errorf("client response not restored: %q", got)
	}
	if calls.Load() != 1 {
		t.Errorf("upstream calls = %d", calls.Load())
	}
}

func TestPIINER_SecondRequestChecksOnlyNewMessages(t *testing.T) {
	h := startNER(t, 3*time.Second, nil)
	upstream, _, _ := echoUpstream(t)
	app := testApp(t, nerHandler(t, h, piiRegistryExternal(t, upstream.URL)))

	if status, body := doChat(t, app, "Hallo, ich bin Frieda Quast."); status != http.StatusOK {
		t.Fatalf("status = %d: %s", status, body)
	}
	first := h.model.TextsSent(t)
	if first != 1 {
		t.Fatalf("first request sent %d texts, want 1", first)
	}
	if status, body := doChat(t, app, "Hallo, ich bin Frieda Quast."); status != http.StatusOK {
		t.Fatalf("status = %d: %s", status, body)
	}
	if got := h.model.TextsSent(t); got != first {
		t.Errorf("an unchanged text was sent to the helper again (%d texts in total)", got)
	}
}

func TestPIINER_HelperDownFailsClosed(t *testing.T) {
	h := startNER(t, 2*time.Second, nil)
	upstream, calls, _ := echoUpstream(t)
	app := testApp(t, nerHandler(t, h, piiRegistryExternal(t, upstream.URL)))

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := h.sup.Stop(ctx); err != nil {
		t.Fatalf("stop helper: %v", err)
	}
	status, body := doChat(t, app, "Hallo, ich bin Frieda Quast.")
	requireUnavailable(t, status, body)
	if calls.Load() != 0 {
		t.Error("SECURITY: a request reached the upstream while the detector was down")
	}
	if h.svc.Ready(context.Background()) {
		t.Error("Ready = true while the helper is down")
	}
}

// A helper that stays busy is waited for until the detector deadline; the
// request is refused then and nothing is forwarded.
func TestPIINER_BusyHelperFailsClosed(t *testing.T) {
	h := startNER(t, 2*time.Second, nil)
	h.model.SetMode(t, "busy")
	upstream, calls, _ := echoUpstream(t)
	app := testApp(t, nerHandler(t, h, piiRegistryExternal(t, upstream.URL)))

	status, body := doChat(t, app, "Hallo, ich bin Frieda Quast.")
	requireUnavailable(t, status, body)
	if calls.Load() != 0 {
		t.Error("SECURITY: a request reached the upstream while the detector was busy")
	}
	if n := h.model.Calls(t); n < 2 {
		t.Errorf("the helper was asked %d times, want a wait with repeated requests", n)
	}
}

func TestPIINER_SlowHelperFailsClosed(t *testing.T) {
	h := startNER(t, 300*time.Millisecond, nil)
	// The helper answers far later than app.Test waits, so a response at all
	// shows that the detector deadline bounded the request.
	h.model.SetMode(t, "slow:10m")
	upstream, calls, _ := echoUpstream(t)
	app := testApp(t, nerHandler(t, h, piiRegistryExternal(t, upstream.URL)))

	status, body := doChat(t, app, "Hallo, ich bin Frieda Quast.")
	requireUnavailable(t, status, body)
	if calls.Load() != 0 {
		t.Error("SECURITY: a request reached the upstream after a detector timeout")
	}
}

func TestPIINER_CrashFailsClosedThenRecovers(t *testing.T) {
	h := startNER(t, 2*time.Second, nil)
	h.model.SetMode(t, "crash")
	upstream, calls, last := echoUpstream(t)
	app := testApp(t, nerHandler(t, h, piiRegistryExternal(t, upstream.URL)))

	status, body := doChat(t, app, "Hallo, ich bin Frieda Quast.")
	requireUnavailable(t, status, body)
	if calls.Load() != 0 {
		t.Error("SECURITY: a request reached the upstream while the helper crashed")
	}
	deadline := time.Now().Add(5 * time.Second)
	for h.model.Starts(t) < 2 || !h.svc.Ready(context.Background()) {
		if time.Now().After(deadline) {
			t.Fatalf("helper not restarted (starts %d)", h.model.Starts(t))
		}
		time.Sleep(20 * time.Millisecond)
	}
	status, body = doChat(t, app, "Hallo, ich bin Frieda Quast.")
	if status != http.StatusOK {
		t.Fatalf("status after restart = %d: %s", status, body)
	}
	if sent, _ := last.Load().(string); strings.Contains(sent, "Frieda") {
		t.Errorf("SECURITY: upstream received the name after restart: %s", sent)
	}
}

func TestPIINER_InvalidSpansFailClosed(t *testing.T) {
	for _, kind := range []string{"index", "negindex", "range", "empty", "rune", "label", "score", "lowscore", "toomany", "json", "model"} {
		t.Run(kind, func(t *testing.T) {
			h := startNER(t, 2*time.Second, nil)
			h.model.SetMode(t, "invalid:"+kind)
			upstream, calls, _ := echoUpstream(t)
			app := testApp(t, nerHandler(t, h, piiRegistryExternal(t, upstream.URL)))

			// Starts with a multi-byte character so the "rune" case cuts it.
			status, body := doChat(t, app, "Über Frieda Quast gibt es nichts zu sagen.")
			requireUnavailable(t, status, body)
			if calls.Load() != 0 {
				t.Error("SECURITY: a request reached the upstream after an invalid detector response")
			}
		})
	}
}

func TestPIINER_HelperErrorStatusFailsClosed(t *testing.T) {
	h := startNER(t, 2*time.Second, nil)
	h.model.SetMode(t, "status500")
	upstream, calls, _ := echoUpstream(t)
	app := testApp(t, nerHandler(t, h, piiRegistryExternal(t, upstream.URL)))
	status, body := doChat(t, app, "Hallo, ich bin Frieda Quast.")
	requireUnavailable(t, status, body)
	if calls.Load() != 0 {
		t.Error("a request reached the upstream")
	}
}

func TestPIINER_PrivateModelNeedsNoDetector(t *testing.T) {
	h := startNER(t, 2*time.Second, nil)
	upstream, calls, last := echoUpstream(t)
	app := testApp(t, nerHandler(t, h, piiRegistryInternal(t, upstream.URL)))

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := h.sup.Stop(ctx); err != nil {
		t.Fatalf("stop helper: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(chatBody("int-model", "Hallo, ich bin Frieda Quast.")))
	req.Header.Set("Content-Type", "application/json")
	resp, err := app.Test(req, testTimeout)
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer closeBody(t, resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if sent, _ := last.Load().(string); !strings.Contains(sent, "Frieda Quast") || calls.Load() != 1 {
		t.Errorf("a hop without anonymization must pass the body through unchanged: %q", sent)
	}
}

func TestPIINER_NativeMessagesAndResponses(t *testing.T) {
	h := startNER(t, 3*time.Second, nil)
	var calls atomic.Int32
	var last atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		b, _ := io.ReadAll(r.Body)
		last.Store(string(b))
		w.Header().Set("Content-Type", "application/json")
		if _, err := fmt.Fprint(w, `{"id":"x","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"model":"m","usage":{"input_tokens":1,"output_tokens":1}}`); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	t.Cleanup(upstream.Close)
	m := &Model{Name: "ext-model", Provider: "anthropic", Type: "chat", BaseURL: upstream.URL, APIKey: "k"}
	reg := &Registry{models: map[string]*Model{"ext-model": m}, aliases: make(map[string]string)}
	reg.rebuildSorted()
	app := testApp(t, nerHandler(t, h, reg))

	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"ext-model","max_tokens":10,"messages":[{"role":"user","content":"Ich bin Frieda Quast."}]}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := app.Test(req, testTimeout)
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer closeBody(t, resp.Body)
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d: %s", resp.StatusCode, b)
	}
	if sent, _ := last.Load().(string); strings.Contains(sent, "Frieda") || !nerPseudonymPattern.MatchString(sent) {
		t.Errorf("native Messages body not anonymized: %s", sent)
	}

	// Helper gone: the native endpoint fails closed too, with the Anthropic envelope.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := h.sup.Stop(ctx); err != nil {
		t.Fatalf("stop helper: %v", err)
	}
	before := calls.Load()
	req = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"ext-model","max_tokens":10,"messages":[{"role":"user","content":"Ich bin Frieda Quast."}]}`))
	req.Header.Set("Content-Type", "application/json")
	resp2, err := app.Test(req, testTimeout)
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer closeBody(t, resp2.Body)
	if resp2.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("native status = %d, want 503", resp2.StatusCode)
	}
	if calls.Load() != before {
		t.Error("SECURITY: a native request reached the upstream while the detector was down")
	}
}

// closeBody closes a response body and reports a failure.
func closeBody(t *testing.T, c io.Closer) {
	t.Helper()
	if err := c.Close(); err != nil {
		t.Errorf("close body: %v", err)
	}
}
