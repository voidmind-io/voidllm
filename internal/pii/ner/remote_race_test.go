// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package ner_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/pii/ner"
	"github.com/voidmind-io/voidllm/internal/pii/ner/nertest"
)

// tokenCheckBody is all a token check may send.
const tokenCheckBody = "{}"

func reason(e remoteEnv) string {
	_, _, r := e.svc.Status()
	return r
}

func missingLicense(e remoteEnv) string {
	_, missing, _ := e.svc.Status()
	return missing
}

// tokenChecks returns the number of token checks the fake received.
func (e remoteEnv) tokenChecks() int {
	n := 0
	for _, body := range e.fake.Bodies() {
		if body == tokenCheckBody {
			n++
		}
	}
	return n
}

// startWith is startSidecar with its own options and detection timeout.
func startWith(t *testing.T, timeout time.Duration, mutate func(*ner.RemoteOptions)) remoteEnv {
	t.Helper()
	fake := nertest.NewService(t, remoteToken)
	fake.SetNames(remoteName)
	socket := fake.StartUnix(t)
	return startRemoteTimeout(t, fake, timeout, func(o *ner.RemoteOptions) {
		o.Socket = socket
		if mutate != nil {
			mutate(o)
		}
	})
}

// quiet keeps the probes and token checks of a ready service away, so that
// only detection requests reach it.
func quiet(o *ner.RemoteOptions) { o.ProbeInterval, o.TokenInterval = time.Hour, time.Hour }

// detectAnswer answers every detection request with status and body.
func detectAnswer(status int, body string) func(string) (int, string) {
	return func(path string) (int, string) {
		if path == "/v1/detect" {
			return status, body
		}
		return 0, ""
	}
}

// Only the exact answer of a helper to an empty request shows that it accepted
// the token. Nothing else makes a service ready, and no text is sent to it.
func TestRemoteService_TokenCheckNeedsTheExactAnswer(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		status int
		body   string
		reason string
	}{
		"not found":          {404, "not found", "invalid_response"},
		"method not allowed": {405, "", "invalid_response"},
		"redirect":           {307, "", "invalid_response"},
		"success":            {200, `{"spans":[]}`, "invalid_response"},
		"html":               {200, "<html></html>", "invalid_response"},
		"other 422":          {422, `{"error":"labels_invalid"}`, "invalid_response"},
		"422 html":           {422, "<html></html>", "invalid_response"},
		"other 403":          {403, "<html></html>", "unauthorized"},
		"server error":       {500, `{"error":"texts_required"}`, "unreachable"},
		"bad gateway":        {502, "<html></html>", "unreachable"},
		"busy":               {503, `{"error":"busy"}`, "unreachable"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fake := nertest.NewService(t, remoteToken)
			fake.SetAnswer(detectAnswer(tt.status, tt.body))
			socket := fake.StartUnix(t)
			e := startRemote(t, fake, func(o *ner.RemoteOptions) { o.Socket = socket })
			eventually(t, "two checks", func() bool { return e.tokenChecks() >= 2 })
			e.waitReason(t, tt.reason)
			e.refused(t, nil, remoteText)
			if e.svc.State() != ner.StateUnavailable {
				t.Errorf("state = %s", e.svc.State())
			}
			for _, body := range fake.Bodies() {
				if body != tokenCheckBody {
					t.Errorf("sent to an unproven endpoint: %q", body)
				}
			}
		})
	}
}

// A wrong token leaves nothing but the token checks at the service.
func TestRemoteService_WrongTokenSendsNoText(t *testing.T) {
	t.Parallel()
	fake := nertest.NewService(t, "another-token-0123456789abcdefghijkl")
	socket := fake.StartUnix(t)
	e := startRemote(t, fake, func(o *ner.RemoteOptions) { o.Socket = socket })
	e.waitReason(t, "unauthorized")
	e.refused(t, nil, remoteText)
	bodies := fake.Bodies()
	if len(bodies) == 0 || slices.ContainsFunc(bodies, func(b string) bool { return b != tokenCheckBody }) {
		t.Errorf("bodies = %q", bodies)
	}
	if strings.Contains(e.logs.String(), remoteToken) {
		t.Error("the token was logged")
	}
}

// Detection requests that occupy all their connections do not starve the token
// check.
func TestRemoteService_TokenCheckWithBusyDetection(t *testing.T) {
	t.Parallel()
	// The detection timeout is longer than the test waits, so the held requests
	// keep their connections all along.
	e := startWith(t, 30*time.Second, nil)
	e.waitState(t, ner.StateReady)

	release := make(chan struct{})
	var held atomic.Int32
	e.fake.SetGate(func(path, body string) {
		if path == "/v1/detect" && body != tokenCheckBody {
			held.Add(1)
			<-release
		}
	})
	const requests = 40 // more than the detection connections
	var wg sync.WaitGroup
	for i := range requests {
		wg.Go(func() {
			// The outcome does not matter here.
			_, err := e.detect(fmt.Sprintf("busy text %d", i))
			_ = err
		})
	}
	t.Cleanup(wg.Wait)
	t.Cleanup(func() { close(release) })
	eventually(t, "held requests", func() bool { return held.Load() >= 32 })

	e.fake.SetToken("rotated-token-0123456789abcdefghijklm")
	e.waitReason(t, "unauthorized")
}

