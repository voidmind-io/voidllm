// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package alerts_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/dbtest"
	"github.com/voidmind-io/voidllm/internal/mcp"

	"github.com/google/uuid"

	"github.com/voidmind-io/voidllm/internal/alerts"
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
	return dbtest.Open(t)
}

func newFixture(t *testing.T, orgParams db.CreateOrgParams, licensed bool) *fixture {
	t.Helper()
	f := newUnstartedFixture(t, orgParams, licensed)
	f.svc.Start()
	return f
}

// newUnstartedFixture builds a fixture whose service is not running yet, so a
// test can prepare database state before the dispatcher sees it.
func newUnstartedFixture(t *testing.T, orgParams db.CreateOrgParams, licensed bool) *fixture {
	t.Helper()
	f := &fixture{t: t, db: openDB(t), counter: newFakeCounter(), now: time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)}
	orgParams.Name, orgParams.Slug = "Acme", "acme"
	org, err := f.db.CreateOrg(context.Background(), orgParams)
	if err != nil {
		t.Fatalf("create org: %v", err)
	}
	f.org = org
	f.svc = f.buildService(licensed, alerts.NewSender(mcp.SSRFPolicy{AllowAll: true}))
	t.Cleanup(f.svc.Stop)
	return f
}

// buildService creates a service with fast polling that is not started.
func (f *fixture) buildService(licensed bool, sender *alerts.Sender) *alerts.Service {
	return alerts.New(alerts.Config{
		Store: f.db, Counter: f.counter, License: license.NewHolder(license.Verify("", licensed)),
		EncryptionKey: testKey, Sender: sender,
		Log:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		Clock: f.clock, Backoff: []time.Duration{time.Millisecond, time.Millisecond},
		PollInterval: 10 * time.Millisecond, ShutdownGrace: 200 * time.Millisecond,
		AllowPrivateDestinations: true,
	})
}

