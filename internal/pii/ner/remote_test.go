package ner_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/pii/ner"
	"github.com/voidmind-io/voidllm/internal/pii/ner/nertest"
)

const (
	remoteToken = "tok-remote-0123456789abcdefghijklmnop"
	remoteName  = "Frieda Quast"
	remoteText  = "Ich bin " + remoteName + "."
)

// lockedBuffer collects log output of concurrent writers.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type remoteEnv struct {
	svc      *ner.Service
	fake     *nertest.Service
	licensed *atomic.Bool
	logs     *lockedBuffer
}

// startRemote connects a service to fake with fast probes and a warm-able
// cache. mutate changes the options before the service starts.
func startRemote(t *testing.T, fake *nertest.Service, mutate func(*ner.RemoteOptions)) remoteEnv {
	t.Helper()
	licensed := &atomic.Bool{}
	licensed.Store(true)
	logs := &lockedBuffer{}
	opts := ner.RemoteOptions{
		Token:         remoteToken,
		ModelSHA256:   nertest.ServiceSHA,
		Labels:        []string{"PERSON", "ORG"},
		MinScore:      0.5,
		InstanceID:    "instance-1",
		Entitled:      licensed.Load,
		ProbeInterval: 20 * time.Millisecond,
		ProbeTimeout:  250 * time.Millisecond,
		TokenInterval: 30 * time.Millisecond,
		BackoffMin:    5 * time.Millisecond,
		BackoffMax:    20 * time.Millisecond,
	}
	mutate(&opts)
	cache := ner.NewCache(bytes.Repeat([]byte{1}, 32), ner.CacheOptions{TTL: time.Minute, MaxEntries: 100})
	svc, err := ner.NewRemoteService(opts, ner.ServiceOptions{Timeout: 500 * time.Millisecond, Cache: cache},
		slog.New(slog.NewTextHandler(logs, nil)))
	if err != nil {
		t.Fatalf("NewRemoteService: %v", err)
	}
	t.Cleanup(func() {
		if err := svc.Close(context.Background()); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	return remoteEnv{svc: svc, fake: fake, licensed: licensed, logs: logs}
}

func startSidecar(t *testing.T, mutate func(*nertest.Service)) remoteEnv {
	t.Helper()
	fake := nertest.NewService(t, remoteToken)
	fake.SetNames(remoteName)
	if mutate != nil {
		mutate(fake)
	}
	socket := fake.StartUnix(t)
	return startRemote(t, fake, func(o *ner.RemoteOptions) { o.Socket = socket })
}

// eventually polls cond until it holds or five seconds passed.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.After(4 * time.Second)
	tick := time.NewTicker(2 * time.Millisecond)
	defer tick.Stop()
	for !cond() {
		select {
		case <-deadline:
			t.Fatalf("timed out waiting for %s", what)
		case <-tick.C:
		}
	}
}

func (e remoteEnv) waitState(t *testing.T, state ner.State) {
	t.Helper()
	eventually(t, string(state), func() bool { return e.svc.State() == state })
}

func (e remoteEnv) waitReason(t *testing.T, reason string) {
	t.Helper()
	eventually(t, reason, func() bool { return e.svc.Reason() == reason })
}

func (e remoteEnv) detect(texts ...string) ([][]ner.Span, error) {
	return e.svc.Detect(context.Background(), "org", texts)
}

// refused checks that detection of texts fails closed with want.
func (e remoteEnv) refused(t *testing.T, want error, texts ...string) {
	t.Helper()
	spans, err := e.detect(texts...)
	if spans != nil || !errors.Is(err, ner.ErrUnavailable) || (want != nil && !errors.Is(err, want)) {
		t.Errorf("detect = %v, %v; want a refusal with %v", spans, err, want)
	}
}

func checkFound(t *testing.T, e remoteEnv) {
	t.Helper()
	spans, err := e.detect(remoteText)
	if err != nil || len(spans) != 1 || len(spans[0]) != 1 || spans[0][0].Type != "NAME" {
		t.Fatalf("detect = %v, %v", spans, err)
	}
}

func TestRemoteService_Ready(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"sidecar", "remote"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			var e remoteEnv
			if mode == "sidecar" {
				e = startSidecar(t, nil)
			} else {
				fake := nertest.NewService(t, remoteToken)
				fake.SetNames(remoteName)
				url, ca := fake.StartTLS(t)
				e = startRemote(t, fake, func(o *ner.RemoteOptions) { o.URL, o.CAFile = url+"/", ca })
			}
			e.waitState(t, ner.StateReady)
			if len(e.fake.Texts()) != 0 {
				t.Errorf("text left the process before any request: %v", e.fake.Texts())
			}
			checkFound(t, e)
			if probers := e.fake.Probers(); len(probers) == 0 || probers[0] != "instance-1" {
				t.Errorf("probes without token or instance: %v", probers)
			}
			for _, id := range e.fake.Instances() {
				if id != "instance-1" {
					t.Errorf("instance header = %q", id)
				}
			}
			if e.svc.Reason() != "" || e.svc.MissingLicense() != "" {
				t.Errorf("reason = %q, missing license = %q", e.svc.Reason(), e.svc.MissingLicense())
			}
			// Probes at a steady state are logged once.
			before := e.fake.Requests()
			eventually(t, "more probes", func() bool { return e.fake.Requests() > before+3 })
			if n := strings.Count(e.logs.String(), "pii ner service ready"); n != 1 {
				t.Errorf("ready logged %d times", n)
			}
		})
	}
}

