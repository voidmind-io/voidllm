package licensing

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/licensetest"
)

// wait bounds every wait for an event. Reaching it is a failure.
const wait = 4 * time.Second

type request struct {
	Key      string `json:"key"`
	Instance string `json:"instance_id"`
	Kind     string `json:"kind"`
	Parent   string `json:"parent_instance_id"`
	agent    string
}

// server is a fake license server.
type server struct {
	*httptest.Server
	requests chan request

	mu     sync.Mutex
	status int
	answer map[string]string
}

func newServer(t *testing.T, answer map[string]string) *server {
	t.Helper()
	s := &server{requests: make(chan request, 1000), status: http.StatusOK, answer: answer}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req request
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		req.agent = r.UserAgent()
		s.mu.Lock()
		status, body := s.status, s.answer
		s.mu.Unlock()
		w.WriteHeader(status)
		if err := json.NewEncoder(w).Encode(body); err != nil {
			t.Error(err)
		}
		select {
		case s.requests <- req:
		default:
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *server) next(t *testing.T) request {
	t.Helper()
	select {
	case r := <-s.requests:
		return r
	case <-time.After(wait):
		t.Fatal("no request to the license server")
		return request{}
	}
}

// memory is a store that reports when a heartbeat was fully processed.
type memory struct {
	mu      sync.Mutex
	values  map[string]string
	handled chan struct{}
}

func newMemory() *memory {
	return &memory{values: map[string]string{}, handled: make(chan struct{}, 1000)}
}

func (m *memory) GetSetting(_ context.Context, k string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.values[k], nil
}

func (m *memory) SetSetting(_ context.Context, k, v string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.values[k] = v
	if k == "heartbeat_last_sent" && v != "" {
		select {
		case m.handled <- struct{}{}:
		default:
		}
	}
	return nil
}

func (m *memory) SetSettingIfNotExists(_ context.Context, k, v string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.values[k]; !ok {
		m.values[k] = v
	}
	return nil
}

func (m *memory) get(k string) string {
	v, _ := m.GetSetting(context.Background(), k)
	return v
}

func (m *memory) wait(t *testing.T) {
	t.Helper()
	select {
	case <-m.handled:
	case <-time.After(wait):
		t.Fatal("heartbeat was not processed")
	}
}

type logBuffer struct {
	mu    sync.Mutex
	b     strings.Builder
	lines chan string
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	select {
	case l.lines <- string(p):
	default:
	}
	return l.b.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func (l *logBuffer) await(t *testing.T, msg string) {
	t.Helper()
	deadline := time.After(wait)
	for {
		select {
		case line := <-l.lines:
			if strings.Contains(line, msg) {
				return
			}
		case <-deadline:
			t.Fatalf("no log line %q in %s", msg, l)
		}
	}
}

// signer issues test licenses that the license package accepts.
type signer struct {
	t    *testing.T
	priv ed25519.PrivateKey
}

func newSigner(t *testing.T) signer {
	t.Helper()
	pub, priv := licensetest.NewTestKeypair(t)
	licensetest.WithTestPublicKey(t, pub)
	return signer{t, priv}
}

var (
	enterprise = []string{license.FeatureSSOOIDC, license.FeatureAuditLogs}
	pro        = []string{license.FeatureCostReports, license.FeaturePIIGovernance, license.FeatureCustomRoles}
)

func (s signer) key(id string, ttl time.Duration, features []string, mod ...func(*license.LicenseClaims)) string {
	s.t.Helper()
	c := licensetest.NewEnterpriseClaims(features)
	c.ID = id
	c.ExpiresAt = jwt.NewNumericDate(time.Now().Add(ttl))
	for _, m := range mod {
		m(&c)
	}
	return licensetest.SignTestJWT(s.t, s.priv, c)
}

type fixture struct {
	lic   *License
	store *memory
	logs  *logBuffer
}

func start(t *testing.T, srv *server, store *memory, key string, mod ...func(*Config)) fixture {
	t.Helper()
	logs := &logBuffer{lines: make(chan string, 1000)}
	cfg := Config{
		Key:             key,
		Store:           store,
		Version:         "9.9.9",
		Log:             slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		ServerURL:       srv.URL,
		InitialDelay:    time.Millisecond,
		ActivationDelay: time.Millisecond,
	}
	for _, m := range mod {
		m(&cfg)
	}
	l, err := Start(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Close)
	t.Cleanup(func() {
		if key != "" && strings.Contains(logs.String(), key) {
			t.Error("the license key was logged")
		}
	})
	return fixture{l, store, logs}
}

func active() map[string]string { return map[string]string{"status": "active"} }

func TestMatrix(t *testing.T) {
	sign := newSigner(t)
	trial := func(c *license.LicenseClaims) { c.Trial, c.InstanceID = true, "0190a000-0000-7000-8000-000000000000" }
	for name, tc := range map[string]struct {
		key      string
		entitled bool
		sent     bool
	}{
		"none":                      {"", false, false},
		"not a license":             {"garbage", false, false},
		"pro":                       {sign.key("a", time.Hour*240, pro), false, true},
		"enterprise":                {sign.key("a", time.Hour*240, enterprise), true, true},
		"service feature only":      {sign.key("a", time.Hour*240, []string{license.FeaturePIINERService}), true, true},
		"trial of another instance": {sign.key("a", time.Hour*240, enterprise, trial), true, true},
		"expired":                   {sign.key("a", -time.Hour, enterprise), false, true},
	} {
		t.Run(name, func(t *testing.T) {
			srv := newServer(t, active())
			f := start(t, srv, newMemory(), tc.key)
			if got := f.lic.Entitled(); got != tc.entitled {
				t.Errorf("entitled = %v", got)
			}
			if f.store.get("instance_id") == "" {
				t.Error("no instance id")
			}
			if !tc.sent {
				f.lic.Close()
				if len(srv.requests) != 0 {
					t.Error("nothing must be sent without a genuine key")
				}
				return
			}
			req := srv.next(t)
			if req.Key != tc.key || req.Kind != "ner-helper" || req.agent != "VoidLLM-NER/9.9.9" || req.Instance != f.store.get("instance_id") {
				t.Errorf("request: kind %q agent %q instance %q", req.Kind, req.agent, req.Instance)
			}
		})
	}
}

func TestParentIsSent(t *testing.T) {
	sign := newSigner(t)
	srv := newServer(t, active())
	const parent = "0190a000-1111-7000-8000-000000000001"
	// A Pro key keeps asking, so a later request is certain to follow.
	f := start(t, srv, newMemory(), sign.key("a", 240*time.Hour, pro), func(c *Config) { c.RetryInterval = 10 * time.Millisecond })
	for _, bad := range []string{"", "nope", "urn:uuid:" + parent, strings.Repeat("z", 36)} {
		f.lic.SetParent(bad)
		if f.lic.Parent() != "" {
			t.Errorf("accepted %q", bad)
		}
	}
	f.lic.SetParent(parent)
	deadline := time.After(wait)
	for {
		select {
		case req := <-srv.requests:
			if req.Parent == parent {
				return
			}
		case <-deadline:
			t.Fatal("the parent instance id was never sent")
		}
	}
}

func TestExpiredKeyIsRenewed(t *testing.T) {
	sign := newSigner(t)
	for name, mod := range map[string]func(*license.LicenseClaims){
		"paid": func(*license.LicenseClaims) {},
		// A trial stays bound to the VoidLLM installation when it is re-signed.
		"bound trial": func(c *license.LicenseClaims) {
			c.Trial, c.InstanceID = true, "0190a000-0000-7000-8000-000000000000"
		},
	} {
		t.Run(name, func(t *testing.T) {
			old := sign.key("a", -time.Hour, enterprise, mod)
			fresh := sign.key("a", 720*time.Hour, enterprise, mod)
			srv := newServer(t, map[string]string{"status": "active", "key": fresh})
			store := newMemory()
			f := start(t, srv, store, old)
			if f.lic.Entitled() {
				t.Fatal("expired key must not entitle")
			}
			store.wait(t)
			if !f.lic.Entitled() || store.get("license_jwt") != fresh {
				t.Fatalf("not renewed: %s", f.logs)
			}
			if strings.Contains(f.logs.String(), fresh) {
				t.Error("the refreshed key was logged")
			}
			f.lic.Close()

			// After a restart the stored key wins over the old configured one.
			again := start(t, newServer(t, active()), store, old)
			if !again.lic.Entitled() {
				t.Error("stored key was not used")
			}
		})
	}
}

func TestKeyNearExpiryIsExtended(t *testing.T) {
	sign := newSigner(t)
	fresh := sign.key("a", 720*time.Hour, enterprise)
	srv := newServer(t, map[string]string{"status": "active", "key": fresh})
	store := newMemory()
	f := start(t, srv, store, sign.key("a", time.Hour, enterprise))
	store.wait(t)
	if store.get("license_jwt") != fresh || !f.lic.Entitled() {
		t.Fatalf("not extended: %s", f.logs)
	}
}

func TestExpiresWhileRunning(t *testing.T) {
	sign := newSigner(t)
	srv := newServer(t, active())
	// Token times have whole seconds, so this expires after one to two.
	expires := time.Now().Add(2 * time.Second).Truncate(time.Second)
	key := sign.key("a", 0, enterprise, func(c *license.LicenseClaims) { c.ExpiresAt = jwt.NewNumericDate(expires) })
	f := start(t, srv, newMemory(), key, func(c *Config) { c.CheckInterval = 10 * time.Millisecond })
	if !f.lic.Entitled() {
		t.Fatal("must be entitled before the expiry")
	}
	f.logs.await(t, "no longer covers this service")
	if f.lic.Entitled() {
		t.Error("still entitled after the expiry")
	}
}

func TestServerNotReachable(t *testing.T) {
	sign := newSigner(t)
	for name, key := range map[string]string{
		"valid key":   sign.key("a", time.Hour, enterprise),
		"expired key": sign.key("a", -time.Hour, enterprise),
	} {
		t.Run(name, func(t *testing.T) {
			srv := newServer(t, active())
			srv.Close()
			f := start(t, srv, newMemory(), key, func(c *Config) { c.RetryInterval = 10 * time.Millisecond })
			f.logs.await(t, "continuing offline")
			if name == "expired key" {
				// Asked again, not only once a day.
				f.logs.await(t, "continuing offline")
			}
			// Offline a key is good until it expires.
			if got := f.lic.Entitled(); got != (name == "valid key") {
				t.Errorf("entitled = %v", got)
			}
			if strings.Contains(f.logs.String(), strings.TrimPrefix(srv.URL, "http://")) {
				t.Error("the transport error was logged")
			}
		})
	}
}

func TestEndedTrialStaysEnded(t *testing.T) {
	sign := newSigner(t)
	key := sign.key("trial-1", 240*time.Hour, enterprise, func(c *license.LicenseClaims) { c.Trial = true })
	store := newMemory()
	f := start(t, newServer(t, map[string]string{"status": "revoked"}), store, key)
	store.wait(t)
	if f.lic.Entitled() {
		t.Fatal("revoked trial still entitles")
	}
	f.lic.Close()
	if start(t, newServer(t, active()), store, key).lic.Entitled() {
		t.Error("revoked trial came back after a restart")
	}
}

func TestChoose(t *testing.T) {
	sign := newSigner(t)
	early := sign.key("a", time.Hour, enterprise)
	late := sign.key("a", 2*time.Hour, enterprise)
	other := sign.key("b", time.Minute, enterprise)
	expired := sign.key("b", -time.Hour, enterprise)
	wrongIssuer := sign.key("a", 9*time.Hour, enterprise, func(c *license.LicenseClaims) { c.Issuer = "else" })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	for name, tc := range map[string]struct{ configured, stored, want string }{
		"same license, stored is newer":     {early, late, late},
		"same license, configured is newer": {late, early, late},
		"another license wins":              {other, late, other},
		"an expired other license wins":     {expired, late, expired},
		"nothing configured":                {"", late, late},
		"nothing stored":                    {early, "", early},
		"broken configured":                 {"x", late, late},
		"broken stored":                     {early, "x", early},
		"foreign issuer":                    {early, wrongIssuer, early},
		"nothing":                           {"", "", ""},
	} {
		if got := choose(context.Background(), tc.configured, tc.stored, log); got != tc.want {
			t.Errorf("%s: wrong key chosen", name)
		}
	}
}