// newService creates and starts an additional service on the same database.
func (f *fixture) newService(licensed bool, sender *alerts.Sender) *alerts.Service {
	svc := f.buildService(licensed, sender)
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
	if p["metric"] != "cost" || p["window"] != "monthly" || p["currency"] != "USD" ||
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
	f := newUnstartedFixture(t, db.CreateOrgParams{DailyTokenLimit: 100}, true)
	rcv := newReceiver(t)
	ch, _ := f.addChannel(alerts.KindWebhook, rcv.srv.URL, []int{50}, nil)
	off := false
	if _, err := f.db.UpdateBudgetAlertChannel(context.Background(), f.org.ID, ch.ID, db.BudgetAlertChannelUpdate{Enabled: &off}); err != nil {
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
	other := f.newService(true, alerts.NewSender(mcp.SSRFPolicy{AllowAll: true}))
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

func TestDeliverySignatureCoversTimestampAndEventID(t *testing.T) {
	t.Parallel()
	f := newFixture(t, db.CreateOrgParams{DailyTokenLimit: 100}, true)
	rcv := newReceiver(t)
	_, secret := f.addChannel(alerts.KindWebhook, rcv.srv.URL, []int{50}, nil)
	f.counter.set("org:"+f.org.ID, orgUsage(60))
	f.evaluate()
	rcv.waitCount(t, 1)
	ev := f.waitSettled(1)

	rcv.mu.Lock()
	hdr := rcv.headers[0]
	rcv.mu.Unlock()
	body := rcv.body(0)
	ts := hdr.Get("X-VoidLLM-Timestamp")
	if n, err := strconv.ParseInt(ts, 10, 64); err != nil || time.Since(time.Unix(n, 0)) > time.Minute {
		t.Errorf("timestamp header = %q", ts)
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(ts + "." + string(body)))
	want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if got := hdr.Get("X-VoidLLM-Signature"); got != want {
		t.Errorf("signature = %q, want %q (HMAC of timestamp.body)", got, want)
	}
	// A body-only signature is not what is sent.
	if hdr.Get("X-VoidLLM-Signature") == alerts.Sign(secret, "", body) {
		t.Errorf("signature does not cover the timestamp")
	}
	if id := decode(t, body)["id"]; id != ev[0].ID || hdr.Get("X-VoidLLM-Event-Id") != ev[0].ID {
		t.Errorf("payload id %v / header %q, want event id %s", id, hdr.Get("X-VoidLLM-Event-Id"), ev[0].ID)
	}
	if hdr.Get("Content-Type") != "application/json" {
		t.Errorf("headers = %v", hdr)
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
	guarded := f.newService(true, alerts.NewSender(mcp.SSRFPolicy{}))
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
	s := alerts.NewSender(mcp.SSRFPolicy{AllowAll: true})
	res := s.Send(context.Background(), alerts.Request{Kind: alerts.KindSlack, URL: "http://127.0.0.1:1/x", Body: []byte("{}")})
	if res.OK || res.ErrorCode != alerts.CodeNetwork || !res.Retryable {
		t.Errorf("refused connection result = %+v", res)
	}
	res = s.Send(context.Background(), alerts.Request{Kind: alerts.KindSlack, URL: "://bad", Body: []byte("{}")})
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
	res = s.Send(ctx, alerts.Request{Kind: alerts.KindSlack, URL: slow.URL, Body: []byte("{}")})
	if res.ErrorCode != alerts.CodeTimeout {
		t.Errorf("timeout result = %+v", res)
	}
}

// leasedAfterStop reads the lease state of the only event.
func (f *fixture) eventRow(t *testing.T) (status string, attempts int, leaseOwner string) {
	t.Helper()
	err := f.db.SQL().QueryRowContext(context.Background(),
		"SELECT status, attempts, lease_owner FROM budget_alert_events").Scan(&status, &attempts, &leaseOwner)
	if err != nil {
		t.Fatalf("event row: %v", err)
	}
	return status, attempts, leaseOwner
}

func TestStopReleasesInFlightAlertWithoutCountingAttempt(t *testing.T) {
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
	status, attempts, owner := f.eventRow(t)
	if status != db.BudgetAlertStatusPending || attempts != 0 || owner != "" {
		t.Errorf("after stop: status %s attempts %d lease owner %q, want pending, 0, released", status, attempts, owner)
	}

	// Another instance picks the released alert up and delivers it.
	rcv := newReceiver(t)
	ch, _ := f.addChannel(alerts.KindWebhook, rcv.srv.URL, []int{99}, nil)
	_, err := f.db.SQL().ExecContext(context.Background(), "UPDATE budget_alert_events SET channel_id = ?", ch.ID)
	if err != nil {
		t.Fatalf("repoint event: %v", err)
	}
	// Retire the slow channel so the evaluator does not claim for it again.
	slowChannels, err := f.db.ListBudgetAlertChannels(context.Background(), f.org.ID)
	if err != nil {
		t.Fatalf("list channels: %v", err)
	}
	for _, c := range slowChannels {
		if c.ID != ch.ID {
			if err := f.db.DeleteBudgetAlertChannel(context.Background(), f.org.ID, c.ID); err != nil {
				t.Fatalf("delete slow channel: %v", err)
			}
		}
	}
	other := f.newService(true, alerts.NewSender(mcp.SSRFPolicy{AllowAll: true}))
	t.Cleanup(other.Stop)
	rcv.waitCount(t, 1)
	f.waitSettled(1)

	// Tick and Stop are safe after Stop.
	f.svc.Tick()
	f.svc.Stop()
}

// TestDeliveryRestatesStoredCurrency delivers an alert that was queued with
// another currency by a version that still had settings.currency.
func TestDeliveryRestatesStoredCurrency(t *testing.T) {
	t.Parallel()
	f := newUnstartedFixture(t, db.CreateOrgParams{MonthlyCostLimit: money.Micros(10_000_000)}, true)
	rcv := newReceiver(t)
	ch, _ := f.addChannel(alerts.KindWebhook, rcv.srv.URL, []int{80}, nil)
	f.queueEvent(t, ch, alerts.Payload{Metric: "cost", Used: "9.00", Limit: "10.00", Currency: "EUR"}, 80)

	f.svc.Start()
	rcv.waitCount(t, 1)
	f.waitSettled(1)

	if p := decode(t, rcv.body(0)); p["currency"] != "USD" {
		t.Errorf("currency = %v, want USD", p["currency"])
	}
}

// manualEvent claims a pending event for ch with a valid payload without
// running the evaluator.
func (f *fixture) manualEvent(t *testing.T, ch db.BudgetAlertChannel, threshold int) *db.BudgetAlertEvent {
	t.Helper()
	return f.queueEvent(t, ch, alerts.Payload{Metric: "tokens", Used: "90", Limit: "100"}, threshold)
}

// queueEvent claims a pending event for ch whose stored payload has the metric,
// amounts and currency of p.
func (f *fixture) queueEvent(t *testing.T, ch db.BudgetAlertChannel, p alerts.Payload, threshold int) *db.BudgetAlertEvent {
	t.Helper()
	id := uuid.NewString()
	p.ID, p.Event, p.Org = id, alerts.EventThresholdReached, alerts.OrgRef{ID: f.org.ID, Name: "Acme"}
	p.Scope, p.ScopeID, p.ScopeName, p.Window = "org", f.org.ID, "Acme", "daily"
	p.Threshold, p.Percent = threshold, 90
	p.ResetsAt, p.SentAt = "2026-12-04T00:00:00Z", "2026-12-03T10:00:00Z"
	raw, err := jsonx.Marshal(p)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	ev := &db.BudgetAlertEvent{
		ID: id, OrgID: f.org.ID, ChannelID: ch.ID, Scope: "org", ScopeID: f.org.ID, ScopeName: "Acme", Metric: p.Metric,
		Window: "daily", WindowStart: time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC), Threshold: threshold,
		Payload: string(raw), NextAttemptAt: f.clock(),
	}
	if ok, err := f.db.ClaimBudgetAlertEvent(context.Background(), ev); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	return ev
}

func TestCrashedHolderIsReplacedOnceItsLeaseExpires(t *testing.T) {
	t.Parallel()
	f := newUnstartedFixture(t, db.CreateOrgParams{DailyTokenLimit: 100}, true)
	rcv := newReceiver(t)
	ch, _ := f.addChannel(alerts.KindWebhook, rcv.srv.URL, []int{50}, nil)
	f.manualEvent(t, ch, 50)

	// A dispatcher leases the alert and then dies without recording anything.
	got, err := f.db.LeaseDueBudgetAlertEvent(context.Background(), "crashed-instance:1", f.clock(), 30*time.Second)
	if err != nil || got == nil {
		t.Fatalf("simulated lease = %v, %v", got, err)
	}

	f.svc.Start()
	time.Sleep(150 * time.Millisecond)
	if rcv.count.Load() != 0 {
		t.Fatalf("an alert under a live lease was delivered by another instance")
	}

	// The lease runs out: the surviving dispatcher takes over.
	f.setNow(f.clock().Add(time.Minute))
	rcv.waitCount(t, 1)
	ev := f.waitSettled(1)
	if ev[0].Status != db.BudgetAlertStatusSent || ev[0].Attempts != 1 {
		t.Errorf("event = %+v", ev[0])
	}
}

func TestPendingAlertSurvivesRestart(t *testing.T) {
	t.Parallel()
	f := newUnstartedFixture(t, db.CreateOrgParams{DailyTokenLimit: 100}, true)
	rcv := newReceiver(t)
	ch, _ := f.addChannel(alerts.KindWebhook, rcv.srv.URL, []int{50}, nil)
	f.manualEvent(t, ch, 50) // claimed by a process that then exited

	f.svc.Start()
	rcv.waitCount(t, 1)
	f.waitSettled(1)
}

func TestAlertForDisabledOrDeletedChannelIsCancelled(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"disabled", "deleted"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f := newUnstartedFixture(t, db.CreateOrgParams{DailyTokenLimit: 100}, true)
			rcv := newReceiver(t)
			ch, _ := f.addChannel(alerts.KindWebhook, rcv.srv.URL, []int{50}, nil)
			f.manualEvent(t, ch, 50)
			if mode == "disabled" {
				off := false
				if _, err := f.db.UpdateBudgetAlertChannel(context.Background(), f.org.ID, ch.ID, db.BudgetAlertChannelUpdate{Enabled: &off}); err != nil {
					t.Fatalf("disable: %v", err)
				}
			} else if err := f.db.DeleteBudgetAlertChannel(context.Background(), f.org.ID, ch.ID); err != nil {
				t.Fatalf("delete: %v", err)
			}

			f.svc.Start()
			ev := f.waitSettled(1)
			if ev[0].Status != db.BudgetAlertStatusCancelled || ev[0].LastErrorCode != alerts.CodeChannelUnavailable || ev[0].Attempts != 0 {
				t.Errorf("event = %+v", ev[0])
			}
			if rcv.count.Load() != 0 {
				t.Errorf("a disabled or deleted channel was contacted")
			}
		})
	}
}

