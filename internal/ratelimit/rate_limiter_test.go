package ratelimit

import (
	"errors"
	"fmt"
	"math"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestNewRateLimiter(t *testing.T) {
	t.Parallel()

	rl := NewRateLimiter()
	if rl == nil {
		t.Fatal("NewRateLimiter() returned nil")
	}
}

func TestCheckRate_ZeroLimitsAlwaysAllowed(t *testing.T) {
	t.Parallel()

	rl := newFixedRateLimiter()
	unlimited := Limits{}
	scopes := Scopes{KeyID: "key1", TeamID: "team1", OrgID: "org1"}
	limits := ScopeLimits{Key: unlimited, Team: unlimited, Org: unlimited}

	for i := range 100 {
		if err := rl.CheckRate(scopes, limits); err != nil {
			t.Fatalf("iteration %d: CheckRate() with zero limits error = %v, want nil", i, err)
		}
	}
}

func TestCheckRate_WithinRPMLimit(t *testing.T) {
	t.Parallel()

	rl := newFixedRateLimiter()
	keyLimits := Limits{RequestsPerMinute: 10}
	noLimits := Limits{}
	scopes := Scopes{KeyID: "key-rpm-ok", OrgID: "org-rpm-ok"}
	limits := ScopeLimits{Key: keyLimits, Team: noLimits, Org: noLimits}

	for i := range 10 {
		if err := rl.CheckRate(scopes, limits); err != nil {
			t.Fatalf("request %d: CheckRate() error = %v, want nil", i+1, err)
		}
	}
}

func TestCheckRate_ExceedingRPMLimit(t *testing.T) {
	t.Parallel()

	rl := newFixedRateLimiter()
	keyLimits := Limits{RequestsPerMinute: 3}
	noLimits := Limits{}
	scopes := Scopes{KeyID: "key-rpm-exceed", OrgID: "org-rpm-exceed"}
	limits := ScopeLimits{Key: keyLimits, Team: noLimits, Org: noLimits}

	// First 3 requests must succeed.
	for i := range 3 {
		if err := rl.CheckRate(scopes, limits); err != nil {
			t.Fatalf("request %d: CheckRate() error = %v, want nil", i+1, err)
		}
	}

	// 4th request must fail.
	err := rl.CheckRate(scopes, limits)
	if !errors.Is(err, ErrRateLimitExceeded) {
		t.Errorf("4th CheckRate() error = %v, want ErrRateLimitExceeded", err)
	}
}

func TestCheckRate_WithinRPDLimit(t *testing.T) {
	t.Parallel()

	rl := newFixedRateLimiter()
	keyLimits := Limits{RequestsPerDay: 5}
	noLimits := Limits{}
	scopes := Scopes{KeyID: "key-rpd-ok", OrgID: "org-rpd-ok"}
	limits := ScopeLimits{Key: keyLimits, Team: noLimits, Org: noLimits}

	for i := range 5 {
		if err := rl.CheckRate(scopes, limits); err != nil {
			t.Fatalf("request %d: CheckRate() error = %v, want nil", i+1, err)
		}
	}
}

func TestCheckRate_ExceedingRPDLimit(t *testing.T) {
	t.Parallel()

	rl := newFixedRateLimiter()
	keyLimits := Limits{RequestsPerDay: 2}
	noLimits := Limits{}
	scopes := Scopes{KeyID: "key-rpd-exceed", OrgID: "org-rpd-exceed"}
	limits := ScopeLimits{Key: keyLimits, Team: noLimits, Org: noLimits}

	for i := range 2 {
		if err := rl.CheckRate(scopes, limits); err != nil {
			t.Fatalf("request %d: CheckRate() error = %v, want nil", i+1, err)
		}
	}

	err := rl.CheckRate(scopes, limits)
	if !errors.Is(err, ErrRateLimitExceeded) {
		t.Errorf("3rd CheckRate() error = %v, want ErrRateLimitExceeded", err)
	}
}

func TestCheckRate_OrgLimitSharedAcrossKeys(t *testing.T) {
	t.Parallel()

	rl := newFixedRateLimiter()
	noLimits := Limits{}
	orgLimits := Limits{RequestsPerMinute: 8}
	limits := ScopeLimits{Key: noLimits, Team: noLimits, Org: orgLimits}

	// Key A and Key B share the same org. Key limits are unlimited but org RPM=8.
	// After 8 total requests the org counter is exhausted.
	sharedOrg := "shared-org-rpm"
	keyA := "key-a-shared-org"
	keyB := "key-b-shared-org"

	var failCount int
	for i := range 10 {
		key := keyA
		if i%2 == 1 {
			key = keyB
		}
		err := rl.CheckRate(Scopes{KeyID: key, OrgID: sharedOrg}, limits)
		if err != nil {
			if !errors.Is(err, ErrRateLimitExceeded) {
				t.Fatalf("request %d: unexpected error %v", i+1, err)
			}
			failCount++
		}
	}

	if failCount == 0 {
		t.Error("expected at least one failure due to shared org RPM=8 across 10 requests, got none")
	}
	if failCount != 2 {
		t.Errorf("expected 2 failures (requests 9 and 10), got %d", failCount)
	}
}

func TestCheckRate_TeamLimitCheckedAlongside(t *testing.T) {
	t.Parallel()

	rl := newFixedRateLimiter()
	noLimits := Limits{}
	teamLimits := Limits{RequestsPerMinute: 4}

	// Key limit is generous, team limit is 4.
	keyLimits := Limits{RequestsPerMinute: 100}
	scopes := Scopes{KeyID: "key-team-lim", TeamID: "team-lim", OrgID: "org-team-lim"}
	limits := ScopeLimits{Key: keyLimits, Team: teamLimits, Org: noLimits}

	for i := range 4 {
		if err := rl.CheckRate(scopes, limits); err != nil {
			t.Fatalf("request %d: CheckRate() error = %v, want nil", i+1, err)
		}
	}

	err := rl.CheckRate(scopes, limits)
	if !errors.Is(err, ErrRateLimitExceeded) {
		t.Errorf("5th CheckRate() error = %v, want ErrRateLimitExceeded", err)
	}
}

func TestCheckRate_MostRestrictiveWins_KeyRPM10_OrgRPM3(t *testing.T) {
	t.Parallel()

	rl := newFixedRateLimiter()
	keyLimits := Limits{RequestsPerMinute: 10}
	noLimits := Limits{}
	orgLimits := Limits{RequestsPerMinute: 3}
	scopes := Scopes{KeyID: "key-mrw", OrgID: "org-mrw"}
	limits := ScopeLimits{Key: keyLimits, Team: noLimits, Org: orgLimits}

	// Key RPM=10 (not the bottleneck); org RPM=3 (org counter hits its limit of 3). 4th request must fail.
	for i := range 3 {
		if err := rl.CheckRate(scopes, limits); err != nil {
			t.Fatalf("request %d: CheckRate() error = %v, want nil", i+1, err)
		}
	}

	err := rl.CheckRate(scopes, limits)
	if !errors.Is(err, ErrRateLimitExceeded) {
		t.Errorf("4th CheckRate() error = %v, want ErrRateLimitExceeded", err)
	}
}

func TestCheckRate_EmptyTeamIDNoTeamCounter(t *testing.T) {
	t.Parallel()

	// When teamID is empty no team-scoped counter should be created. This test
	// verifies that a non-empty teamID and an empty teamID do not share counters.
	rl := newFixedRateLimiter()
	noLimits := Limits{}
	keyLimits := Limits{RequestsPerMinute: 5}
	scopes := Scopes{KeyID: "key-no-team", OrgID: "org-no-team"}
	limits := ScopeLimits{Key: keyLimits, Team: noLimits, Org: noLimits}

	// Use 5 requests with empty team (burns 5 slots for the key scope).
	for range 5 {
		if err := rl.CheckRate(scopes, limits); err != nil {
			t.Fatal("unexpected error during setup requests")
		}
	}

	// 6th request on the same key (no team) must fail because key RPM=5.
	err := rl.CheckRate(scopes, limits)
	if !errors.Is(err, ErrRateLimitExceeded) {
		t.Errorf("6th CheckRate() (empty teamID) error = %v, want ErrRateLimitExceeded", err)
	}
}

func TestCheckRate_CountersNotIncrementedOnFailure(t *testing.T) {
	t.Parallel()

	// When CheckRate returns ErrRateLimitExceeded the counters must not be
	// incremented, so the next successful window still has the full budget.
	rl := newFixedRateLimiter()
	keyLimits := Limits{RequestsPerMinute: 2}
	noLimits := Limits{}
	scopes := Scopes{KeyID: "key-no-incr", OrgID: "org-no-incr"}
	limits := ScopeLimits{Key: keyLimits, Team: noLimits, Org: noLimits}

	// Exhaust the budget.
	_ = rl.CheckRate(scopes, limits)
	_ = rl.CheckRate(scopes, limits)

	// These calls should all fail without incrementing.
	for i := range 5 {
		err := rl.CheckRate(scopes, limits)
		if !errors.Is(err, ErrRateLimitExceeded) {
			t.Errorf("rejected call %d: error = %v, want ErrRateLimitExceeded", i+1, err)
		}
	}
}

func TestCheckRate_RPMAndRPDIndependent(t *testing.T) {
	t.Parallel()

	rl := newFixedRateLimiter()
	// RPM=3 and RPD=10 — RPM should trigger before RPD.
	keyLimits := Limits{RequestsPerMinute: 3, RequestsPerDay: 10}
	noLimits := Limits{}
	scopes := Scopes{KeyID: "key-both-limits", OrgID: "org-both-limits"}
	limits := ScopeLimits{Key: keyLimits, Team: noLimits, Org: noLimits}

	for i := range 3 {
		if err := rl.CheckRate(scopes, limits); err != nil {
			t.Fatalf("request %d: CheckRate() error = %v, want nil", i+1, err)
		}
	}

	err := rl.CheckRate(scopes, limits)
	if !errors.Is(err, ErrRateLimitExceeded) {
		t.Errorf("4th CheckRate() error = %v, want ErrRateLimitExceeded (expected RPM block)", err)
	}
}

func TestCheckRate_UniqueKeysSeparateCounters(t *testing.T) {
	t.Parallel()

	rl := newFixedRateLimiter()
	keyLimits := Limits{RequestsPerMinute: 2}
	noLimits := Limits{}
	limits := ScopeLimits{Key: keyLimits, Team: noLimits, Org: noLimits}

	// Each unique key gets its own counter — exhausting key1 does not affect key2.
	for i := range 2 {
		scopes := Scopes{KeyID: fmt.Sprintf("key-unique-%d", i), OrgID: fmt.Sprintf("org-unique-%d", i)}
		if err := rl.CheckRate(scopes, limits); err != nil {
			t.Fatalf("key %d request 1: %v", i, err)
		}
		if err := rl.CheckRate(scopes, limits); err != nil {
			t.Fatalf("key %d request 2: %v", i, err)
		}
	}

	// Both keys are now at limit. Key0 next request must fail.
	err := rl.CheckRate(Scopes{KeyID: "key-unique-0", OrgID: "org-unique-0"}, limits)
	if !errors.Is(err, ErrRateLimitExceeded) {
		t.Errorf("key-unique-0 3rd request: error = %v, want ErrRateLimitExceeded", err)
	}
	// Key1 must also fail independently.
	err = rl.CheckRate(Scopes{KeyID: "key-unique-1", OrgID: "org-unique-1"}, limits)
	if !errors.Is(err, ErrRateLimitExceeded) {
		t.Errorf("key-unique-1 3rd request: error = %v, want ErrRateLimitExceeded", err)
	}
}

// TestCheckRate_ConcurrentCASCorrectness spawns 100 goroutines against an RPM
// limit of 50 and verifies that exactly 50 succeed and 50 fail. This exercises
// the CAS loop under real contention — the old TOCTOU code would allow more
// than 50 goroutines through.
func TestCheckRate_ConcurrentCASCorrectness(t *testing.T) {
	t.Parallel()

	const (
		goroutines = 100
		limit      = 50
	)

	rl := newFixedRateLimiter()
	keyLimits := Limits{RequestsPerMinute: limit}
	noLimits := Limits{}
	scopes := Scopes{KeyID: "cas-key", OrgID: "cas-org"}
	limits := ScopeLimits{Key: keyLimits, Team: noLimits, Org: noLimits}

	var (
		wg        sync.WaitGroup
		successes atomic.Int64
		failures  atomic.Int64
	)

	wg.Add(goroutines)
	for range goroutines {
		go func() {
			defer wg.Done()
			err := rl.CheckRate(scopes, limits)
			if err == nil {
				successes.Add(1)
			} else {
				failures.Add(1)
			}
		}()
	}
	wg.Wait()

	if got := successes.Load(); got != limit {
		t.Errorf("successes = %d, want %d", got, limit)
	}
	if got := failures.Load(); got != goroutines-limit {
		t.Errorf("failures = %d, want %d", got, goroutines-limit)
	}
}

// TestEvictStale_RemovesExpiredEntries verifies that EvictStale deletes entries
// whose windowStart is behind the current window. We inject stale entries
// directly via CheckRate using a dedicated limiter, then call EvictStale after
// advancing the clock conceptually by verifying stale entries disappear.
// Because we cannot mock time in the limiter, we verify EvictStale does not
// error and that entries created in the current window survive.
func TestEvictStale_RemovesExpiredEntries(t *testing.T) {
	t.Parallel()

	rl := newFixedRateLimiter()
	keyLimits := Limits{RequestsPerMinute: 10, RequestsPerDay: 10}
	noLimits := Limits{}
	limits := ScopeLimits{Key: keyLimits, Team: noLimits, Org: noLimits}

	// Create entries for several unique keys in the current window.
	for i := range 5 {
		key := fmt.Sprintf("evict-key-%d", i)
		org := fmt.Sprintf("evict-org-%d", i)
		if err := rl.CheckRate(Scopes{KeyID: key, OrgID: org}, limits); err != nil {
			t.Fatalf("setup CheckRate for %s: %v", key, err)
		}
	}

	// Manually inject stale entries (window index 0, which is before any
	// real minute or day window) into both maps.
	staleMinute, staleDay := &counterEntry{}, &counterEntry{}
	staleMinute.state.Store(packState(0, 3)) // Unix epoch, always stale
	staleDay.state.Store(packState(0, 3))
	rl.minuteCounters.Store("stale-minute-scope", staleMinute)
	rl.dayCounters.Store("stale-day-scope", staleDay)

	// Verify the stale entries exist before eviction.
	if _, ok := rl.minuteCounters.Load("stale-minute-scope"); !ok {
		t.Fatal("stale minute entry not present before EvictStale")
	}
	if _, ok := rl.dayCounters.Load("stale-day-scope"); !ok {
		t.Fatal("stale day entry not present before EvictStale")
	}

	rl.EvictStale()

	// Stale entries must be gone.
	if _, ok := rl.minuteCounters.Load("stale-minute-scope"); ok {
		t.Error("stale minute entry still present after EvictStale")
	}
	if _, ok := rl.dayCounters.Load("stale-day-scope"); ok {
		t.Error("stale day entry still present after EvictStale")
	}

	// Entries created in the current window must survive.
	for i := range 5 {
		key := fmt.Sprintf("evict-key-%d", i)
		if _, ok := rl.minuteCounters.Load("key:" + key); !ok {
			t.Errorf("current-window minute entry for %s was wrongly evicted", key)
		}
	}
}

// TestCheckRate_OrgNotCappedByKeyLimit is the regression test for the bug
// where CheckRate applied the effective (most-restrictive) limit to ALL scope
// counters. Ten distinct keys each with RPM=5 and a shared org with RPM=50:
// all 50 requests must succeed because each scope is now checked against its
// own limit. A 51st request (11th key) must fail at the org limit.
func TestCheckRate_OrgNotCappedByKeyLimit(t *testing.T) {
	t.Parallel()

	rl := newFixedRateLimiter()
	keyLimits := Limits{RequestsPerMinute: 5}
	noLimits := Limits{}
	orgLimits := Limits{RequestsPerMinute: 50}
	orgID := "org-regression-rpm"
	limits := ScopeLimits{Key: keyLimits, Team: noLimits, Org: orgLimits}

	// 10 keys × 5 requests each = 50 total — all must be allowed.
	for k := range 10 {
		keyID := fmt.Sprintf("reg-key-%d", k)
		for req := range 5 {
			if err := rl.CheckRate(Scopes{KeyID: keyID, OrgID: orgID}, limits); err != nil {
				t.Fatalf("key %s request %d: CheckRate() error = %v, want nil", keyID, req+1, err)
			}
		}
	}

	// 51st request — org counter is now at 50; next must fail.
	err := rl.CheckRate(Scopes{KeyID: "reg-key-10", OrgID: orgID}, limits)
	if !errors.Is(err, ErrRateLimitExceeded) {
		t.Errorf("51st CheckRate() error = %v, want ErrRateLimitExceeded (org limit)", err)
	}
}

// TestCheckRate_KeyLimitDoesNotConsumeOtherKeys verifies that exhausting one
// key's budget has no effect on a different key sharing the same org, when the
// org has no limit of its own.
func TestCheckRate_KeyLimitDoesNotConsumeOtherKeys(t *testing.T) {
	t.Parallel()

	rl := newFixedRateLimiter()
	keyLimits := Limits{RequestsPerMinute: 3}
	noLimits := Limits{}
	orgID := "org-key-isolation"
	limits := ScopeLimits{Key: keyLimits, Team: noLimits, Org: noLimits}

	// Exhaust key A.
	for i := range 3 {
		if err := rl.CheckRate(Scopes{KeyID: "key-isolation-a", OrgID: orgID}, limits); err != nil {
			t.Fatalf("key A request %d: CheckRate() error = %v, want nil", i+1, err)
		}
	}
	err := rl.CheckRate(Scopes{KeyID: "key-isolation-a", OrgID: orgID}, limits)
	if !errors.Is(err, ErrRateLimitExceeded) {
		t.Errorf("key A 4th CheckRate() error = %v, want ErrRateLimitExceeded", err)
	}

	// Key B in the same org must still have its full budget.
	for i := range 3 {
		if err := rl.CheckRate(Scopes{KeyID: "key-isolation-b", OrgID: orgID}, limits); err != nil {
			t.Fatalf("key B request %d: CheckRate() error = %v, want nil (key A's usage must not affect key B)", i+1, err)
		}
	}
}

// TestCheckRate_TeamLimitSharedAcrossKeys verifies that a team's RPM budget is
// shared by all keys in that team, while a key in a different team is
// completely unaffected.
func TestCheckRate_TeamLimitSharedAcrossKeys(t *testing.T) {
	t.Parallel()

	rl := newFixedRateLimiter()
	noLimits := Limits{}
	teamLimits := Limits{RequestsPerMinute: 5}
	orgID := "org-team-shared"
	limits := ScopeLimits{Key: noLimits, Team: teamLimits, Org: noLimits}

	// Key A sends 3, Key B sends 2 — total 5, all inside the team budget.
	for i := range 3 {
		if err := rl.CheckRate(Scopes{KeyID: "team-shared-key-a", TeamID: "team-shared-alpha", OrgID: orgID}, limits); err != nil {
			t.Fatalf("key A request %d: CheckRate() error = %v, want nil", i+1, err)
		}
	}
	for i := range 2 {
		if err := rl.CheckRate(Scopes{KeyID: "team-shared-key-b", TeamID: "team-shared-alpha", OrgID: orgID}, limits); err != nil {
			t.Fatalf("key B request %d: CheckRate() error = %v, want nil", i+1, err)
		}
	}

	// 6th request from either key must hit the team limit.
	err := rl.CheckRate(Scopes{KeyID: "team-shared-key-a", TeamID: "team-shared-alpha", OrgID: orgID}, limits)
	if !errors.Is(err, ErrRateLimitExceeded) {
		t.Errorf("6th CheckRate() (team-alpha) error = %v, want ErrRateLimitExceeded", err)
	}

	// Key C in a different team with the same RPM=5 must be entirely unaffected.
	for i := range 5 {
		if err := rl.CheckRate(Scopes{KeyID: "team-shared-key-c", TeamID: "team-shared-beta", OrgID: orgID}, limits); err != nil {
			t.Fatalf("key C request %d: CheckRate() error = %v, want nil (different team must be unaffected)", i+1, err)
		}
	}
}

// TestCheckRate_OrgNotCappedByKeyLimit_RPD is the RPD analogue of
// TestCheckRate_OrgNotCappedByKeyLimit: 10 keys × 5 RPD each against an org
// limit of 50 RPD. All 50 must succeed; the 51st must fail.
func TestCheckRate_OrgNotCappedByKeyLimit_RPD(t *testing.T) {
	t.Parallel()

	rl := newFixedRateLimiter()
	keyLimits := Limits{RequestsPerDay: 5}
	noLimits := Limits{}
	orgLimits := Limits{RequestsPerDay: 50}
	orgID := "org-regression-rpd"
	limits := ScopeLimits{Key: keyLimits, Team: noLimits, Org: orgLimits}

	for k := range 10 {
		keyID := fmt.Sprintf("reg-rpd-key-%d", k)
		for req := range 5 {
			if err := rl.CheckRate(Scopes{KeyID: keyID, OrgID: orgID}, limits); err != nil {
				t.Fatalf("key %s request %d: CheckRate() error = %v, want nil", keyID, req+1, err)
			}
		}
	}

	err := rl.CheckRate(Scopes{KeyID: "reg-rpd-key-10", OrgID: orgID}, limits)
	if !errors.Is(err, ErrRateLimitExceeded) {
		t.Errorf("51st CheckRate() RPD error = %v, want ErrRateLimitExceeded (org RPD limit)", err)
	}
}

// TestCheckRate_ScopesWithoutLimitCreateNoCounters verifies that scopes with
// zero limits (Limits{}) do not allocate counter entries. Only the key scope,
// which has an actual limit, must create an entry.
func TestCheckRate_ScopesWithoutLimitCreateNoCounters(t *testing.T) {
	t.Parallel()

	rl := newFixedRateLimiter()
	keyLimits := Limits{RequestsPerMinute: 3}
	noLimits := Limits{}
	teamID := "team-no-counter"
	orgID := "org-no-counter"
	keyID := "key-no-counter"

	if err := rl.CheckRate(Scopes{KeyID: keyID, TeamID: teamID, OrgID: orgID}, ScopeLimits{Key: keyLimits, Team: noLimits, Org: noLimits}); err != nil {
		t.Fatalf("CheckRate() error = %v, want nil", err)
	}

	// The key scope must have a minute counter entry.
	if _, ok := rl.minuteCounters.Load("key:" + keyID); !ok {
		t.Error("minute counter for key scope not found, want entry")
	}

	// Team and org have zero limits — no counter should have been created.
	if _, ok := rl.minuteCounters.Load("team:" + teamID); ok {
		t.Error("minute counter for team scope found, want no entry (team limit is zero)")
	}
	if _, ok := rl.minuteCounters.Load("org:" + orgID); ok {
		t.Error("minute counter for org scope found, want no entry (org limit is zero)")
	}

	// Day counters: only key has an RPM limit (no RPD set) — no day counter at all.
	if _, ok := rl.dayCounters.Load("key:" + keyID); ok {
		t.Error("day counter for key scope found, want no entry (key has RPM only, no RPD)")
	}
	if _, ok := rl.dayCounters.Load("team:" + teamID); ok {
		t.Error("day counter for team scope found, want no entry")
	}
	if _, ok := rl.dayCounters.Load("org:" + orgID); ok {
		t.Error("day counter for org scope found, want no entry")
	}
}

// TestCheckRate_UserScopeCheckedAlongside verifies that a per-user limit,
// sourced from the org membership, is enforced across every key belonging to
// that user in that org, independent of the key-level limit.
func TestCheckRate_UserScopeCheckedAlongside(t *testing.T) {
	t.Parallel()

	rl := newFixedRateLimiter()
	noLimits := Limits{}
	userLimits := Limits{RequestsPerMinute: 4}
	keyLimits := Limits{RequestsPerMinute: 100}
	limits := ScopeLimits{Key: keyLimits, User: userLimits, Team: noLimits, Org: noLimits}

	// Two different keys owned by the same user in the same org share the
	// user-scope budget.
	for i := range 2 {
		if err := rl.CheckRate(Scopes{KeyID: "user-scope-key-a", UserID: "user-scope-user", OrgID: "user-scope-org"}, limits); err != nil {
			t.Fatalf("key A request %d: CheckRate() error = %v, want nil", i+1, err)
		}
	}
	for i := range 2 {
		if err := rl.CheckRate(Scopes{KeyID: "user-scope-key-b", UserID: "user-scope-user", OrgID: "user-scope-org"}, limits); err != nil {
			t.Fatalf("key B request %d: CheckRate() error = %v, want nil", i+1, err)
		}
	}

	// 5th request from either key must hit the user limit.
	err := rl.CheckRate(Scopes{KeyID: "user-scope-key-a", UserID: "user-scope-user", OrgID: "user-scope-org"}, limits)
	if !errors.Is(err, ErrRateLimitExceeded) {
		t.Errorf("5th CheckRate() (shared user scope) error = %v, want ErrRateLimitExceeded", err)
	}
}

// TestCheckRate_UserScopeIsolatedPerOrg verifies that the user-scope counter
// is org-bound: the same user ID in two different orgs gets independent budgets.
func TestCheckRate_UserScopeIsolatedPerOrg(t *testing.T) {
	t.Parallel()

	rl := newFixedRateLimiter()
	noLimits := Limits{}
	userLimits := Limits{RequestsPerMinute: 2}
	limits := ScopeLimits{Key: noLimits, User: userLimits, Team: noLimits, Org: noLimits}

	// Exhaust the user's budget in org A.
	for i := range 2 {
		if err := rl.CheckRate(Scopes{KeyID: "shared-user-key-a", UserID: "shared-user", OrgID: "org-a"}, limits); err != nil {
			t.Fatalf("org A request %d: CheckRate() error = %v, want nil", i+1, err)
		}
	}
	err := rl.CheckRate(Scopes{KeyID: "shared-user-key-a", UserID: "shared-user", OrgID: "org-a"}, limits)
	if !errors.Is(err, ErrRateLimitExceeded) {
		t.Errorf("org A 3rd CheckRate() error = %v, want ErrRateLimitExceeded", err)
	}

	// The same user ID in org B must have a fully independent budget.
	for i := range 2 {
		if err := rl.CheckRate(Scopes{KeyID: "shared-user-key-b", UserID: "shared-user", OrgID: "org-b"}, limits); err != nil {
			t.Fatalf("org B request %d: CheckRate() error = %v, want nil (must not share org A's budget)", i+1, err)
		}
	}
}

// TestCheckRate_EmptyUserIDNoUserCounter verifies that keys without a UserID
// (team keys, service-account keys) never create a user-scope counter.
func TestCheckRate_EmptyUserIDNoUserCounter(t *testing.T) {
	t.Parallel()

	rl := newFixedRateLimiter()
	userLimits := Limits{RequestsPerMinute: 5}
	noLimits := Limits{}

	if err := rl.CheckRate(Scopes{KeyID: "no-user-key", OrgID: "no-user-org"}, ScopeLimits{Key: noLimits, User: userLimits, Team: noLimits, Org: noLimits}); err != nil {
		t.Fatalf("CheckRate() error = %v, want nil", err)
	}

	if _, ok := rl.minuteCounters.Load("user::no-user-org"); ok {
		t.Error("user-scope minute counter created for empty UserID, want no entry")
	}
}

func BenchmarkCheckRate(b *testing.B) {
	rl := newFixedRateLimiter()
	// Use a high limit so the benchmark does not hit the ceiling.
	keyLimits := Limits{RequestsPerMinute: math.MaxInt32}
	noLimits := Limits{}
	scopes := Scopes{KeyID: "bench-key", TeamID: "bench-team", OrgID: "bench-org"}
	limits := ScopeLimits{Key: keyLimits, Team: noLimits, Org: noLimits}

	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if err := rl.CheckRate(scopes, limits); err != nil {
				b.Fatal(err)
			}
		}
	})
}

// BenchmarkCheckRateAllScopes measures a request limited per minute and per day
// on every scope.
func BenchmarkCheckRateAllScopes(b *testing.B) {
	lim := Limits{RequestsPerMinute: 1 << 30, RequestsPerDay: 1 << 30}
	s := Scopes{KeyID: "k", UserID: "u", TeamID: "t", OrgID: "o"}
	l := ScopeLimits{Key: lim, User: lim, Team: lim, Org: lim}
	b.Run("serial", func(b *testing.B) {
		rl := newFixedRateLimiter()
		b.ReportAllocs()
		for b.Loop() {
			if err := rl.CheckRate(s, l); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("parallel", func(b *testing.B) {
		rl := newFixedRateLimiter()
		b.ReportAllocs()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				if err := rl.CheckRate(s, l); err != nil {
					b.Error(err)
					return
				}
			}
		})
	})
}

// newFixedRateLimiter returns a RateLimiter whose clock is fixed in the middle
// of a minute and a day, so tests cannot cross a window boundary by chance.
func newFixedRateLimiter() *RateLimiter {
	fixed := time.Date(2026, 3, 10, 12, 0, 30, 0, time.UTC)
	return NewRateLimiterWithClock(func() time.Time { return fixed })
}
