// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package db

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
)

func newAlertParams(t *testing.T, name string) BudgetAlertChannelParams {
	t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatalf("uuid: %v", err)
	}
	return BudgetAlertChannelParams{
		ID: id.String(), Name: name, Kind: "webhook", URLEnc: "enc-url", SigningSecretEnc: "enc-secret",
		Thresholds: []int{80, 100}, Scopes: []string{"org", "key"}, Enabled: true,
	}
}

func TestBudgetAlertChannelCRUD(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		org := mustCreateOrg(t, d, CreateOrgParams{Name: "Org", Slug: "org-alert"})
		other := mustCreateOrg(t, d, CreateOrgParams{Name: "Other", Slug: "other-alert"})

		p := newAlertParams(t, "ops")
		ch, err := d.CreateBudgetAlertChannel(ctx, org.ID, p)
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		if ch.Name != "ops" || ch.Kind != "webhook" || !ch.Enabled || ch.URLEnc != "enc-url" {
			t.Errorf("channel = %+v", ch)
		}
		if len(ch.Thresholds) != 2 || ch.Thresholds[0] != 80 || len(ch.Scopes) != 2 {
			t.Errorf("lists = %v %v", ch.Thresholds, ch.Scopes)
		}

		if _, err := d.GetBudgetAlertChannel(ctx, other.ID, ch.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("cross-org Get err = %v, want ErrNotFound", err)
		}

		name, off, none := "renamed", false, []string(nil)
		upd, err := d.UpdateBudgetAlertChannel(ctx, org.ID, ch.ID, BudgetAlertChannelUpdate{Name: &name, Enabled: &off, Scopes: &none})
		if err != nil {
			t.Fatalf("Update: %v", err)
		}
		if upd.Name != "renamed" || upd.Enabled || len(upd.Scopes) != 0 || upd.URLEnc != "enc-url" || len(upd.Thresholds) != 2 {
			t.Errorf("updated = %+v (untouched columns must keep their values)", upd)
		}
		if _, err := d.UpdateBudgetAlertChannel(ctx, other.ID, ch.ID, BudgetAlertChannelUpdate{Name: &name}); !errors.Is(err, ErrNotFound) {
			t.Errorf("cross-org Update err = %v, want ErrNotFound", err)
		}

		enabled, err := d.ListEnabledBudgetAlertChannels(ctx)
		if err != nil || len(enabled) != 0 {
			t.Errorf("ListEnabled = %d, %v, want 0", len(enabled), err)
		}
		on := true
		if _, err := d.UpdateBudgetAlertChannel(ctx, org.ID, ch.ID, BudgetAlertChannelUpdate{Enabled: &on}); err != nil {
			t.Fatalf("Update enable: %v", err)
		}
		enabled, err = d.ListEnabledBudgetAlertChannels(ctx)
		if err != nil || len(enabled) != 1 {
			t.Errorf("ListEnabled = %d, %v, want 1", len(enabled), err)
		}

		got, err := d.GetBudgetAlertChannelForDelivery(ctx, ch.ID)
		if err != nil || got.OrgID != org.ID {
			t.Errorf("GetBudgetAlertChannelForDelivery = %+v, %v", got, err)
		}
		if err := d.DeleteBudgetAlertChannel(ctx, other.ID, ch.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("cross-org Delete err = %v", err)
		}
		if err := d.DeleteBudgetAlertChannel(ctx, org.ID, ch.ID); err != nil {
			t.Fatalf("Delete: %v", err)
		}
		if err := d.DeleteBudgetAlertChannel(ctx, org.ID, ch.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("second Delete err = %v", err)
		}
		list, err := d.ListBudgetAlertChannels(ctx, org.ID)
		if err != nil || len(list) != 0 {
			t.Errorf("List after delete = %d, %v", len(list), err)
		}
		if _, err := d.UpdateBudgetAlertChannel(ctx, org.ID, ch.ID, BudgetAlertChannelUpdate{Name: &name}); !errors.Is(err, ErrNotFound) {
			t.Errorf("Update deleted err = %v", err)
		}
		if _, err := d.GetBudgetAlertChannelForDelivery(ctx, ch.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("deleted channel for delivery err = %v, want ErrNotFound", err)
		}
	})
}