func TestDeliveryUsesCurrentURLAndSecret(t *testing.T) {
	t.Parallel()
	f := newUnstartedFixture(t, db.CreateOrgParams{DailyTokenLimit: 100}, true)
	oldRcv := newReceiver(t)
	newRcv := newReceiver(t)
	ch, _ := f.addChannel(alerts.KindWebhook, oldRcv.srv.URL, []int{50}, nil)
	f.manualEvent(t, ch, 50)

	// The admin points the channel elsewhere and rotates the secret while the
	// alert is waiting.
	urlEnc, err := crypto.EncryptString(newRcv.srv.URL, testKey, alerts.URLAAD(f.org.ID, ch.ID))
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	secretEnc, err := crypto.EncryptString("whsec_rotated", testKey, alerts.SecretAAD(f.org.ID, ch.ID))
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	if _, err := f.db.UpdateBudgetAlertChannel(context.Background(), f.org.ID, ch.ID,
		db.BudgetAlertChannelUpdate{URLEnc: &urlEnc, SigningSecretEnc: &secretEnc}); err != nil {
		t.Fatalf("update: %v", err)
	}

	f.svc.Start()
	newRcv.waitCount(t, 1)
	f.waitSettled(1)
	if oldRcv.count.Load() != 0 {
		t.Errorf("the previous destination received the alert")
	}
	newRcv.mu.Lock()
	hdr := newRcv.headers[0]
	newRcv.mu.Unlock()
	ts := hdr.Get("X-VoidLLM-Timestamp")
	if hdr.Get("X-VoidLLM-Signature") != alerts.Sign("whsec_rotated", ts, newRcv.body(0)) {
		t.Errorf("alert was not signed with the current secret")
	}
}

