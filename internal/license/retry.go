// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package license

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"strconv"
	"strings"
	"time"
)

// retrySetting holds the shared retry slot of the heartbeat as
// "<earliest next attempt>|<attempts without success>". All instances of one
// installation follow it, so a license server that is down is not asked once
// per instance.
const retrySetting = "heartbeat_retry"

// retrySchedule is the pause after the first, second, third and every further
// failed heartbeat.
var retrySchedule = [...]time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour}

// jitterShare is the largest share of a pause added on top of it, so that
// instances do not wake at the same moment.
const jitterShare = 0.1

// beatState is what one heartbeat goroutine remembers between beats. It is not
// safe for concurrent use.
type beatState struct {
	// failures counts the attempts without success.
	failures int
	// counted is set once the running attempt is among the failures.
	counted bool
	// slot is the retry slot this instance claimed for the running attempt,
	// empty when it claimed none.
	slot string
	// unsaved is a renewal that is in force but could not be stored.
	unsaved *unsavedKey
}

// unsavedKey is a renewal waiting to be stored in place of the value old.
type unsavedKey struct{ old, key string }

// retryDelay returns the pause after the given number of failed attempts.
func retryDelay(failures int) time.Duration {
	return retrySchedule[min(max(failures, 1), len(retrySchedule))-1]
}

// jittered returns wait plus a random part of up to jitterShare of base.
func (cfg HeartbeatConfig) jittered(wait, base time.Duration) time.Duration {
	random := cfg.random
	if random == nil {
		random = rand.Float64
	}
	return wait + time.Duration(random()*jitterShare*float64(base))
}

func (cfg HeartbeatConfig) currentTime() time.Time {
	if cfg.now != nil {
		return cfg.now()
	}
	return time.Now()
}

func formatRetrySlot(after time.Time, failures int) string {
	return after.UTC().Format(time.RFC3339) + "|" + strconv.Itoa(failures)
}

func parseRetrySlot(raw string) (after time.Time, failures int, ok bool) {
	at, count, found := strings.Cut(raw, "|")
	if !found {
		return time.Time{}, 0, false
	}
	after, err := time.Parse(time.RFC3339, at)
	if err != nil {
		return time.Time{}, 0, false
	}
	failures, err = strconv.Atoi(count)
	if err != nil || failures < 0 {
		return time.Time{}, 0, false
	}
	return after, failures, true
}

// claim reserves the next attempt for this instance before the request is sent.
// When another instance holds the slot it returns false and how long to wait.
// A database that cannot be used does not block the attempt.
func (s *beatState) claim(ctx context.Context, cfg HeartbeatConfig) (time.Duration, bool) {
	s.slot = ""
	if cfg.DB == nil {
		return 0, true
	}
	raw, err := cfg.DB.GetSetting(ctx, retrySetting)
	if err != nil {
		cfg.Log.LogAttrs(ctx, slog.LevelDebug, "failed to read heartbeat retry slot, proceeding",
			slog.String("error", err.Error()))
		return 0, true
	}
	now := cfg.currentTime()
	after, failures, ok := parseRetrySlot(raw)
	// A slot further ahead than the longest pause comes from a wrong clock.
	if wait := after.Sub(now); ok && wait > 0 && wait <= retrySchedule[len(retrySchedule)-1] {
		return cfg.jittered(wait, retryDelay(failures)), false
	}
	next := failures + 1
	slot := formatRetrySlot(now.Add(retryDelay(next)), next)
	claimed, err := cfg.DB.CompareAndSwapSetting(ctx, retrySetting, raw, slot)
	if err != nil {
		cfg.Log.LogAttrs(ctx, slog.LevelDebug, "failed to claim heartbeat retry slot, proceeding",
			slog.String("error", err.Error()))
		return 0, true
	}
	if !claimed {
		return cfg.jittered(retryDelay(1), retryDelay(1)), false
	}
	// Only a claim that was written replaces the count of this instance: on a
	// database that refuses writes its own count keeps growing.
	s.failures, s.slot = failures, slot
	return 0, true
}

// failed records a failed attempt and returns how long to wait. A failure that
// another try will not change is retried only at the longest pause.
func (s *beatState) failed(ctx context.Context, cfg HeartbeatConfig, retryable bool) time.Duration {
	s.failures++
	if !retryable {
		s.failures = max(s.failures, len(retrySchedule))
	}
	s.counted = true
	delay := retryDelay(s.failures)
	// Only the slot this instance claimed is moved: one that changed meanwhile
	// belongs to another instance or was cleared for a new key.
	if cfg.DB != nil && s.slot != "" {
		slot := formatRetrySlot(cfg.currentTime().Add(delay), s.failures)
		if _, err := cfg.DB.CompareAndSwapSetting(ctx, retrySetting, s.slot, slot); err != nil {
			cfg.Log.LogAttrs(ctx, slog.LevelDebug, "failed to write heartbeat retry slot",
				slog.String("error", err.Error()))
		}
	}
	return cfg.jittered(delay, delay)
}

// succeeded clears the failures and the shared slot.
func (s *beatState) succeeded(ctx context.Context, cfg HeartbeatConfig) {
	s.failures = 0
	if cfg.DB == nil {
		return
	}
	if err := cfg.DB.SetSetting(ctx, retrySetting, ""); err != nil {
		cfg.Log.LogAttrs(ctx, slog.LevelDebug, "failed to clear heartbeat retry slot",
			slog.String("error", err.Error()))
	}
}

// flush stores a renewal that could not be stored earlier. It returns false
// while the database still refuses it.
func (s *beatState) flush(ctx context.Context, holder *Holder, cfg HeartbeatConfig) bool {
	u := s.unsaved
	if u == nil || holder.Key() != u.key {
		s.unsaved = nil
		return true
	}
	stored, err := cfg.DB.CompareAndSwapSetting(ctx, licenseSetting, u.old, u.key)
	if err != nil {
		cfg.Log.LogAttrs(ctx, slog.LevelWarn, "failed to persist refreshed license to database",
			slog.String("error", err.Error()))
		return false
	}
	s.unsaved = nil
	if stored && cfg.OnRenewed != nil {
		cfg.OnRenewed(ctx)
	}
	return true
}
