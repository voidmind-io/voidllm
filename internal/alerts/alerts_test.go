package alerts_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/voidmind-io/voidllm/internal/alerts"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/jsonx"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/money"
	"github.com/voidmind-io/voidllm/internal/ratelimit"
	"github.com/voidmind-io/voidllm/pkg/crypto"
)

var testKey = []byte("0123456789abcdef0123456789abcdef")

// fakeCounter is a budget counter with fixed usage per scope key.
type fakeCounter struct {
	mu    sync.Mutex
	usage map[string]ratelimit.WindowUsage
}

func newFakeCounter() *fakeCounter {
	return &fakeCounter{usage: map[string]ratelimit.WindowUsage{}}
}

func (f *fakeCounter) set(scopeKey string, u ratelimit.WindowUsage) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.usage[scopeKey] = u
}

func (f *fakeCounter) Check(context.Context, ratelimit.Scopes, ratelimit.ScopeLimits) error {
	return nil
}
func (f *fakeCounter) Add(context.Context, ratelimit.Scopes, ratelimit.Usage) {}
func (f *fakeCounter) EvictStale()                                            {}
func (f *fakeCounter) Snapshot(_ context.Context, keys []string) (map[string]ratelimit.WindowUsage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]ratelimit.WindowUsage{}
	for _, k := range keys {
		out[k] = f.usage[k]
	}
	return out, nil
}

// receiver is an httptest destination recording every request.
type receiver struct {
	srv      *httptest.Server
	mu       sync.Mutex
	bodies   [][]byte
	headers  []http.Header
	statuses []int // status per request index; last repeats
	count    atomic.Int32
}

func newReceiver(t *testing.T, statuses ...int) *receiver {
	t.Helper()
	r := &receiver{statuses: statuses}
	if len(statuses) == 0 {
		r.statuses = []int{200}
	}
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		idx := len(r.bodies)
		r.bodies = append(r.bodies, b)
		r.headers = append(r.headers, req.Header.Clone())
		st := r.statuses[min(idx, len(r.statuses)-1)]
		r.mu.Unlock()
		r.count.Add(1)
		w.WriteHeader(st)
	}))
	t.Cleanup(r.srv.Close)
	return r
}