func TestRetryAfterDelaysRetry(t *testing.T) {
	t.Parallel()
	f := newUnstartedFixture(t, db.CreateOrgParams{DailyTokenLimit: 100}, true)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "30")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	ch, _ := f.addChannel(alerts.KindWebhook, srv.URL, []int{50}, nil)
	f.manualEvent(t, ch, 50)
	f.svc.Start()

	deadline := time.Now().Add(5 * time.Second)
	for calls.Load() < 1 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(150 * time.Millisecond)
	if calls.Load() != 1 {
		t.Fatalf("retry ignored Retry-After: %d calls", calls.Load())
	}
	var next string
	if err := f.db.SQL().QueryRowContext(context.Background(), "SELECT next_attempt_at FROM budget_alert_events").Scan(&next); err != nil {
		t.Fatalf("next_attempt_at: %v", err)
	}
	if want := db.FormatTimestamp(f.clock().Add(30 * time.Second)); next != want {
		t.Errorf("next_attempt_at = %s, want %s", next, want)
	}
	f.setNow(f.clock().Add(31 * time.Second))
	ev := f.waitSettled(1)
	if ev[0].Status != db.BudgetAlertStatusSent || ev[0].Attempts != 2 {
		t.Errorf("event = %+v", ev[0])
	}
}