// A ready service whose token check keeps failing without a refusal goes down.
func TestRemoteService_TokenCheckFailsWhileReady(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		status int
		body   string
		reason string
	}{
		"not found":    {404, "", "invalid_response"},
		"server error": {500, "", "unreachable"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := startWith(t, time.Second, nil)
			e.waitState(t, ner.StateReady)
			var checks atomic.Int32
			e.fake.SetAnswer(func(path string) (int, string) {
				if path != "/v1/detect" {
					return 0, ""
				}
				checks.Add(1)
				return tt.status, tt.body
			})
			e.waitReason(t, tt.reason)
			if n := checks.Load(); n < 3 {
				t.Errorf("down after %d checks", n)
			}
			e.refused(t, nil, remoteText)
		})
	}
}

// One failed token check, and any number of busy answers, leave a ready service
// ready.
func TestRemoteService_TokenCheckToleratesLoad(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		body  string
		times int32
	}{
		"one failure": {"", 1},
		"busy":        {`{"error":"busy"}`, 8},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := startWith(t, time.Second, nil)
			e.waitState(t, ner.StateReady)
			// A slow start may have been logged before the service was ready.
			started := len(e.logs.String())
			var checks atomic.Int32
			e.fake.SetAnswer(func(path string) (int, string) {
				if path == "/v1/detect" && checks.Add(1) <= tt.times {
					return http.StatusServiceUnavailable, tt.body
				}
				return 0, ""
			})
			eventually(t, "more checks", func() bool { return checks.Load() > tt.times+2 })
			if strings.Contains(e.logs.String()[started:], "not ready") {
				t.Errorf("the service went down: %s", e.logs.String())
			}
			checkFound(t, e)
		})
	}
}

// A probe that started before a request was refused must not make the service
// ready again, and after the refusal the token is checked again.
func TestRemoteService_StaleProbeAfterRefusal(t *testing.T) {
	t.Parallel()
	e := startWith(t, 3*time.Second, func(o *ner.RemoteOptions) {
		o.TokenInterval, o.ProbeTimeout = time.Hour, 3*time.Second
	})
	e.waitState(t, ner.StateReady)

	held, release, quit := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var armed atomic.Bool
	armed.Store(true)
	e.fake.SetGate(func(path, _ string) {
		if path != "/readyz" || !armed.Load() {
			return
		}
		// quit lets a probe go that a failed test no longer waits for.
		select {
		case held <- struct{}{}:
		case <-quit:
			return
		}
		select {
		case <-release:
		case <-quit:
		}
	})
	t.Cleanup(func() { close(quit) })
	wait := func() {
		t.Helper()
		select {
		case <-held:
		case <-time.After(4 * time.Second):
			t.Fatal("no probe arrived")
		}
	}

	wait() // the probe has started
	e.fake.SetMode(nertest.ServiceLoading)
	e.refused(t, nil, remoteText)
	if got := reason(e); got != "loading" {
		t.Fatalf("reason = %q after the refusal", got)
	}
	// What the held probe sees now would make the service ready, with other
	// labels than before so that it has something to publish.
	e.fake.SetMode(nertest.ServiceReady)
	e.fake.SetLabels("PERSON")
	checks := e.tokenChecks()
	release <- struct{}{}

	wait() // the next probe has started, so the held one is done
	if state := e.svc.State(); state == ner.StateReady {
		t.Error("a probe older than the refusal made the service ready")
	}
	armed.Store(false)
	release <- struct{}{}
	e.waitState(t, ner.StateReady)
	// One check of the dropped probe and one of the probe that counted.
	if got := e.tokenChecks(); got < checks+2 {
		t.Errorf("token checks = %d, before %d", got, checks)
	}
	checkFound(t, e)
}