func newAlertEvent(orgID, channelID string, windowStart time.Time, threshold int) *BudgetAlertEvent {
	return &BudgetAlertEvent{
		OrgID: orgID, ChannelID: channelID, Scope: "key", ScopeID: "k1", ScopeName: "my key",
		Metric: "tokens", Window: "daily", WindowStart: windowStart, Threshold: threshold,
	}
}

func TestClaimBudgetAlertEventDedupe(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		org := mustCreateOrg(t, d, CreateOrgParams{Name: "Org", Slug: "org-claim"})
		ch, err := d.CreateBudgetAlertChannel(ctx, org.ID, newAlertParams(t, "c"))
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		day := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)

		first, err := d.ClaimBudgetAlertEvent(ctx, newAlertEvent(org.ID, ch.ID, day, 80))
		if err != nil || !first {
			t.Fatalf("first claim = %v, %v, want true", first, err)
		}
		again, err := d.ClaimBudgetAlertEvent(ctx, newAlertEvent(org.ID, ch.ID, day, 80))
		if err != nil || again {
			t.Errorf("duplicate claim = %v, %v, want false", again, err)
		}
		for name, e := range map[string]*BudgetAlertEvent{
			"other threshold": newAlertEvent(org.ID, ch.ID, day, 100),
			"next window":     newAlertEvent(org.ID, ch.ID, day.AddDate(0, 0, 1), 80),
			"other channel":   newAlertEvent(org.ID, "other-channel", day, 80),
		} {
			ok, err := d.ClaimBudgetAlertEvent(ctx, e)
			if err != nil || !ok {
				t.Errorf("%s claim = %v, %v, want true", name, ok, err)
			}
		}
	})
}

func TestClaimBudgetAlertEventConcurrent(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		org := mustCreateOrg(t, d, CreateOrgParams{Name: "Org", Slug: "org-claim-conc"})
		ch, err := d.CreateBudgetAlertChannel(ctx, org.ID, newAlertParams(t, "c"))
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		day := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
		var winners atomic.Int32
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				ok, err := d.ClaimBudgetAlertEvent(ctx, newAlertEvent(org.ID, ch.ID, day, 80))
				if err != nil {
					t.Errorf("claim: %v", err)
					return
				}
				if ok {
					winners.Add(1)
				}
			}()
		}
		wg.Wait()
		if winners.Load() != 1 {
			t.Errorf("winners = %d, want exactly 1", winners.Load())
		}
	})
}