func (r *receiver) waitCount(t *testing.T, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for int(r.count.Load()) < n {
		if time.Now().After(deadline) {
			t.Fatalf("receiver got %d requests, want %d", r.count.Load(), n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (r *receiver) body(i int) []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.bodies[i]
}

type fixture struct {
	t       *testing.T
	db      *db.DB
	org     *db.Org
	counter *fakeCounter
	now     time.Time
	nowMu   sync.Mutex
	svc     *alerts.Service
}

func (f *fixture) clock() time.Time {
	f.nowMu.Lock()
	defer f.nowMu.Unlock()
	return f.now
}

func (f *fixture) setNow(t time.Time) {
	f.nowMu.Lock()
	defer f.nowMu.Unlock()
	f.now = t
}

func openDB(t *testing.T) *db.DB {
	t.Helper()
	name := strings.NewReplacer("/", "_", " ", "_", "#", "_").Replace(t.Name())
	d, err := db.Open(context.Background(), config.DatabaseConfig{
		Driver: "sqlite", DSN: "file:" + name + "?mode=memory&cache=private",
		MaxOpenConns: 1, MaxIdleConns: 1, ConnMaxLifetime: time.Minute,
	})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if err := db.RunMigrations(context.Background(), d.SQL(), db.SQLiteDialect{}, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return d
}

func newFixture(t *testing.T, orgParams db.CreateOrgParams, licensed bool) *fixture {
	t.Helper()
	f := &fixture{t: t, db: openDB(t), counter: newFakeCounter(), now: time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)}
	orgParams.Name, orgParams.Slug = "Acme", "acme"
	org, err := f.db.CreateOrg(context.Background(), orgParams)
	if err != nil {
		t.Fatalf("create org: %v", err)
	}
	f.org = org
	f.svc = f.newService(licensed, alerts.NewSender(true))
	t.Cleanup(f.svc.Stop)
	return f
}

func (f *fixture) newService(licensed bool, sender *alerts.Sender) *alerts.Service {
	svc := alerts.New(alerts.Config{
		Store: f.db, Counter: f.counter, License: license.NewHolder(license.Verify("", licensed)),
		EncryptionKey: testKey, Sender: sender, Currency: "EUR",
		Log:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		Clock: f.clock, Backoff: []time.Duration{time.Millisecond, time.Millisecond},
	})
	svc.Start()
	return svc
}

// addChannel creates a channel pointing at url.
func (f *fixture) addChannel(kind, url string, thresholds []int, scopes []string) (db.BudgetAlertChannel, string) {
	f.t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		f.t.Fatalf("uuid: %v", err)
	}
	urlEnc, err := crypto.EncryptString(url, testKey, alerts.URLAAD(f.org.ID, id.String()))
	if err != nil {
		f.t.Fatalf("encrypt: %v", err)
	}
	secret, secretEnc := "", ""
	if kind == alerts.KindWebhook {
		secret = "whsec_test"
		secretEnc, err = crypto.EncryptString(secret, testKey, alerts.SecretAAD(f.org.ID, id.String()))
		if err != nil {
			f.t.Fatalf("encrypt: %v", err)
		}
	}
	ch, err := f.db.CreateBudgetAlertChannel(context.Background(), f.org.ID, db.BudgetAlertChannelParams{
		ID: id.String(), Name: "chan", Kind: kind, URLEnc: urlEnc, SigningSecretEnc: secretEnc,
		Thresholds: thresholds, Scopes: scopes, Enabled: true,
	})
	if err != nil {
		f.t.Fatalf("create channel: %v", err)
	}
	return *ch, secret
}

func (f *fixture) events() []db.BudgetAlertEvent {
	f.t.Helper()
	ev, err := f.db.ListBudgetAlertEvents(context.Background(), f.org.ID, 100)
	if err != nil {
		f.t.Fatalf("list events: %v", err)
	}
	return ev
}

// waitStatus waits until every event has left the pending state.
func (f *fixture) waitSettled(want int) []db.BudgetAlertEvent {
	f.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		ev := f.events()
		settled := len(ev) == want
		for _, e := range ev {
			if e.Status == db.BudgetAlertStatusPending {
				settled = false
			}
		}
		if settled {
			return ev
		}
		if time.Now().After(deadline) {
			f.t.Fatalf("events did not settle: %+v", ev)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func orgUsage(tokens int64) ratelimit.WindowUsage {
	return ratelimit.WindowUsage{Daily: ratelimit.Usage{Tokens: tokens}, Monthly: ratelimit.Usage{Tokens: tokens}}
}

func (f *fixture) evaluate() {
	f.svc.Evaluate(context.Background())
}

func decode(t *testing.T, b []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := jsonx.Unmarshal(b, &m); err != nil {
		t.Fatalf("decode %s: %v", b, err)
	}
	return m
}

func TestEvaluateThresholdsDedupeAndWindows(t *testing.T) {
	t.Parallel()
	f := newFixture(t, db.CreateOrgParams{DailyTokenLimit: 100}, true)
	rcv := newReceiver(t)
	f.addChannel(alerts.KindWebhook, rcv.srv.URL, []int{50, 80, 100}, nil)

	// Below every threshold: nothing.
	f.counter.set("org:"+f.org.ID, orgUsage(40))
	f.evaluate()
	if got := len(f.events()); got != 0 {
		t.Fatalf("events at 40%% = %d, want 0", got)
	}

	// 85 percent crosses 50 and 80.
	f.counter.set("org:"+f.org.ID, orgUsage(85))
	f.evaluate()
	rcv.waitCount(t, 2)
	f.waitSettled(2)

	// Same usage again: no new claim, no new delivery.
	f.evaluate()
	f.evaluate()
	if got := len(f.events()); got != 2 {
		t.Errorf("events after re-evaluate = %d, want 2", got)
	}

	// 100 percent adds exactly one more.
	f.counter.set("org:"+f.org.ID, orgUsage(100))
	f.evaluate()
	rcv.waitCount(t, 3)
	ev := f.waitSettled(3)
	for _, e := range ev {
		if e.Status != db.BudgetAlertStatusSent || e.Attempts != 1 || e.ScopeName != "Acme" {
			t.Errorf("event = %+v", e)
		}
	}

	// Next UTC day is a new window: the thresholds fire again.
	f.setNow(time.Date(2026, 12, 4, 0, 5, 0, 0, time.UTC))
	f.evaluate()
	rcv.waitCount(t, 6)
	f.waitSettled(6)

	// Payload content: metadata only, matches the contract.
	var found bool
	for i := 0; i < 6; i++ {
		p := decode(t, rcv.body(i))
		if p["threshold"].(float64) == 80 && p["resets_at"] == "2026-12-05T00:00:00Z" {
			found = true
			if p["event"] != "budget.threshold_reached" || p["test"] != false || p["scope"] != "org" ||
				p["scope_id"] != f.org.ID || p["metric"] != "tokens" || p["window"] != "daily" ||
				p["limit"] != "100" || p["used"] != "100" || p["percent"].(float64) != 100 {
				t.Errorf("payload = %v", p)
			}
			if _, ok := p["currency"]; ok {
				t.Errorf("token payload has currency")
			}
			if org := p["org"].(map[string]any); org["id"] != f.org.ID || org["name"] != "Acme" {
				t.Errorf("org = %v", org)
			}
		}
	}
	if !found {
		t.Errorf("no day-two payload for threshold 80 found")
	}
}

func TestEvaluateMonthlyCostIncludesCurrency(t *testing.T) {
	t.Parallel()
	f := newFixture(t, db.CreateOrgParams{MonthlyCostLimit: money.Micros(10_000_000)}, true)
	rcv := newReceiver(t)
	f.addChannel(alerts.KindWebhook, rcv.srv.URL, []int{80}, nil)

	// 9 units of a 10 unit budget, in nano-units.
	f.counter.set("org:"+f.org.ID, ratelimit.WindowUsage{Monthly: ratelimit.Usage{CostNanos: 9_000_000_000}})
	f.evaluate()
	rcv.waitCount(t, 1)
	f.waitSettled(1)

	p := decode(t, rcv.body(0))
	if p["metric"] != "cost" || p["window"] != "monthly" || p["currency"] != "EUR" ||
		p["limit"] != "10.00" || p["used"] != "9.00" || p["resets_at"] != "2027-01-01T00:00:00Z" {
		t.Errorf("payload = %v", p)
	}
}

func TestEvaluateScopeFilter(t *testing.T) {
	t.Parallel()
	f := newFixture(t, db.CreateOrgParams{DailyTokenLimit: 100}, true)
	rcvTeam := newReceiver(t)
	rcvOrg := newReceiver(t)
	f.addChannel(alerts.KindWebhook, rcvTeam.srv.URL, []int{80}, []string{"team", "key"})
	f.addChannel(alerts.KindWebhook, rcvOrg.srv.URL, []int{80}, []string{"org"})

	f.counter.set("org:"+f.org.ID, orgUsage(90))
	f.evaluate()
	rcvOrg.waitCount(t, 1)
	ev := f.waitSettled(1)
	time.Sleep(50 * time.Millisecond)
	if rcvTeam.count.Load() != 0 {
		t.Errorf("team/key channel received an org alert")
	}
	if ev[0].Scope != "org" {
		t.Errorf("scope = %s", ev[0].Scope)
	}
}

func TestEvaluateSubScopes(t *testing.T) {
	t.Parallel()
	f := newFixture(t, db.CreateOrgParams{}, true)
	team, err := f.db.CreateTeam(context.Background(), db.CreateTeamParams{OrgID: f.org.ID, Name: "Platform", Slug: "platform", DailyTokenLimit: 1000})
	if err != nil {
		t.Fatalf("create team: %v", err)
	}
	rcv := newReceiver(t)
	f.addChannel(alerts.KindSlack, rcv.srv.URL, []int{80}, []string{"team"})

	f.counter.set("team:"+team.ID, orgUsage(900))
	f.evaluate()
	rcv.waitCount(t, 1)
	ev := f.waitSettled(1)
	if ev[0].Scope != "team" || ev[0].ScopeID != team.ID || ev[0].ScopeName != "Platform" {
		t.Errorf("event = %+v", ev[0])
	}
	if !strings.Contains(string(rcv.body(0)), "Platform") || !strings.Contains(string(rcv.body(0)), "blocks") {
		t.Errorf("slack body = %s", rcv.body(0))
	}
}

func TestEvaluateRequiresLicense(t *testing.T) {
	t.Parallel()
	f := newFixture(t, db.CreateOrgParams{DailyTokenLimit: 100}, false)
	rcv := newReceiver(t)
	f.addChannel(alerts.KindWebhook, rcv.srv.URL, []int{50}, nil)
	f.counter.set("org:"+f.org.ID, orgUsage(99))
	f.evaluate()
	time.Sleep(50 * time.Millisecond)
	if len(f.events()) != 0 || rcv.count.Load() != 0 {
		t.Errorf("unlicensed evaluation produced events or requests")
	}
}

func TestEvaluateDisabledChannelIgnored(t *testing.T) {
	t.Parallel()
	f := newFixture(t, db.CreateOrgParams{DailyTokenLimit: 100}, true)
	rcv := newReceiver(t)
	ch, _ := f.addChannel(alerts.KindWebhook, rcv.srv.URL, []int{50}, nil)
	if _, err := f.db.UpdateBudgetAlertChannel(context.Background(), f.org.ID, ch.ID, db.BudgetAlertChannelParams{
		Name: ch.Name, URLEnc: ch.URLEnc, SigningSecretEnc: ch.SigningSecretEnc, Thresholds: ch.Thresholds, Enabled: false,
	}); err != nil {
		t.Fatalf("disable: %v", err)
	}
	f.counter.set("org:"+f.org.ID, orgUsage(99))
	f.evaluate()
	time.Sleep(50 * time.Millisecond)
	if len(f.events()) != 0 {
		t.Errorf("disabled channel produced events")
	}
}

func TestTwoInstancesDeliverOnce(t *testing.T) {
	t.Parallel()
	f := newFixture(t, db.CreateOrgParams{DailyTokenLimit: 100}, true)
	other := f.newService(true, alerts.NewSender(true))
	t.Cleanup(other.Stop)
	rcv := newReceiver(t)
	f.addChannel(alerts.KindWebhook, rcv.srv.URL, []int{80}, nil)
	f.counter.set("org:"+f.org.ID, orgUsage(90))

	var wg sync.WaitGroup
	for _, s := range []*alerts.Service{f.svc, other} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.Evaluate(context.Background())
		}()
	}
	wg.Wait()
	rcv.waitCount(t, 1)
	f.waitSettled(1)
	time.Sleep(50 * time.Millisecond)
	if got := rcv.count.Load(); got != 1 {
		t.Errorf("deliveries = %d, want exactly 1", got)
	}
}

func TestDeliverySignature(t *testing.T) {
	t.Parallel()
	f := newFixture(t, db.CreateOrgParams{DailyTokenLimit: 100}, true)
	rcv := newReceiver(t)
	_, secret := f.addChannel(alerts.KindWebhook, rcv.srv.URL, []int{50}, nil)
	f.counter.set("org:"+f.org.ID, orgUsage(60))
	f.evaluate()
	rcv.waitCount(t, 1)
	f.waitSettled(1)

	rcv.mu.Lock()
	hdr := rcv.headers[0]
	rcv.mu.Unlock()
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(rcv.body(0))
	want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if got := hdr.Get("X-VoidLLM-Signature"); got != want {
		t.Errorf("signature = %q, want %q", got, want)
	}
	if hdr.Get("X-VoidLLM-Timestamp") == "" || hdr.Get("Content-Type") != "application/json" {
		t.Errorf("headers = %v", hdr)
	}
	if got := alerts.Sign(secret, rcv.body(0)); got != want {
		t.Errorf("Sign = %q, want %q", got, want)
	}
}

func TestSlackAndTeamsAreNotSigned(t *testing.T) {
	t.Parallel()
	f := newFixture(t, db.CreateOrgParams{DailyTokenLimit: 100}, true)
	rcv := newReceiver(t)
	f.addChannel(alerts.KindTeams, rcv.srv.URL, []int{50}, nil)
	f.counter.set("org:"+f.org.ID, orgUsage(60))
	f.evaluate()
	rcv.waitCount(t, 1)
	f.waitSettled(1)
	rcv.mu.Lock()
	defer rcv.mu.Unlock()
	if rcv.headers[0].Get("X-VoidLLM-Signature") != "" {
		t.Errorf("teams request carries a signature")
	}
}

func TestDeliveryRetries(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name         string
		statuses     []int
		wantStatus   string
		wantAttempts int
		wantCode     string
		wantRequests int
	}{
		{"succeeds after two 5xx", []int{500, 503, 200}, db.BudgetAlertStatusSent, 3, "", 3},
		{"gives up after three 5xx", []int{500}, db.BudgetAlertStatusFailed, 3, alerts.CodeHTTP5xx, 3},
		{"does not retry 4xx", []int{400}, db.BudgetAlertStatusFailed, 1, alerts.CodeHTTP4xx, 1},
		{"retries 429", []int{429, 200}, db.BudgetAlertStatusSent, 2, "", 2},
		{"does not follow redirects", []int{302}, db.BudgetAlertStatusFailed, 1, alerts.CodeHTTP3xx, 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, db.CreateOrgParams{DailyTokenLimit: 100}, true)
			rcv := newReceiver(t, tc.statuses...)
			f.addChannel(alerts.KindWebhook, rcv.srv.URL, []int{50}, nil)
			f.counter.set("org:"+f.org.ID, orgUsage(60))
			f.evaluate()
			ev := f.waitSettled(1)
			if ev[0].Status != tc.wantStatus || ev[0].Attempts != tc.wantAttempts || ev[0].LastErrorCode != tc.wantCode {
				t.Errorf("event = status %s attempts %d code %q", ev[0].Status, ev[0].Attempts, ev[0].LastErrorCode)
			}
			if int(rcv.count.Load()) != tc.wantRequests {
				t.Errorf("requests = %d, want %d", rcv.count.Load(), tc.wantRequests)
			}
			if tc.wantStatus == db.BudgetAlertStatusSent && ev[0].SentAt == "" {
				t.Errorf("sent event has no sent_at")
			}
		})
	}
}

