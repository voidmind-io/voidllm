// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package license

import (
	"testing"
	"time"
)

// A renewal that arrives while a decision is being made waits for it, and then
// applies only when the decision kept the key the renewal was asked for.
func TestReconcileHoldsBackRefresh(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		install bool
		want    string
	}{
		"key kept":     {false, "renewed"},
		"key replaced": {true, "other"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := NewHolder(communityLicense{})
			h.seedKey("old")
			done := make(chan error, 1)
			h.Reconcile(func(active string) (License, string, bool) {
				if h.keyMu.TryLock() {
					h.keyMu.Unlock()
					t.Error("a renewal could be applied during the decision")
				}
				go func() {
					_, err := h.refresh("old", "renewed", communityLicense{}, nil)
					done <- err
				}()
				return communityLicense{}, "other", tc.install
			})
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("the renewal did not finish")
			}
			if got := h.Key(); got != tc.want {
				t.Errorf("key = %q, want %q", got, tc.want)
			}
		})
	}
}

// The ended trial is recorded before anyone else can act on the swap.
func TestEndTrialRecordsUnderLock(t *testing.T) {
	t.Parallel()
	h := NewHolder(&enterpriseLicense{trial: true})
	h.seedKey("trial")
	recorded := false
	if !h.endTrialFor("trial", func(*enterpriseLicense) {
		recorded = true
		if h.keyMu.TryLock() {
			h.keyMu.Unlock()
			t.Error("the swap is visible before it is recorded")
		}
	}) || !recorded {
		t.Fatal("the trial was not ended and recorded")
	}
}
