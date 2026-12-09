package db

import (
	"context"
	"log/slog"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestCanonicalTimestamp_Shapes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"sqlite current_timestamp", "2026-12-09 10:11:12", "2026-12-09T10:11:12Z"},
		{"postgres micros utc", "2026-12-09 10:11:12.123456+00", "2026-12-09T10:11:12Z"},
		{"postgres micros utc with colon", "2026-12-09 10:11:12.123456+00:00", "2026-12-09T10:11:12Z"},
		{"postgres positive offset", "2026-12-09 10:11:12.5+02", "2026-12-09T08:11:12Z"},
		{"postgres positive offset with colon", "2026-12-09 10:11:12+02:00", "2026-12-09T08:11:12Z"},
		{"postgres negative offset crosses day", "2026-12-09 22:11:12-05", "2026-12-10T03:11:12Z"},
		{"postgres half hour offset", "2026-12-09 10:11:12+05:30", "2026-12-09T04:41:12Z"},
		{"rfc3339 offset", "2026-12-09T10:11:12+02:00", "2026-12-09T08:11:12Z"},
		{"rfc3339 nano", "2026-12-09T10:11:12.999999999Z", "2026-12-09T10:11:12Z"},
		{"already canonical", "2026-12-09T10:11:12Z", "2026-12-09T10:11:12Z"},
		{"empty", "", ""},
		{"garbage passes through", "yesterday", "yesterday"},
		{"date only passes through", "2026-12-09", "2026-12-09"},
		{"invalid calendar date passes through", "2026-02-30 10:11:12", "2026-02-30 10:11:12"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := CanonicalTimestamp(tc.in); got != tc.want {
				t.Errorf("CanonicalTimestamp(%q) = %q, want %q", tc.in, got, tc.want)
			}
			if got := CanonicalTimestamp(CanonicalTimestamp(tc.in)); got != tc.want {
				t.Errorf("not idempotent for %q: %q", tc.in, got)
			}
		})
	}
}

func TestCanonicalTimestampPtr_EmptyString(t *testing.T) {
	t.Parallel()
	empty := ""
	got := CanonicalTimestampPtr(&empty)
	if got == nil || *got != "" {
		t.Errorf("CanonicalTimestampPtr(&\"\") = %v, want pointer to empty string", got)
	}
}

// TestCanonicalTimestamp_StoredRows reads rows back through the store on every
// available dialect (PostgreSQL only when VOIDLLM_TEST_POSTGRES_DSN is set)
// and checks that the canonical conversion yields the same RFC 3339 UTC
// shape for the database's own timestamps.
func TestCanonicalTimestamp_StoredRows(t *testing.T) {
	canonical := regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$`)
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		org, err := d.CreateOrg(ctx, CreateOrgParams{Name: "Canon", Slug: "canon-ts"})
		if err != nil {
			t.Fatalf("CreateOrg: %v", err)
		}
		got, err := d.GetOrg(ctx, org.ID)
		if err != nil {
			t.Fatalf("GetOrg: %v", err)
		}
		for name, raw := range map[string]string{"created_at": got.CreatedAt, "updated_at": got.UpdatedAt} {
			c := CanonicalTimestamp(raw)
			if !canonical.MatchString(c) {
				t.Errorf("%s %q -> %q, not RFC 3339 UTC", name, raw, c)
				continue
			}
			parsed, err := time.Parse(TimestampLayout, c)
			if err != nil {
				t.Fatalf("parse %q: %v", c, err)
			}
			if diff := time.Since(parsed); diff < -time.Minute || diff > time.Minute {
				t.Errorf("%s = %s is %s away from now, want a UTC instant", name, c, diff)
			}
		}
	})
}

// TestCanonicalTimestamp_UnparseableLogIsRateLimited verifies that unparseable
// values are reported at most once per interval, with the value length and
// never the value itself. It must not run in parallel: it swaps the default
// logger.
func TestCanonicalTimestamp_UnparseableLogIsRateLimited(t *testing.T) {
	var buf strings.Builder
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	canonicalWarnAt.Store(0)

	for i := 0; i < 5; i++ {
		if got := CanonicalTimestamp("not-a-time-secret"); got != "not-a-time-secret" {
			t.Fatalf("unparseable value changed to %q", got)
		}
	}
	out := buf.String()
	if n := strings.Count(out, "unknown format"); n != 1 {
		t.Fatalf("log lines = %d, want 1:\n%s", n, out)
	}
	if !strings.Contains(out, "value_length=17") || strings.Contains(out, "secret") {
		t.Errorf("log must carry the length only: %s", out)
	}

	// After the interval has passed the next value is reported again.
	canonicalWarnAt.Store(time.Now().Add(-2 * canonicalWarnInterval).UnixNano())
	CanonicalTimestamp("another")
	if n := strings.Count(buf.String(), "unknown format"); n != 2 {
		t.Errorf("log lines after the interval = %d, want 2", n)
	}
}