func TestDeliveryBlockedDestination(t *testing.T) {
	t.Parallel()
	f := newFixture(t, db.CreateOrgParams{DailyTokenLimit: 100}, true)
	guarded := f.newService(true, alerts.NewSender(false))
	t.Cleanup(guarded.Stop)
	rcv := newReceiver(t)
	f.addChannel(alerts.KindWebhook, rcv.srv.URL, []int{50}, nil)
	f.counter.set("org:"+f.org.ID, orgUsage(60))
	// Replace the permissive service with a guarded one: stop the default so
	// only the guarded sender evaluates.
	f.svc.Stop()
	guarded.Evaluate(context.Background())
	ev := f.waitSettled(1)
	if ev[0].Status != db.BudgetAlertStatusFailed || ev[0].LastErrorCode != alerts.CodeBlocked || ev[0].Attempts != 1 {
		t.Errorf("event = %+v", ev[0])
	}
	if rcv.count.Load() != 0 {
		t.Errorf("blocked destination was contacted")
	}
}

func TestSenderTimeoutAndNetworkCodes(t *testing.T) {
	t.Parallel()
	s := alerts.NewSender(true)
	res := s.Send(context.Background(), alerts.KindSlack, "http://127.0.0.1:1/x", "", []byte("{}"))
	if res.OK || res.ErrorCode != alerts.CodeNetwork || !res.Retryable {
		t.Errorf("refused connection result = %+v", res)
	}
	res = s.Send(context.Background(), alerts.KindSlack, "://bad", "", []byte("{}"))
	if res.ErrorCode != alerts.CodeInvalidURL {
		t.Errorf("invalid url result = %+v", res)
	}

	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	}))
	defer slow.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	res = s.Send(ctx, alerts.KindSlack, slow.URL, "", []byte("{}"))
	if res.ErrorCode != alerts.CodeTimeout {
		t.Errorf("timeout result = %+v", res)
	}
}

