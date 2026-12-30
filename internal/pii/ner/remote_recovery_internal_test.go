// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package ner

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/recovery/recoverytest"
)

// A probe that fails without a result takes a ready service down, and the
// probing goes on.
func TestRemoteProbeRecovers(t *testing.T) {
	logs := &recoverytest.Logs{}
	b, err := newRemoteBackend(RemoteOptions{
		Socket: "/does/not/exist", ModelSHA256: testSHA,
		ProbeInterval: time.Millisecond, BackoffMin: time.Millisecond, BackoffMax: time.Millisecond,
	}, logs.Logger())
	if err != nil {
		t.Fatal(err)
	}
	b.probes.http.Transport = recoverytest.Transport{}
	b.publish(context.Background(), 0, &instance{client: b.client, sha: testSHA}, "", "")

	ctx, cancel := context.WithCancel(context.Background())
	b.cancel = cancel
	go b.loop(ctx)
	defer func() {
		if err := b.Stop(context.Background()); err != nil {
			t.Errorf("Stop: %v", err)
		}
	}()

	logs.Wait(t, "pii.ner_service_probe", 3)
	if state, reason := b.snapshot(); state != StateUnavailable || reason != reasonInvalidResponse {
		t.Errorf("snapshot = %s, %q, want unavailable after a failed probe", state, reason)
	}
}

type probeTransport func(*http.Request) (*http.Response, error)

func (f probeTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// A refusal that came in while a failing probe ran is not overwritten by it.
func TestFailedRemoteProbeKeepsLaterRefusal(t *testing.T) {
	b, err := newRemoteBackend(RemoteOptions{Socket: "/does/not/exist", ModelSHA256: testSHA},
		(&recoverytest.Logs{}).Logger())
	if err != nil {
		t.Fatal(err)
	}
	b.publish(context.Background(), 0, &instance{client: b.client, sha: testSHA}, "", "")
	b.probes.http.Transport = probeTransport(func(*http.Request) (*http.Response, error) {
		b.refuse(b.client, reasonHelperLicense)
		panic(recoverytest.Marker)
	})

	b.probeOnce(context.Background(), newProbeHistory())

	if state, reason := b.snapshot(); reason != reasonHelperLicense {
		t.Errorf("snapshot = %s, %q, want the refusal to stand", state, reason)
	}
}
