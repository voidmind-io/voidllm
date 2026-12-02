package db

import (
	"context"
	"errors"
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

		p.Name = "renamed"
		p.Enabled = false
		p.Scopes = nil
		upd, err := d.UpdateBudgetAlertChannel(ctx, org.ID, ch.ID, p)
		if err != nil {
			t.Fatalf("Update: %v", err)
		}
		if upd.Name != "renamed" || upd.Enabled || len(upd.Scopes) != 0 {
			t.Errorf("updated = %+v", upd)
		}
		if _, err := d.UpdateBudgetAlertChannel(ctx, other.ID, ch.ID, p); !errors.Is(err, ErrNotFound) {
			t.Errorf("cross-org Update err = %v, want ErrNotFound", err)
		}

		enabled, err := d.ListEnabledBudgetAlertChannels(ctx)
		if err != nil || len(enabled) != 0 {
			t.Errorf("ListEnabled = %d, %v, want 0", len(enabled), err)
		}
		p.Enabled = true
		if _, err := d.UpdateBudgetAlertChannel(ctx, org.ID, ch.ID, p); err != nil {
			t.Fatalf("Update enable: %v", err)
		}
		enabled, err = d.ListEnabledBudgetAlertChannels(ctx)
		if err != nil || len(enabled) != 1 {
			t.Errorf("ListEnabled = %d, %v, want 1", len(enabled), err)
		}

		n, err := d.CountBudgetAlertChannels(ctx, org.ID)
		if err != nil || n != 1 {
			t.Errorf("Count = %d, %v", n, err)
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
		if _, err := d.UpdateBudgetAlertChannel(ctx, org.ID, ch.ID, p); !errors.Is(err, ErrNotFound) {
			t.Errorf("Update deleted err = %v", err)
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
		if err := d.UpdateBudgetAlertEventDelivery(ctx, e1.ID, BudgetAlertStatusSent, 1, "", now); err != nil {
			t.Fatalf("update sent: %v", err)
		}
		if err := d.UpdateBudgetAlertEventDelivery(ctx, e2.ID, BudgetAlertStatusFailed, 3, "http_5xx", now); err != nil {
			t.Fatalf("update failed: %v", err)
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