func TestRetryAfterIsCapped(t *testing.T) {
	t.Parallel()
	f := newUnstartedFixture(t, db.CreateOrgParams{DailyTokenLimit: 100}, true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Retry-After", "86400")
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	ch, _ := f.addChannel(alerts.KindWebhook, srv.URL, []int{50}, nil)
	f.manualEvent(t, ch, 50)
	f.svc.Start()
	deadline := time.Now().Add(5 * time.Second)
	var next string
	for time.Now().Before(deadline) {
		_ = f.db.SQL().QueryRowContext(context.Background(), "SELECT next_attempt_at FROM budget_alert_events").Scan(&next)
		if next != db.FormatTimestamp(f.clock()) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if want := db.FormatTimestamp(f.clock().Add(time.Minute)); next != want {
		t.Errorf("next_attempt_at = %s, want %s (capped at one minute)", next, want)
	}
}

func TestStartEvaluatesImmediately(t *testing.T) {
	t.Parallel()
	f := newUnstartedFixture(t, db.CreateOrgParams{DailyTokenLimit: 100}, true)
	rcv := newReceiver(t)
	f.addChannel(alerts.KindWebhook, rcv.srv.URL, []int{50}, nil)
	f.counter.set("org:"+f.org.ID, orgUsage(60))

	f.svc.Start() // no explicit Tick or Evaluate
	rcv.waitCount(t, 1)
	f.waitSettled(1)
}

// orderStore records the order GetOrg is called in and can cancel a context
// after the first call.
type orderStore struct {
	*db.DB
	mu     sync.Mutex
	orgs   []string
	cancel context.CancelFunc
}

func (o *orderStore) GetOrg(ctx context.Context, id string) (*db.Org, error) {
	org, err := o.DB.GetOrg(ctx, id)
	o.mu.Lock()
	// Each org is loaded twice in a row (evaluator and subject loading).
	if n := len(o.orgs); n == 0 || o.orgs[n-1] != id {
		o.orgs = append(o.orgs, id)
	}
	cancel := o.cancel
	o.cancel = nil
	o.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return org, err
}

func (o *orderStore) take() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	out := o.orgs
	o.orgs = nil
	return out
}

func TestEvaluationResumesWhereTheLastPassStopped(t *testing.T) {
	t.Parallel()
	f := newUnstartedFixture(t, db.CreateOrgParams{DailyTokenLimit: 100}, true)
	var orgs []string
	orgs = append(orgs, f.org.ID)
	for _, slug := range []string{"b", "c"} {
		o, err := f.db.CreateOrg(context.Background(), db.CreateOrgParams{Name: slug, Slug: slug, DailyTokenLimit: 100})
		if err != nil {
			t.Fatalf("create org: %v", err)
		}
		orgs = append(orgs, o.ID)
	}
	rcv := newReceiver(t)
	for _, id := range orgs {
		urlEnc, _ := crypto.EncryptString(rcv.srv.URL, testKey, alerts.URLAAD(id, "chan-"+id))
		if _, err := f.db.CreateBudgetAlertChannel(context.Background(), id, db.BudgetAlertChannelParams{
			ID: "chan-" + id, Name: "c", Kind: alerts.KindSlack, URLEnc: urlEnc, Thresholds: []int{50}, Enabled: true,
		}); err != nil {
			t.Fatalf("channel: %v", err)
		}
	}

	store := &orderStore{DB: f.db}
	svc := alerts.New(alerts.Config{
		Store: store, Counter: f.counter, License: license.NewHolder(license.Verify("", true)), EncryptionKey: testKey,
		Sender: alerts.NewSender(mcp.SSRFPolicy{AllowAll: true}), Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Clock: f.clock,
	})
	t.Cleanup(svc.Stop)

	// The first pass runs out of time after the first org.
	ctx, cancel := context.WithCancel(context.Background())
	store.cancel = cancel
	svc.Evaluate(ctx)
	if got := store.take(); len(got) != 1 || got[0] != orgs[0] {
		t.Fatalf("first pass visited %v, want only %s", got, orgs[0])
	}

	// The next pass continues with the org that was not reached.
	svc.Evaluate(context.Background())
	got := store.take()
	if len(got) != 3 || got[0] != orgs[1] || got[1] != orgs[2] || got[2] != orgs[0] {
		t.Errorf("second pass order = %v, want %v then %v then %v", got, orgs[1], orgs[2], orgs[0])
	}

	// After a complete pass the start moves on by one.
	svc.Evaluate(context.Background())
	if got := store.take(); got[0] != orgs[2] {
		t.Errorf("third pass starts at %s, want %s", got[0], orgs[2])
	}
}

func TestKeyRotationDoesNotRefireAlerts(t *testing.T) {
	t.Parallel()
	f := newFixture(t, db.CreateOrgParams{}, true)
	rcv := newReceiver(t)
	f.addChannel(alerts.KindWebhook, rcv.srv.URL, []int{80}, []string{"key"})

	user, err := f.db.CreateUser(context.Background(), db.CreateUserParams{Email: "k@example.com", DisplayName: "K", AuthProvider: "local"})
	if err != nil {
		t.Fatalf("user: %v", err)
	}
	oldKey, err := f.db.CreateAPIKey(context.Background(), db.CreateAPIKeyParams{
		KeyHash: "hash-old", KeyHint: "vl_uk_old", KeyType: "user_key", Name: "ci", OrgID: f.org.ID, UserID: &user.ID,
		CreatedBy: user.ID, DailyTokenLimit: 100,
	})
	if err != nil {
		t.Fatalf("create key: %v", err)
	}
	f.counter.set("key:"+oldKey.ID, orgUsage(90))
	f.evaluate()
	rcv.waitCount(t, 1)
	f.waitSettled(1)

	// Rotate: the new key shares the old key's budget (lineage root).
	expires := f.clock().Add(24 * time.Hour).Format(time.RFC3339)
	res, err := f.db.RotateKeyTx(context.Background(), oldKey.ID, expires, db.CreateAPIKeyParams{
		KeyHash: "hash-new", KeyHint: "vl_uk_new", KeyType: "user_key", Name: "ci", OrgID: f.org.ID, UserID: &user.ID, CreatedBy: user.ID,
	})
	if err != nil {
		t.Fatalf("rotate: %v", err)
	}
	if res.NewKey.BudgetKeyID == nil || *res.NewKey.BudgetKeyID != oldKey.ID {
		t.Fatalf("new key lineage = %v, want %s", res.NewKey.BudgetKeyID, oldKey.ID)
	}
	for i := 0; i < 3; i++ {
		f.evaluate()
	}
	// Once the old key is gone, only the new key is listed: still no re-fire.
	if err := f.db.DeleteAPIKey(context.Background(), oldKey.ID); err != nil {
		t.Fatalf("delete old key: %v", err)
	}
	f.evaluate()
	time.Sleep(100 * time.Millisecond)
	if got := len(f.events()); got != 1 || rcv.count.Load() != 1 {
		t.Errorf("events = %d, deliveries = %d after rotation, want 1 and 1", got, rcv.count.Load())
	}
}

func TestExactThresholdBoundaryIsNotAlertedEarly(t *testing.T) {
	t.Parallel()
	f := newFixture(t, db.CreateOrgParams{DailyTokenLimit: 100_000}, true)
	rcv := newReceiver(t)
	f.addChannel(alerts.KindWebhook, rcv.srv.URL, []int{80}, nil)

	// 79.995 percent rounds to 80.00 but has not reached 80.
	f.counter.set("org:"+f.org.ID, orgUsage(79_995))
	f.evaluate()
	time.Sleep(100 * time.Millisecond)
	if len(f.events()) != 0 || rcv.count.Load() != 0 {
		t.Fatalf("79,995 of 100,000 was alerted at the 80%% threshold")
	}
	f.counter.set("org:"+f.org.ID, orgUsage(80_000))
	f.evaluate()
	rcv.waitCount(t, 1)
	f.waitSettled(1)
}

func TestBuildBodyShapes(t *testing.T) {
	t.Parallel()
	p := alerts.Payload{
		ID: "evt-1", Event: alerts.EventThresholdReached, Test: true, Org: alerts.OrgRef{ID: "o1", Name: "Acme <&>"},
		Scope: "key", ScopeID: "k1", ScopeName: "ci", Metric: "cost", Window: "monthly",
		Threshold: 80, Percent: 82.5, Used: "8.25", Limit: "10.00", Currency: "USD",
		ResetsAt: "2027-01-01T00:00:00Z", SentAt: "2026-12-03T10:00:00Z",
	}

	hook, err := alerts.BuildBody(alerts.KindWebhook, p)
	if err != nil {
		t.Fatalf("webhook: %v", err)
	}
	m := decode(t, hook)
	for _, k := range []string{"id", "event", "test", "org", "scope", "scope_id", "scope_name", "metric", "window",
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
	if v, ok := att["contentUrl"]; !ok || v != nil {
		t.Errorf("contentUrl = %v (present %v), want an explicit null", v, ok)
	}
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

func TestSlackAndTeamsTruncateLongNames(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("<&>x", 2000)
	p := alerts.Payload{
		ID: "e", Event: alerts.EventThresholdReached, Org: alerts.OrgRef{ID: "o", Name: long},
		Scope: "key", ScopeID: "k", ScopeName: long, Metric: "tokens", Window: "daily", Threshold: 80,
		Percent: 80, Used: "80", Limit: "100", ResetsAt: "2026-12-04T00:00:00Z", SentAt: "2026-12-03T00:00:00Z",
	}
	slack, err := alerts.BuildBody(alerts.KindSlack, p)
	if err != nil {
		t.Fatalf("slack: %v", err)
	}
	var sm struct {
		Text   string `json:"text"`
		Blocks []struct {
			Text struct {
				Text string `json:"text"`
			} `json:"text"`
		} `json:"blocks"`
	}
	if err := jsonx.Unmarshal(slack, &sm); err != nil {
		t.Fatalf("decode: %v", err)
	}
	for i, b := range sm.Blocks {
		if n := len([]rune(b.Text.Text)); n >= 3000 {
			t.Errorf("slack block %d has %d characters, want fewer than 3000", i, n)
		}
	}
	if len(slack) > 8000 {
		t.Errorf("slack body is %d bytes for a 8000 character name", len(slack))
	}
	teams, err := alerts.BuildBody(alerts.KindTeams, p)
	if err != nil {
		t.Fatalf("teams: %v", err)
	}
	if len(teams) > 4000 {
		t.Errorf("teams body is %d bytes for a 8000 character name", len(teams))
	}
	if !strings.Contains(sm.Text, "…") {
		t.Errorf("a cut name should end with an ellipsis")
	}
}

// hookStore wraps the database to fail or observe individual operations.
type hookStore struct {
	*db.DB
	denyRenew   bool
	failChannel bool
	onRenew     func()
}

func (h *hookStore) RenewBudgetAlertEventLease(ctx context.Context, id, token string, now time.Time, lease time.Duration) (bool, error) {
	if h.onRenew != nil {
		h.onRenew()
	}
	if h.denyRenew {
		return false, nil
	}
	return h.DB.RenewBudgetAlertEventLease(ctx, id, token, now, lease)
}

func (h *hookStore) GetBudgetAlertChannelForDelivery(ctx context.Context, id string) (*db.BudgetAlertChannel, error) {
	if h.failChannel {
		return nil, errors.New("database unavailable")
	}
	return h.DB.GetBudgetAlertChannelForDelivery(ctx, id)
}

// serviceWith builds an unstarted service on store with the fixture's other settings.
func (f *fixture) serviceWith(store alerts.Store, allowPrivate bool) *alerts.Service {
	return alerts.New(alerts.Config{
		Store: store, Counter: f.counter, License: license.NewHolder(license.Verify("", true)),
		EncryptionKey: testKey, Sender: alerts.NewSender(mcp.SSRFPolicy{AllowAll: true}),
		Log:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		Clock: f.clock, Backoff: []time.Duration{time.Millisecond, time.Millisecond},
		PollInterval: 10 * time.Millisecond, ShutdownGrace: 200 * time.Millisecond,
		AllowPrivateDestinations: allowPrivate,
	})
}

func TestLostLeaseAbortsTheSend(t *testing.T) {
	t.Parallel()
	f := newUnstartedFixture(t, db.CreateOrgParams{DailyTokenLimit: 100}, true)
	rcv := newReceiver(t)
	ch, _ := f.addChannel(alerts.KindWebhook, rcv.srv.URL, []int{50}, nil)
	f.manualEvent(t, ch, 50)

	svc := f.serviceWith(&hookStore{DB: f.db, denyRenew: true}, true)
	t.Cleanup(svc.Stop)
	svc.Start()
	time.Sleep(300 * time.Millisecond)
	if rcv.count.Load() != 0 {
		t.Errorf("the alert was sent although the lease could not be renewed")
	}
	if status, attempts, _ := f.eventRow(t); status != db.BudgetAlertStatusPending || attempts != 0 {
		t.Errorf("event = %s with %d attempts, want untouched pending", status, attempts)
	}
}

func TestAttemptIsPersistedBeforeTheRequest(t *testing.T) {
	t.Parallel()
	f := newUnstartedFixture(t, db.CreateOrgParams{DailyTokenLimit: 100}, true)
	var seen atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		var attempts int
		var status string
		_ = f.db.SQL().QueryRowContext(context.Background(), "SELECT attempts, status FROM budget_alert_events").Scan(&attempts, &status)
		if status == db.BudgetAlertStatusPending {
			seen.Store(int32(attempts))
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	ch, _ := f.addChannel(alerts.KindWebhook, srv.URL, []int{50}, nil)
	f.manualEvent(t, ch, 50)
	f.svc.Start()
	f.waitSettled(1)
	if seen.Load() != 1 {
		t.Errorf("attempts visible to the destination while the request ran = %d, want 1", seen.Load())
	}
}

func TestChannelLoadErrorBacksOffAndEndsFailed(t *testing.T) {
	t.Parallel()
	f := newUnstartedFixture(t, db.CreateOrgParams{DailyTokenLimit: 100}, true)
	rcv := newReceiver(t)
	ch, _ := f.addChannel(alerts.KindWebhook, rcv.srv.URL, []int{50}, nil)
	f.manualEvent(t, ch, 50)

	svc := f.serviceWith(&hookStore{DB: f.db, failChannel: true}, true)
	t.Cleanup(svc.Stop)
	svc.Start()
	ev := f.waitSettled(1)
	if ev[0].Status != db.BudgetAlertStatusFailed || ev[0].Attempts != 3 || ev[0].LastErrorCode != "channel_load" {
		t.Errorf("event = %+v, want failed after 3 attempts with channel_load", ev[0])
	}
	if rcv.count.Load() != 0 {
		t.Errorf("destination contacted although the channel never loaded")
	}
}

func TestAlertOfDeletedOrgIsCancelled(t *testing.T) {
	t.Parallel()
	f := newUnstartedFixture(t, db.CreateOrgParams{DailyTokenLimit: 100}, true)
	rcv := newReceiver(t)
	ch, _ := f.addChannel(alerts.KindWebhook, rcv.srv.URL, []int{50}, nil)
	f.manualEvent(t, ch, 50)
	if _, err := f.db.DeleteOrg(context.Background(), f.org.ID); err != nil {
		t.Fatalf("delete org: %v", err)
	}
	f.svc.Start()
	ev := f.waitSettled(1)
	if ev[0].Status != db.BudgetAlertStatusCancelled || rcv.count.Load() != 0 {
		t.Errorf("event = %+v, deliveries = %d", ev[0], rcv.count.Load())
	}
}

func TestPlainHTTPIsRefusedOnceTheSettingIsOff(t *testing.T) {
	t.Parallel()
	f := newUnstartedFixture(t, db.CreateOrgParams{DailyTokenLimit: 100}, true)
	rcv := newReceiver(t) // http://127.0.0.1:...
	ch, _ := f.addChannel(alerts.KindWebhook, rcv.srv.URL, []int{50}, nil)
	f.manualEvent(t, ch, 50)

	svc := f.serviceWith(f.db, false) // allow_private_destinations turned off since the channel was saved
	t.Cleanup(svc.Stop)
	svc.Start()
	ev := f.waitSettled(1)
	if ev[0].Status != db.BudgetAlertStatusFailed || ev[0].LastErrorCode != alerts.CodeBlocked || ev[0].Attempts != 0 {
		t.Errorf("event = %+v", ev[0])
	}
	if rcv.count.Load() != 0 {
		t.Errorf("an http destination was contacted with the setting off")
	}
}

func TestHugeRetryAfterIsClamped(t *testing.T) {
	t.Parallel()
	for _, v := range []string{"99999999999999999999", "9223372036854775807", "3600", "-5", "garbage"} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", v)
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		res := alerts.NewSender(mcp.SSRFPolicy{AllowAll: true}).Send(context.Background(), alerts.Request{Kind: alerts.KindSlack, URL: srv.URL, Body: []byte("{}")})
		srv.Close()
		want := time.Minute
		if v == "-5" || v == "garbage" {
			want = 0
		}
		if res.RetryAfter != want {
			t.Errorf("Retry-After %q parsed to %v, want %v", v, res.RetryAfter, want)
		}
	}
}

func TestNamesAreCappedInTheStoredSnapshot(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("n", 500)
	f := newUnstartedFixture(t, db.CreateOrgParams{DailyTokenLimit: 100}, true)
	if _, err := f.db.SQL().ExecContext(context.Background(), "UPDATE organizations SET name = ?", long); err != nil {
		t.Fatalf("rename org: %v", err)
	}
	rcv := newReceiver(t)
	f.addChannel(alerts.KindWebhook, rcv.srv.URL, []int{50}, nil)
	f.counter.set("org:"+f.org.ID, orgUsage(60))
	f.evaluate()

	var payload, scopeName string
	if err := f.db.SQL().QueryRowContext(context.Background(), "SELECT payload, scope_name FROM budget_alert_events").Scan(&payload, &scopeName); err != nil {
		t.Fatalf("select: %v", err)
	}
	var p alerts.Payload
	if err := jsonx.Unmarshal([]byte(payload), &p); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if n := len([]rune(p.Org.Name)); n > 200 {
		t.Errorf("stored org name has %d characters", n)
	}
	if n := len([]rune(p.ScopeName)); n > 200 || len([]rune(scopeName)) > 200 {
		t.Errorf("stored scope name has %d / %d characters", n, len([]rune(scopeName)))
	}
}