func TestBudgetAlertEventDeliveryAndList(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		org := mustCreateOrg(t, d, CreateOrgParams{Name: "Org", Slug: "org-events"})
		other := mustCreateOrg(t, d, CreateOrgParams{Name: "Other", Slug: "other-events"})
		ch, err := d.CreateBudgetAlertChannel(ctx, org.ID, newAlertParams(t, "chan-name"))
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		day := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
		e1 := newAlertEvent(org.ID, ch.ID, day, 80)
		e2 := newAlertEvent(org.ID, ch.ID, day, 100)
		foreign := newAlertEvent(other.ID, "x", day, 80)
		for _, e := range []*BudgetAlertEvent{e1, e2, foreign} {
			if ok, err := d.ClaimBudgetAlertEvent(ctx, e); err != nil || !ok {
				t.Fatalf("claim: %v %v", ok, err)
			}
		}
		now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
		if ok, err := d.CompleteBudgetAlertEvent(ctx, e1.ID, "", BudgetAlertStatusSent, 1, "", time.Time{}, now); err != nil || !ok {
			t.Fatalf("complete sent: %v %v", ok, err)
		}
		if ok, err := d.CompleteBudgetAlertEvent(ctx, e2.ID, "", BudgetAlertStatusFailed, 3, "http_5xx", time.Time{}, now); err != nil || !ok {
			t.Fatalf("complete failed: %v %v", ok, err)
		}

		events, err := d.ListBudgetAlertEvents(ctx, org.ID, 50)
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(events) != 2 {
			t.Fatalf("events = %d, want 2 (org scoped)", len(events))
		}
		if events[0].ID != e2.ID || events[1].ID != e1.ID {
			t.Errorf("order = %s,%s, want newest first", events[0].ID, events[1].ID)
		}
		if events[0].Status != "failed" || events[0].Attempts != 3 || events[0].LastErrorCode != "http_5xx" || events[0].SentAt != "" {
			t.Errorf("failed event = %+v", events[0])
		}
		if events[1].Status != "sent" || events[1].SentAt != "2026-12-03T10:00:00Z" || events[1].ChannelName != "chan-name" {
			t.Errorf("sent event = %+v", events[1])
		}
		if !events[1].WindowStart.Equal(day) || events[1].ScopeName != "my key" {
			t.Errorf("window/scope name = %v %q", events[1].WindowStart, events[1].ScopeName)
		}
		limited, err := d.ListBudgetAlertEvents(ctx, org.ID, 1)
		if err != nil || len(limited) != 1 {
			t.Errorf("limited List = %d, %v", len(limited), err)
		}
	})
}