func TestRemoteService_LabelsRestrictedToModel(t *testing.T) {
	t.Parallel()
	e := startSidecar(t, func(f *nertest.Service) { f.SetLabels("PERSON") })
	e.waitState(t, ner.StateReady)
	checkFound(t, e)
	if got := e.fake.RequestedLabels(); !slices.Equal(got, []string{"PERSON"}) {
		t.Errorf("requested labels = %v", got)
	}
}

func TestRemoteService_License(t *testing.T) {
	t.Parallel()
	e := startSidecar(t, nil)
	e.waitState(t, ner.StateReady)
	checkFound(t, e) // warm the cache
	sent := len(e.fake.Texts())

	e.licensed.Store(false)
	if e.svc.State() != ner.StateLicenseRequired || e.svc.MissingLicense() != "license_required" || e.svc.Ready(context.Background()) {
		t.Errorf("state = %s", e.svc.State())
	}
	e.refused(t, ner.ErrLicenseRequired, remoteText) // cache hit
	e.refused(t, ner.ErrLicenseRequired)             // empty input
	e.refused(t, ner.ErrLicenseRequired, "another text")
	if len(e.fake.Texts()) != sent {
		t.Errorf("texts were sent without a license: %v", e.fake.Texts())
	}
	if _, err := e.detect(remoteText); errors.Is(err, ner.ErrHelperLicenseRequired) {
		t.Error("the license of VoidLLM was reported as the helper's")
	}
	eventually(t, "license log", func() bool { return strings.Contains(e.logs.String(), "needs an enterprise license") })

	e.licensed.Store(true)
	checkFound(t, e)
}

func TestRemoteService_HelperDown_LicenseIsNotTheOnlyProblem(t *testing.T) {
	t.Parallel()
	e := startSidecar(t, nil)
	e.waitState(t, ner.StateReady)
	e.licensed.Store(false)
	e.fake.Stop()
	eventually(t, "down", func() bool { return e.svc.MissingLicense() == "" })
	if e.svc.Reason() != "unreachable" {
		t.Errorf("reason = %q", e.svc.Reason())
	}
}

func TestRemoteService_NotReady(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name   string
		setup  func(*nertest.Service)
		reason string
		state  ner.State
		want   error
	}{
		{"loading", func(f *nertest.Service) { f.SetMode(nertest.ServiceLoading) }, "loading", ner.StateUnavailable, nil},
		{"helper unlicensed", func(f *nertest.Service) { f.SetMode(nertest.ServiceUnlicensed) },
			"helper_license_required", ner.StateHelperLicenseRequired, ner.ErrHelperLicenseRequired},
		{"wrong model", func(f *nertest.Service) { f.SetSHA(strings.Repeat("00", 32)) }, "wrong_model", ner.StateUnavailable, nil},
		{"no common label", func(f *nertest.Service) { f.SetLabels("ADDRESS") }, "unsupported_labels", ner.StateUnavailable, nil},
		{"hanging", func(f *nertest.Service) { f.SetMode(nertest.ServiceHang) }, "unreachable", ner.StateUnavailable, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := startSidecar(t, tt.setup)
			e.waitReason(t, tt.reason)
			if e.svc.State() != tt.state {
				t.Errorf("state = %s, want %s", e.svc.State(), tt.state)
			}
			e.refused(t, tt.want, remoteText)
			e.refused(t, tt.want)
			if len(e.fake.Texts()) != 0 {
				t.Errorf("texts were sent: %v", e.fake.Texts())
			}
		})
	}
}

func TestRemoteService_WrongToken(t *testing.T) {
	t.Parallel()
	fake := nertest.NewService(t, "another-token-0123456789abcdefghijkl")
	socket := fake.StartUnix(t)
	e := startRemote(t, fake, func(o *ner.RemoteOptions) { o.Socket = socket })
	e.waitReason(t, "unauthorized")
	e.refused(t, nil, remoteText)
	if len(fake.Texts()) != 0 {
		t.Errorf("texts were sent: %v", fake.Texts())
	}
	if strings.Contains(e.logs.String(), remoteToken) {
		t.Error("the token was logged")
	}
}

