// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package license

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/recovery/recoverytest"
)

func TestHeartbeatRecovers(t *testing.T) {
	prev := heartbeatClient.Transport
	heartbeatClient.Transport = recoverytest.Transport{}
	t.Cleanup(func() { heartbeatClient.Transport = prev })
	logs := &recoverytest.Logs{}

	// The pauses asked for are recorded; none of them is waited for.
	waits := make(chan time.Duration, 100)
	stop := StartHeartbeat(newCommunityHolder(), "key", HeartbeatConfig{
		ServerURL: "http://127.0.0.1:1", InstanceID: "i", Log: logs.Logger(),
		newTimer: func(d time.Duration) (<-chan time.Time, func()) {
			select {
			case waits <- d:
			default:
			}
			timer := time.NewTimer(time.Millisecond)
			return timer.C, func() { timer.Stop() }
		},
	})
	defer stop()

	logs.Wait(t, "license.heartbeat", 2)
	<-waits // the pause before the first beat
	// A beat that failed this way is retried like any failed one.
	for i, want := range []time.Duration{retryDelay(1), retryDelay(2)} {
		if got := <-waits; got < want || got > want+time.Duration(jitterShare*float64(want)) {
			t.Errorf("pause %d = %v, want %v", i+1, got, want)
		}
	}
}

// panickingSettings panics on every read.
type panickingSettings struct{ SettingsReadWriter }

func (panickingSettings) GetSetting(context.Context, string) (string, error) {
	panic(recoverytest.Marker)
}

func TestSyncRecovers(t *testing.T) {
	logs := &recoverytest.Logs{}
	stop := StartSync(newCommunityHolder(), SyncConfig{
		DB: panickingSettings{}, InstanceID: "i", Interval: time.Millisecond, Log: logs.Logger(),
	})
	defer stop()

	logs.Wait(t, "license.sync", 2)
}

func TestHeartbeatSyncRecovers(t *testing.T) {
	shortenInitialDelay(t)
	logs := &recoverytest.Logs{}
	stop := StartHeartbeat(newCommunityHolder(), "", HeartbeatConfig{
		InstanceID: "i", Interval: time.Millisecond, Log: logs.Logger(),
		Sync: func(context.Context) { panic(recoverytest.Marker) },
	})
	defer stop()

	logs.Wait(t, "license.sync", 2)
}

// faultSettings is an empty settings store whose writes can panic.
type faultSettings struct {
	// swaps counts the compare-and-swaps: the first of a beat claims the retry
	// slot, the second moves it after a failed attempt.
	swaps atomic.Int32
	// panicsOn says whether the swap with this number panics.
	panicsOn func(int32) bool
}

func (*faultSettings) GetSetting(context.Context, string) (string, error) { return "", nil }

func (*faultSettings) SetSetting(context.Context, string, string) error { return nil }

func (s *faultSettings) SetSettingIfNotExists(ctx context.Context, key, value string) error {
	return s.SetSetting(ctx, key, value)
}

func (s *faultSettings) CompareAndSwapSetting(context.Context, string, string, string) (bool, error) {
	if n := s.swaps.Add(1); s.panicsOn != nil && s.panicsOn(n) {
		panic(recoverytest.Marker)
	}
	return true, nil
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestHeartbeatStepsRecover(t *testing.T) {
	unreachable := roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("unreachable") })
	ended := roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"status":"expired"}`))}, nil
	})
	tests := []struct {
		name      string
		transport http.RoundTripper
		db        SettingsReadWriter
		holder    func() *Holder
		downgrade func(context.Context)
	}{
		// A failed attempt that was counted before the panic.
		{name: "after the attempt was counted", transport: unreachable,
			db: &faultSettings{panicsOn: func(n int32) bool { return n == 2 }}},
		// Counting the attempt panics as well.
		{name: "counting the attempt", transport: recoverytest.Transport{},
			db: &faultSettings{panicsOn: func(n int32) bool { return n%2 == 0 }}},
		{name: "storing an ended trial", transport: unreachable, db: &faultSettings{panicsOn: func(int32) bool { return true }},
			holder: func() *Holder {
				h := newCommunityHolder()
				lic := testEnterprise("c", true, time.Hour)
				lic.id = "trial-1"
				h.pending = []*pendingEnd{{lic: lic, key: "key"}}
				return h
			}},
		{name: "downgrade hook", transport: ended,
			holder:    func() *Holder { return NewHolder(testEnterprise("c", true, time.Hour)) },
			downgrade: func(context.Context) { panic(recoverytest.Marker) }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			prev := heartbeatClient.Transport
			heartbeatClient.Transport = tc.transport
			t.Cleanup(func() { heartbeatClient.Transport = prev })
			holder := newCommunityHolder()
			if tc.holder != nil {
				holder = tc.holder()
			}
			logs := &recoverytest.Logs{}

			waits := make(chan time.Duration, 100)
			stop := StartHeartbeat(holder, "key", HeartbeatConfig{
				ServerURL: "http://127.0.0.1:1", InstanceID: "i", Log: logs.Logger(),
				DB: tc.db, OnDowngrade: tc.downgrade,
				random: func() float64 { return 0 },
				newTimer: func(d time.Duration) (<-chan time.Time, func()) {
					select {
					case waits <- d:
					default:
					}
					timer := time.NewTimer(time.Millisecond)
					return timer.C, func() { timer.Stop() }
				},
			})
			defer stop()

			logs.Wait(t, "license.heartbeat", 1)
			<-waits // the pause before the first beat
			if got := <-waits; got != retryDelay(1) {
				t.Errorf("pause = %v, want %v", got, retryDelay(1))
			}
		})
	}
}

func TestExpiryWatcherRecovers(t *testing.T) {
	logs := &recoverytest.Logs{}
	stop := StartExpiryWatcher(NewHolder(testEnterprise("c", false, time.Hour)), ExpiryWatcherConfig{
		Interval: time.Millisecond, Log: logs.Logger(),
		Now: func() time.Time { panic(recoverytest.Marker) },
	})
	defer stop()

	// The check at the start and at least one of the loop.
	logs.Wait(t, "license.expiry", 2)
}