// A detection answer of another model takes the service down at once.
func TestRemoteService_WrongModelInAnswer(t *testing.T) {
	t.Parallel()
	other := strings.Repeat("00", 32)
	for name, body := range map[string]string{
		"valid spans":     `{"model":"fake@sha256:` + other + `","spans":[]}`,
		"malformed spans": `{"model":"fake@sha256:` + other + `","spans":[{"index":7}]}`,
		"no model":        `{"spans":[]}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := startWith(t, time.Second, func(o *ner.RemoteOptions) {
				quiet(o)
				o.ProbeTimeout = 3 * time.Second // longer than the probe is held
			})
			e.waitState(t, ner.StateReady)
			// The probe that follows the refusal is held, so that only the
			// detection answer can have changed the state.
			release := make(chan struct{})
			e.fake.SetGate(func(path, _ string) {
				if path == "/readyz" {
					<-release
				}
			})
			t.Cleanup(func() { close(release) })
			e.fake.SetAnswer(detectAnswer(200, body))
			e.refused(t, nil, remoteText)
			if got := reason(e); got != "wrong_model" || e.svc.State() == ner.StateReady {
				t.Errorf("state = %s, reason = %q", e.svc.State(), got)
			}
		})
	}
}

// Malformed spans refuse the one request and nothing more.
func TestRemoteService_MalformedSpansRefuseOneRequest(t *testing.T) {
	t.Parallel()
	e := startWith(t, time.Second, quiet)
	e.waitState(t, ner.StateReady)
	e.fake.SetAnswer(detectAnswer(200,
		`{"model":"fake@sha256:`+nertest.ServiceSHA+`","spans":[{"index":7,"start":0,"end":1,"type":"PERSON","score":0.9}]}`))
	e.refused(t, nil, remoteText)
	if e.svc.State() != ner.StateReady {
		t.Errorf("state = %s, reason %q", e.svc.State(), reason(e))
	}
	e.fake.SetAnswer(nil)
	checkFound(t, e)
}

// Many requests that a full service turns away cause no probe and no token
// check, and the service stays ready. A broken connection still has it probed.
func TestRemoteService_BusyDetectionDoesNotProbe(t *testing.T) {
	t.Parallel()
	// Neither interval passes during the test: any further probe or token
	// check would come from a request.
	e := startWith(t, 3*time.Second, func(o *ner.RemoteOptions) {
		quiet(o)
		o.ProbeTimeout = 3 * time.Second
	})
	e.waitState(t, ner.StateReady)
	var probes atomic.Int32
	e.fake.SetGate(func(path, _ string) {
		if path == "/readyz" {
			probes.Add(1)
		}
	})
	e.fake.SetAnswer(detectAnswer(http.StatusServiceUnavailable, `{"error":"busy"}`))
	checks := e.tokenChecks()

	// Every request waits until its deadline, so one wave: more calls than
	// may wait, so some are refused at once.
	var wg sync.WaitGroup
	for i := range 200 {
		wg.Go(func() { e.refused(t, nil, fmt.Sprintf("busy text %d", i)) })
	}
	wg.Wait()
	if probes.Load() != 0 || e.tokenChecks() != checks {
		t.Errorf("%d probes and %d token checks caused by busy answers", probes.Load(), e.tokenChecks()-checks)
	}
	if e.svc.State() != ner.StateReady {
		t.Errorf("state = %s, reason %q", e.svc.State(), reason(e))
	}

	e.fake.Stop()
	e.refused(t, nil, "a text after the service went away")
	e.waitReason(t, "unreachable")
}

// A closed service serves and sends nothing, a request that was running while
// it was closed included.
func TestRemoteService_Close(t *testing.T) {
	t.Parallel()
	e := startWith(t, 3*time.Second, quiet)
	e.waitState(t, ner.StateReady)
	checkFound(t, e) // warm the cache

	held, release := make(chan struct{}), make(chan struct{})
	e.fake.SetGate(func(string, string) {
		held <- struct{}{}
		<-release
	})
	result := make(chan error, 1)
	go func() {
		_, err := e.detect("a text that is not cached")
		result <- err
	}()
	<-held
	if err := e.svc.Close(context.Background()); err != nil {
		t.Fatalf("close: %v", err)
	}
	close(release)
	if err := <-result; err == nil {
		t.Error("a request running during Close succeeded")
	}

	e.fake.SetGate(nil)
	requests := e.fake.Requests()
	e.refused(t, nil, remoteText) // cached before
	e.refused(t, nil)
	e.refused(t, nil, "another text")
	if e.svc.State() == ner.StateReady || e.svc.Ready(context.Background()) {
		t.Errorf("state = %s", e.svc.State())
	}
	if got := e.fake.Requests(); got != requests {
		t.Errorf("%d requests after Close", got-requests)
	}
}

// A redirect of a remote service is not followed: the second server is trusted
// by the same CA, so only the client keeps the texts and the token from it.
func TestRemoteService_RedirectIsNotFollowed(t *testing.T) {
	t.Parallel()
	var other atomic.Int32
	target := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { other.Add(1) }))
	t.Cleanup(target.Close)

	for name, mutate := range map[string]func(*ner.RemoteOptions){
		"detection": quiet,
		"probe":     func(*ner.RemoteOptions) {},
	} {
		t.Run(name, func(t *testing.T) {
			fake := nertest.NewService(t, remoteToken)
			url, ca := fake.StartTLS(t)
			e := startRemote(t, fake, func(o *ner.RemoteOptions) {
				o.URL, o.CAFile = url, ca
				mutate(o)
			})
			e.waitState(t, ner.StateReady)
			requests := fake.Requests()
			fake.SetRedirect(target.URL)
			if name == "detection" {
				e.refused(t, nil, remoteText)
				if fake.Requests() == requests {
					t.Error("the request did not reach the service")
				}
			} else {
				e.waitReason(t, "unreachable")
			}
			if other.Load() != 0 {
				t.Errorf("the redirect was followed %d times", other.Load())
			}
		})
	}
}
