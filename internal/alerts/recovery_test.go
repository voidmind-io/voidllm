// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package alerts_test

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/alerts"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/recovery/recoverytest"
)

func TestDeliveryWorkerRecovers(t *testing.T) {
	f := newUnstartedFixture(t, db.CreateOrgParams{}, true)
	ch, _ := f.addChannel("webhook", "http://127.0.0.1:1/hook", []int{50, 80}, []string{"org"})
	f.manualEvent(t, ch, 50)
	f.manualEvent(t, ch, 80)
	logs := &recoverytest.Logs{}
	svc := alerts.New(alerts.Config{
		Store: f.db, Counter: f.counter, License: license.NewHolder(license.Verify("", true)),
		EncryptionKey: testKey, Sender: alerts.NewSenderWithClient(&http.Client{Transport: recoverytest.Transport{}}),
		Log: logs.Logger(), Clock: f.clock, Workers: 1, AllowPrivateDestinations: true,
	})
	t.Cleanup(svc.Stop)

	svc.Start()

	// The one worker goes on to the second alert.
	logs.Wait(t, "alerts.delivery", 2)
}

// failingChannelStore panics with recoverytest.Marker while an alert is prepared,
// before the request to the destination is made.
type failingChannelStore struct{ *db.DB }

func (failingChannelStore) GetBudgetAlertChannelForDelivery(context.Context, string) (*db.BudgetAlertChannel, error) {
	panic(recoverytest.Marker)
}

func TestDeliveryFailureCountsAttempt(t *testing.T) {
	f := newUnstartedFixture(t, db.CreateOrgParams{}, true)
	ch, _ := f.addChannel("webhook", "http://127.0.0.1:1/hook", []int{50}, []string{"org"})
	f.manualEvent(t, ch, 50)
	logs := &recoverytest.Logs{}
	svc := alerts.New(alerts.Config{
		Store: failingChannelStore{f.db}, Counter: f.counter, License: license.NewHolder(license.Verify("", true)),
		EncryptionKey: testKey, Sender: alerts.NewSenderWithClient(&http.Client{Transport: recoverytest.Transport{}}),
		Log: logs.Logger(), Clock: f.clock, Workers: 1, AllowPrivateDestinations: true,
	})
	t.Cleanup(svc.Stop)

	svc.Start()
	logs.Wait(t, "alerts.delivery", 1)
	svc.Stop()

	events, err := f.db.ListBudgetAlertEvents(context.Background(), ch.OrgID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Attempts != 1 {
		t.Errorf("events = %+v, want one with one counted attempt", events)
	}
}

// failingCompleteStore panics with recoverytest.Marker the first time an outcome
// is recorded.
type failingCompleteStore struct {
	*db.DB
	failed *atomic.Bool
}

func (s failingCompleteStore) CompleteBudgetAlertEvent(ctx context.Context, id, owner, status string, attempts int, code string, next, sentAt time.Time) (bool, error) {
	if s.failed.CompareAndSwap(false, true) {
		panic(recoverytest.Marker)
	}
	return s.DB.CompleteBudgetAlertEvent(ctx, id, owner, status, attempts, code, next, sentAt)
}

func TestDeliveryFailureKeepsAttemptMaximum(t *testing.T) {
	const maximum = 3
	ctx := context.Background()
	f := newUnstartedFixture(t, db.CreateOrgParams{}, true)
	ch, _ := f.addChannel("webhook", "http://127.0.0.1:1/hook", []int{50}, []string{"org"})
	f.manualEvent(t, ch, 50)
	ev, err := f.db.LeaseDueBudgetAlertEvent(ctx, "earlier", f.clock(), time.Minute)
	if err != nil || ev == nil {
		t.Fatalf("lease: %v, %v", ev, err)
	}
	if _, err := f.db.CompleteBudgetAlertEvent(ctx, ev.ID, "earlier", db.BudgetAlertStatusPending, maximum, "", f.clock(), time.Time{}); err != nil {
		t.Fatal(err)
	}
	logs := &recoverytest.Logs{}
	svc := alerts.New(alerts.Config{
		Store: failingCompleteStore{f.db, &atomic.Bool{}}, Counter: f.counter,
		License: license.NewHolder(license.Verify("", true)), EncryptionKey: testKey,
		Sender: alerts.NewSenderWithClient(&http.Client{Transport: recoverytest.Transport{}}),
		Log:    logs.Logger(), Clock: f.clock, Workers: 1, AllowPrivateDestinations: true,
	})
	t.Cleanup(svc.Stop)

	svc.Start()
	logs.Wait(t, "alerts.delivery", 1)
	svc.Stop()

	events, err := f.db.ListBudgetAlertEvents(ctx, ch.OrgID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Attempts != maximum || events[0].Status != db.BudgetAlertStatusFailed {
		t.Errorf("events = %+v, want one failed with %d attempts", events, maximum)
	}
}
