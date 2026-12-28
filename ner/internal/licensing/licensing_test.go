// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package licensing

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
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
	// batches are the calls of SetSettings.
	batches []map[string]string
	// keepKey drops later single writes of the license key, as a data
	// directory that stopped accepting writes would lose them.
	keepKey bool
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
	if m.keepKey && k == keySetting {
		return errors.New("read-only")
	}
	m.values[k] = v
	if k == "heartbeat_last_sent" && v != "" {
		select {
		case m.handled <- struct{}{}:
		default:
		}
	}
	return nil
}

func (m *memory) SetSettings(_ context.Context, values map[string]string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.batches = append(m.batches, maps.Clone(values))
	maps.Copy(m.values, values)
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

func (m *memory) CompareAndSwapSetting(ctx context.Context, k, old, v string) (bool, error) {
	if m.get(k) != old {
		return false, nil
	}
	return true, m.SetSetting(ctx, k, v)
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
	pro        = []string{license.FeatureCostReports, license.FeaturePIIGovernance, "custom_roles"}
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
	key := sign.key("a", time.Hour, enterprise)
	f := start(t, srv, newMemory(), key, func(c *Config) { c.CheckInterval = 10 * time.Millisecond })
	if !f.lic.Entitled() {
		t.Fatal("must be entitled before the expiry")
	}
	lic, err := license.ValidateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	licensetest.Expire(t, lic, time.Now().Add(-time.Second))
	f.lic.holder.Store(lic)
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

	// The server answers the next check with a key of the same trial.
	fresh := sign.key("trial-1", 720*time.Hour, enterprise, func(c *license.LicenseClaims) { c.Trial = true })
	srv := newServer(t, map[string]string{"status": "active", "key": fresh})
	for range len(store.handled) {
		<-store.handled
	}
	again := start(t, srv, store, key)
	if again.lic.Entitled() {
		t.Fatal("revoked trial came back after a restart")
	}
	store.wait(t)
	if again.lic.Entitled() || store.get("license_jwt") == fresh {
		t.Errorf("a refresh brought the ended trial back: %s", again.logs)
	}
}

func TestReplacedKeyDoesNotComeBack(t *testing.T) {
	sign := newSigner(t)
	old := sign.key("old", 720*time.Hour, enterprise)
	replacement := sign.key("new", 240*time.Hour, enterprise)
	store := newMemory()
	start(t, newServer(t, active()), store, old).lic.Close()
	if store.get("license_jwt") != old {
		t.Fatal("the key in force is not stored")
	}
	// A heartbeat went out moments ago: the new key must not wait for it.
	if err := store.SetSetting(context.Background(), "heartbeat_last_sent", time.Now().UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	srv := newServer(t, active())
	f := start(t, srv, store, replacement)
	if store.get("license_jwt") != replacement {
		t.Error("the replacement is not stored")
	}
	if got := srv.next(t).Key; got != replacement {
		t.Error("another key was presented")
	}
	f.lic.Close()

	// The configuration is removed: the replacement stays, not the old one.
	srv = newServer(t, active())
	start(t, srv, store, "").lic.Close()
	if store.get("license_jwt") != replacement {
		t.Error("the replaced key came back")
	}
}

func TestMalformedConfiguredKey(t *testing.T) {
	sign := newSigner(t)
	stored := sign.key("a", 720*time.Hour, enterprise)
	store := newMemory()
	if err := store.SetSetting(context.Background(), "license_jwt", stored); err != nil {
		t.Fatal(err)
	}
	srv := newServer(t, active())
	f := start(t, srv, store, "not-a-license")
	if f.lic.Entitled() {
		t.Error("a stored key took the place of a malformed one")
	}
	if !strings.Contains(f.logs.String(), `"level":"ERROR"`) || !strings.Contains(f.logs.String(), "not a valid key") {
		t.Errorf("log = %s", f.logs)
	}
	f.lic.Close()
	if store.get("license_jwt") != stored || len(srv.requests) != 0 {
		t.Error("the stored key was changed or sent")
	}
}

// file stands in for the license file.
type file struct {
	mu      sync.Mutex
	content string
	err     error
	reads   chan struct{}
}

func (f *file) read() (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	select {
	case f.reads <- struct{}{}:
	default:
	}
	return f.content, f.err
}

// settle changes the file and waits until the change was dealt with: the
// second read after it starts only when the first was processed.
func (f *file) settle(t *testing.T, content string, err error) {
	t.Helper()
	f.mu.Lock()
	f.content, f.err = content, err
	for len(f.reads) > 0 {
		<-f.reads
	}
	f.mu.Unlock()
	for range 2 {
		select {
		case <-f.reads:
		case <-time.After(wait):
			t.Fatal("the license file is not read again")
		}
	}
}

func TestChangedLicenseFile(t *testing.T) {
	sign := newSigner(t)
	valid := sign.key("a", 720*time.Hour, enterprise)
	olderOfSame := sign.key("a", 240*time.Hour, pro, func(c *license.LicenseClaims) {
		c.IssuedAt = jwt.NewNumericDate(time.Now().Add(-time.Hour))
	})
	other := sign.key("b", 240*time.Hour, pro)

	disk := &file{err: errors.New("no such file"), reads: make(chan struct{}, 1)}
	store := newMemory()
	srv := newServer(t, active())
	f := start(t, srv, store, "", func(c *Config) { c.Reload, c.CheckInterval = disk.read, 2*time.Millisecond })
	disk.settle(t, "", errors.New("no such file"))
	if f.lic.Entitled() {
		t.Fatal("entitled without a key")
	}

	disk.settle(t, valid, nil)
	if !f.lic.Entitled() || store.get("license_jwt") != valid {
		t.Fatalf("the new key is not in force: %s", f.logs)
	}
	if got := srv.next(t).Key; got != valid {
		t.Error("the new key was not presented")
	}

	// Being written, emptied or gone: the license stays.
	for name, state := range map[string]struct {
		content string
		err     error
	}{
		"half written": {valid[:len(valid)/2], nil},
		"empty":        {"", nil},
		"gone":         {"", errors.New("gone")},
	} {
		disk.settle(t, state.content, state.err)
		if !f.lic.Entitled() || store.get("license_jwt") != valid {
			t.Fatalf("%s: the license was lost: %s", name, f.logs)
		}
	}

	// The rules of the start apply: an older key of the same license loses,
	// a key of another license wins.
	disk.settle(t, olderOfSame, nil)
	if !f.lic.Entitled() || store.get("license_jwt") != valid {
		t.Errorf("an older key replaced a newer one of the same license: %s", f.logs)
	}
	disk.settle(t, other, nil)
	if f.lic.Entitled() || store.get("license_jwt") != other {
		t.Errorf("the other license is not in force: %s", f.logs)
	}
}

// A renewal that could not be stored is still the key in force: a changed file
// is compared with it, not with the older stored one.
func TestRenewedKeyIsNotOverwritten(t *testing.T) {
	sign := newSigner(t)
	old := sign.key("a", time.Hour, enterprise)
	between := sign.key("a", 2*time.Hour, enterprise)
	renewed := sign.key("a", 720*time.Hour, enterprise)

	disk := &file{content: old, reads: make(chan struct{}, 1)}
	store := newMemory()
	store.keepKey = true
	f := start(t, newServer(t, map[string]string{"status": "active", "key": renewed}), store, old,
		func(c *Config) { c.Reload, c.CheckInterval = disk.read, 2*time.Millisecond })
	// Logged once the renewal is in force; without a write the heartbeat is
	// not recorded as sent.
	f.logs.await(t, "license refreshed")
	if f.lic.holder.Key() != renewed {
		t.Fatalf("not renewed: %s", f.logs)
	}
	disk.settle(t, between, nil)
	if f.lic.holder.Key() != renewed {
		t.Errorf("the renewed key was overwritten: %s", f.logs)
	}
}

func TestChangedFileDoesNotReviveEndedTrial(t *testing.T) {
	sign := newSigner(t)
	trial := func(c *license.LicenseClaims) { c.Trial = true }
	key := sign.key("trial-1", 240*time.Hour, enterprise, trial)
	later := sign.key("trial-1", 720*time.Hour, enterprise, trial)

	disk := &file{content: key, reads: make(chan struct{}, 1)}
	store := newMemory()
	f := start(t, newServer(t, map[string]string{"status": "revoked"}), store, key,
		func(c *Config) { c.Reload, c.CheckInterval = disk.read, 2*time.Millisecond })
	store.wait(t)
	disk.settle(t, later, nil)
	if f.lic.holder.Key() != later {
		t.Fatalf("the later key was not taken: %s", f.logs)
	}
	if f.lic.Entitled() {
		t.Errorf("the ended trial came back: %s", f.logs)
	}
}

// A new key and the cleared heartbeat timestamp are one write, so neither can
// be left behind without the other.
func TestRememberIsOneWrite(t *testing.T) {
	store := newMemory()
	if err := remember(context.Background(), store, "k"); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{keySetting: "k", lastSentSetting: ""}
	if len(store.batches) != 1 || !maps.Equal(store.batches[0], want) {
		t.Errorf("writes = %v", store.batches)
	}
}

func TestChoose(t *testing.T) {
	sign := newSigner(t)
	early := sign.key("a", time.Hour, enterprise)
	late := sign.key("a", 2*time.Hour, enterprise)
	other := sign.key("b", time.Minute, enterprise)
	expired := sign.key("b", -time.Hour, enterprise)
	wrongIssuer := sign.key("a", 9*time.Hour, enterprise, func(c *license.LicenseClaims) { c.Issuer = "else" })
	issued := func(at time.Duration) func(*license.LicenseClaims) {
		return func(c *license.LicenseClaims) { c.IssuedAt = jwt.NewNumericDate(time.Now().Add(at)) }
	}
	// A reissue with other features and the same or an earlier expiry.
	first := sign.key("c", 2*time.Hour, enterprise, issued(-time.Hour))
	reissue := sign.key("c", time.Hour, pro, issued(0))
	undated := sign.key("c", 3*time.Hour, enterprise, func(c *license.LicenseClaims) { c.IssuedAt = nil })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	for name, tc := range map[string]struct{ configured, stored, want string }{
		"same license, stored is newer":     {early, late, late},
		"reissued, stored is later":         {first, reissue, reissue},
		"reissued, configured is later":     {reissue, first, reissue},
		"no issue time, expiry decides":     {reissue, undated, undated},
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