func TestBudgetAlertLeaseLifecycle(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		org := mustCreateOrg(t, d, CreateOrgParams{Name: "Org", Slug: "org-lease"})
		ch, err := d.CreateBudgetAlertChannel(ctx, org.ID, newAlertParams(t, "c"))
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		day := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
		e := newAlertEvent(org.ID, ch.ID, day, 80)
		e.Payload = `{"id":"x"}`
		if ok, err := d.ClaimBudgetAlertEvent(ctx, e); err != nil || !ok {
			t.Fatalf("claim: %v %v", ok, err)
		}
		now := e.NextAttemptAt.Add(time.Second)

		got, err := d.LeaseDueBudgetAlertEvent(ctx, "a:1", now, time.Minute)
		if err != nil || got == nil || got.ID != e.ID || got.Payload != `{"id":"x"}` || got.Attempts != 0 {
			t.Fatalf("first lease = %+v, %v", got, err)
		}
		// Held by a:1: nobody else gets it.
		if got, err := d.LeaseDueBudgetAlertEvent(ctx, "b:1", now.Add(30*time.Second), time.Minute); err != nil || got != nil {
			t.Errorf("lease while held = %+v, %v", got, err)
		}
		// Expired: b:1 takes over.
		if got, err := d.LeaseDueBudgetAlertEvent(ctx, "b:1", now.Add(2*time.Minute), time.Minute); err != nil || got == nil {
			t.Fatalf("takeover = %+v, %v", got, err)
		}
		// The previous holder's token is stale for every operation.
		if ok, err := d.CompleteBudgetAlertEvent(ctx, e.ID, "a:1", BudgetAlertStatusSent, 1, "", time.Time{}, now); err != nil || ok {
			t.Errorf("stale token completed the event: %v %v", ok, err)
		}
		if ok, err := d.RenewBudgetAlertEventLease(ctx, e.ID, "a:1", now.Add(2*time.Minute), time.Minute); err != nil || ok {
			t.Errorf("stale token renewed the lease: %v %v", ok, err)
		}
		if err := d.ReleaseBudgetAlertEventLease(ctx, e.ID, "a:1", -1); err != nil {
			t.Fatalf("stale release: %v", err)
		}
		if got, err := d.LeaseDueBudgetAlertEvent(ctx, "c:1", now.Add(2*time.Minute+time.Second), time.Minute); err != nil || got != nil {
			t.Errorf("a stale release freed the new holder's lease: %+v, %v", got, err)
		}

		// Renewing counts the attempt atomically, before any send.
		if ok, err := d.RenewBudgetAlertEventLease(ctx, e.ID, "b:1", now.Add(2*time.Minute), time.Minute); err != nil || !ok {
			t.Fatalf("renew: %v %v", ok, err)
		}
		var attempts int
		if err := d.SQL().QueryRowContext(ctx, "SELECT attempts FROM budget_alert_events WHERE id = "+d.Dialect().Placeholder(1), e.ID).Scan(&attempts); err != nil || attempts != 1 {
			t.Fatalf("attempts after renew = %d, %v, want 1", attempts, err)
		}

		// Retry later: not due until the scheduled time.
		next := now.Add(10 * time.Minute)
		if ok, err := d.CompleteBudgetAlertEvent(ctx, e.ID, "b:1", BudgetAlertStatusPending, 1, "http_5xx", next, time.Time{}); err != nil || !ok {
			t.Fatalf("reschedule: %v %v", ok, err)
		}
		if got, err := d.LeaseDueBudgetAlertEvent(ctx, "b:2", now.Add(5*time.Minute), time.Minute); err != nil || got != nil {
			t.Errorf("lease before next attempt = %+v, %v", got, err)
		}
		got, err = d.LeaseDueBudgetAlertEvent(ctx, "c:2", next, time.Minute)
		if err != nil || got == nil || got.Attempts != 1 || got.LastErrorCode != "http_5xx" {
			t.Fatalf("lease at next attempt = %+v, %v", got, err)
		}
		// Release can undo a counted attempt and makes the event available at once.
		if ok, err := d.RenewBudgetAlertEventLease(ctx, e.ID, "c:2", next, time.Minute); err != nil || !ok {
			t.Fatalf("renew: %v %v", ok, err)
		}
		if err := d.ReleaseBudgetAlertEventLease(ctx, e.ID, "c:2", 1); err != nil {
			t.Fatalf("release: %v", err)
		}
		got, err = d.LeaseDueBudgetAlertEvent(ctx, "d:1", next, time.Minute)
		if err != nil || got == nil || got.Attempts != 1 {
			t.Fatalf("lease after release = %+v, %v", got, err)
		}
		// Finished events are never leased again.
		if ok, err := d.CompleteBudgetAlertEvent(ctx, e.ID, "d:1", BudgetAlertStatusCancelled, 1, "channel_unavailable", time.Time{}, time.Time{}); err != nil || !ok {
			t.Fatalf("cancel: %v %v", ok, err)
		}
		if got, err := d.LeaseDueBudgetAlertEvent(ctx, "d:2", next.Add(time.Hour), time.Minute); err != nil || got != nil {
			t.Errorf("lease after cancel = %+v, %v", got, err)
		}
	})
}

func TestBudgetAlertLeaseIsExclusiveUnderConcurrency(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		org := mustCreateOrg(t, d, CreateOrgParams{Name: "Org", Slug: "org-lease-conc"})
		ch, err := d.CreateBudgetAlertChannel(ctx, org.ID, newAlertParams(t, "c"))
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		day := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
		const events = 6
		for i := 0; i < events; i++ {
			e := newAlertEvent(org.ID, ch.ID, day, i+1)
			if ok, err := d.ClaimBudgetAlertEvent(ctx, e); err != nil || !ok {
				t.Fatalf("claim: %v %v", ok, err)
			}
		}
		now := time.Now().Add(time.Second)
		var mu sync.Mutex
		seen := map[string]int{}
		var wg sync.WaitGroup
		for i := 0; i < 12; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				got, err := d.LeaseDueBudgetAlertEvent(ctx, "w:"+strconv.Itoa(i), now, time.Minute)
				if err != nil {
					t.Errorf("lease: %v", err)
					return
				}
				if got != nil {
					mu.Lock()
					seen[got.ID]++
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
		if len(seen) != events {
			t.Errorf("leased %d distinct events, want %d", len(seen), events)
		}
		for id, n := range seen {
			if n != 1 {
				t.Errorf("event %s leased %d times", id, n)
			}
		}
	})
}