// A token the service stops accepting is noticed without a request: /readyz
// keeps answering 200.
func TestRemoteService_TokenChangesWhileReady(t *testing.T) {
	t.Parallel()
	e := startSidecar(t, nil)
	e.waitState(t, ner.StateReady)
	e.fake.SetToken("rotated-token-0123456789abcdefghijklm")
	e.waitReason(t, "unauthorized")
	e.refused(t, nil, remoteText)
	e.fake.SetToken(remoteToken)
	e.waitState(t, ner.StateReady)
	checkFound(t, e)
}

func TestRemoteService_LoadingDuringRequest(t *testing.T) {
	t.Parallel()
	fake := nertest.NewService(t, remoteToken)
	socket := fake.StartUnix(t)
	e := startRemote(t, fake, func(o *ner.RemoteOptions) {
		o.Socket, o.ProbeInterval, o.TokenInterval = socket, time.Hour, time.Hour
	})
	e.waitState(t, ner.StateReady)
	fake.SetMode(nertest.ServiceLoading)
	e.refused(t, nil, remoteText)
	e.waitReason(t, "loading")
}

// otherCA writes a self-signed certificate that signed nothing.
func otherCA(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "other"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "other.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRemoteService_WrongCertificate(t *testing.T) {
	t.Parallel()
	for name, caFile := range map[string]func(*testing.T) string{
		"other ca":     otherCA,
		"system roots": func(*testing.T) string { return "" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fake := nertest.NewService(t, remoteToken)
			url, _ := fake.StartTLS(t)
			ca := caFile(t)
			e := startRemote(t, fake, func(o *ner.RemoteOptions) { o.URL, o.CAFile = url+"/secret-path", ca })
			eventually(t, "tls log", func() bool { return strings.Contains(e.logs.String(), "tls_failed") })
			e.refused(t, nil, remoteText)
			if fake.Requests() != 0 {
				t.Errorf("%d requests reached the service", fake.Requests())
			}
			if logs := e.logs.String(); strings.Contains(logs, "secret-path") || strings.Contains(logs, "x509") {
				t.Errorf("log names the path or the raw error: %s", logs)
			}
		})
	}
}

func TestRemoteService_Restart(t *testing.T) {
	t.Parallel()
	e := startSidecar(t, nil)
	e.waitState(t, ner.StateReady)
	checkFound(t, e)

	e.fake.Stop()
	e.refused(t, nil, "a text that is not cached")
	e.waitReason(t, "unreachable")
	e.refused(t, nil, remoteText) // the warm cache does not hide the outage

	e.fake.Restart(t)
	e.waitState(t, ner.StateReady)
	checkFound(t, e)

	// A restart with another model is noticed and nothing is served.
	e.fake.Stop()
	e.fake.SetSHA(strings.Repeat("11", 32))
	e.fake.Restart(t)
	e.waitReason(t, "wrong_model")
	e.refused(t, nil, remoteText)
}

func TestRemoteService_RefusalDuringRequest(t *testing.T) {
	t.Parallel()
	fake := nertest.NewService(t, remoteToken)
	socket := fake.StartUnix(t)
	// A long probe interval: only the refused request can change the state.
	e := startRemote(t, fake, func(o *ner.RemoteOptions) { o.Socket, o.ProbeInterval = socket, time.Hour })
	e.waitState(t, ner.StateReady)
	fake.SetMode(nertest.ServiceUnlicensed)
	e.refused(t, ner.ErrHelperLicenseRequired, remoteText)
	e.waitState(t, ner.StateHelperLicenseRequired)
	// A renewed license is picked up by the backoff probes.
	fake.SetMode(nertest.ServiceReady)
	e.waitState(t, ner.StateReady)
}

func TestRemoteService_HangingRequest(t *testing.T) {
	t.Parallel()
	e := startSidecar(t, nil)
	e.waitState(t, ner.StateReady)
	e.fake.SetMode(nertest.ServiceHang)
	e.refused(t, nil, remoteText)
	e.waitReason(t, "unreachable")
}

func TestRemoteService_RedirectIsNotFollowed(t *testing.T) {
	t.Parallel()
	var other atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { other.Add(1) }))
	t.Cleanup(target.Close)

	e := startSidecar(t, nil)
	e.waitState(t, ner.StateReady)
	e.fake.SetRedirect(target.URL)
	e.refused(t, nil, remoteText)
	e.waitReason(t, "unreachable")
	if other.Load() != 0 {
		t.Errorf("the redirect was followed %d times", other.Load())
	}
}

func TestNewRemoteService_Options(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.DiscardHandler)
	for name, o := range map[string]ner.RemoteOptions{
		"nothing":   {ModelSHA256: nertest.ServiceSHA},
		"both":      {Socket: "/s", URL: "https://h", ModelSHA256: nertest.ServiceSHA},
		"http":      {URL: "http://h", ModelSHA256: nertest.ServiceSHA},
		"no hash":   {Socket: "/s"},
		"ca absent": {URL: "https://h", ModelSHA256: nertest.ServiceSHA, CAFile: filepath.Join(t.TempDir(), "none")},
	} {
		if _, err := ner.NewRemoteService(o, ner.ServiceOptions{}, log); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}