func TestStopMarksInFlightAlertFailed(t *testing.T) {
	t.Parallel()
	f := newFixture(t, db.CreateOrgParams{DailyTokenLimit: 100}, true)
	started := make(chan struct{}, 1)
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case started <- struct{}{}:
		default:
		}
		<-r.Context().Done()
	}))
	defer slow.Close()
	f.addChannel(alerts.KindWebhook, slow.URL, []int{50}, nil)
	f.counter.set("org:"+f.org.ID, orgUsage(60))
	f.evaluate()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("delivery did not start")
	}

	done := make(chan struct{})
	go func() {
		f.svc.Stop()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Stop did not return")
	}
	ev := f.events()
	if len(ev) != 1 || ev[0].Status != db.BudgetAlertStatusFailed || ev[0].LastErrorCode != alerts.CodeShutdown {
		t.Errorf("events = %+v", ev)
	}

	// Tick and Stop are safe after Stop.
	f.svc.Tick()
	f.svc.Stop()
}

func TestBuildBodyShapes(t *testing.T) {
	t.Parallel()
	p := alerts.Payload{
		Event: alerts.EventThresholdReached, Test: true, Org: alerts.OrgRef{ID: "o1", Name: "Acme <&>"},
		Scope: "key", ScopeID: "k1", ScopeName: "ci", Metric: "cost", Window: "monthly",
		Threshold: 80, Percent: 82.5, Used: "8.25", Limit: "10.00", Currency: "EUR",
		ResetsAt: "2027-01-01T00:00:00Z", SentAt: "2026-12-03T10:00:00Z",
	}

	hook, err := alerts.BuildBody(alerts.KindWebhook, p)
	if err != nil {
		t.Fatalf("webhook: %v", err)
	}
	m := decode(t, hook)
	for _, k := range []string{"event", "test", "org", "scope", "scope_id", "scope_name", "metric", "window",
		"threshold", "percent", "used", "limit", "currency", "resets_at", "sent_at"} {
		if _, ok := m[k]; !ok {
			t.Errorf("webhook payload lacks %q", k)
		}
	}
	if m["test"] != true {
		t.Errorf("test flag = %v", m["test"])
	}

	slack, err := alerts.BuildBody(alerts.KindSlack, p)
	if err != nil {
		t.Fatalf("slack: %v", err)
	}
	sm := decode(t, slack)
	text, _ := sm["text"].(string)
	if !strings.HasPrefix(text, "[Test] ") || !strings.Contains(text, "80%") {
		t.Errorf("slack text = %q", text)
	}
	if blocks, ok := sm["blocks"].([]any); !ok || len(blocks) == 0 {
		t.Errorf("slack blocks = %v", sm["blocks"])
	}
	if strings.Contains(string(slack), "Acme <&>") {
		t.Errorf("slack markup not escaped: %s", slack)
	}

	teams, err := alerts.BuildBody(alerts.KindTeams, p)
	if err != nil {
		t.Fatalf("teams: %v", err)
	}
	tm := decode(t, teams)
	if tm["type"] != "message" {
		t.Errorf("teams type = %v", tm["type"])
	}
	att := tm["attachments"].([]any)[0].(map[string]any)
	if att["contentType"] != "application/vnd.microsoft.card.adaptive" {
		t.Errorf("contentType = %v", att["contentType"])
	}
	card := att["content"].(map[string]any)
	if card["type"] != "AdaptiveCard" || card["version"] == "" || len(card["body"].([]any)) == 0 {
		t.Errorf("card = %v", card)
	}

	if _, err := alerts.BuildBody("sms", p); err == nil {
		t.Errorf("unknown kind did not fail")
	}
}

func TestNewSigningSecret(t *testing.T) {
	t.Parallel()
	a, err := alerts.NewSigningSecret()
	if err != nil {
		t.Fatalf("NewSigningSecret: %v", err)
	}
	b, _ := alerts.NewSigningSecret()
	if !strings.HasPrefix(a, "whsec_") || len(a) != len("whsec_")+64 || a == b {
		t.Errorf("secrets = %q %q", a, b)
	}
}