func TestBudgetAlertChannelCapAndConcurrentUpdates(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		org := mustCreateOrg(t, d, CreateOrgParams{Name: "Org", Slug: "org-cap"})

		var created atomic.Int32
		var wg sync.WaitGroup
		for i := 0; i < MaxBudgetAlertChannelsPerOrg+5; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, err := d.CreateBudgetAlertChannel(ctx, org.ID, newAlertParams(t, "c"))
				switch {
				case err == nil:
					created.Add(1)
				case errors.Is(err, ErrBudgetAlertChannelLimit):
				default:
					t.Errorf("create: %v", err)
				}
			}()
		}
		wg.Wait()
		if created.Load() != MaxBudgetAlertChannelsPerOrg {
			t.Errorf("created %d channels concurrently, want exactly %d", created.Load(), MaxBudgetAlertChannelsPerOrg)
		}
		if _, err := d.CreateBudgetAlertChannel(ctx, "missing-org", newAlertParams(t, "c")); !errors.Is(err, ErrNotFound) {
			t.Errorf("create for unknown org err = %v, want ErrNotFound", err)
		}

		// Updates of different columns must not overwrite each other.
		list, err := d.ListBudgetAlertChannels(ctx, org.ID)
		if err != nil || len(list) == 0 {
			t.Fatalf("list: %v", err)
		}
		id := list[0].ID
		name, off, th := "renamed", false, []int{50}
		var uw sync.WaitGroup
		for _, u := range []BudgetAlertChannelUpdate{{Name: &name}, {Enabled: &off}, {Thresholds: &th}} {
			uw.Add(1)
			go func() {
				defer uw.Done()
				if _, err := d.UpdateBudgetAlertChannel(ctx, org.ID, id, u); err != nil {
					t.Errorf("update: %v", err)
				}
			}()
		}
		uw.Wait()
		got, err := d.GetBudgetAlertChannel(ctx, org.ID, id)
		if err != nil || got.Name != "renamed" || got.Enabled || len(got.Thresholds) != 1 || got.Thresholds[0] != 50 {
			t.Errorf("after concurrent updates = %+v, %v", got, err)
		}
	})
}

func TestLeaseIsReleasedWhenTheEventCannotBeLoaded(t *testing.T) {
	t.Parallel()
	d := openMigratedDB(t) // SQLite stores any value in any column, which lets the row be unreadable
	ctx := context.Background()
	org := mustCreateOrg(t, d, CreateOrgParams{Name: "Org", Slug: "org-fetch"})
	ch, err := d.CreateBudgetAlertChannel(ctx, org.ID, newAlertParams(t, "c"))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	e := newAlertEvent(org.ID, ch.ID, time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC), 80)
	if ok, err := d.ClaimBudgetAlertEvent(ctx, e); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	if _, err := d.SQL().ExecContext(ctx, "UPDATE budget_alert_events SET attempts = 'not a number'"); err != nil {
		t.Fatalf("corrupt row: %v", err)
	}

	got, err := d.LeaseDueBudgetAlertEvent(ctx, "a:1", e.NextAttemptAt.Add(time.Second), time.Hour)
	if err == nil || got != nil {
		t.Fatalf("lease = %+v, %v, want an error", got, err)
	}
	var owner string
	var until *string
	if err := d.SQL().QueryRowContext(ctx, "SELECT lease_owner, lease_until FROM budget_alert_events").Scan(&owner, &until); err != nil {
		t.Fatalf("select: %v", err)
	}
	if owner != "" || until != nil {
		t.Errorf("lease left behind after the failed fetch: owner %q until %v", owner, until)
	}
}
