package storedtime

import (
	"testing"
	"time"
)

func TestFormat(t *testing.T) {
	t.Parallel()
	zone := time.FixedZone("east", 2*60*60)
	tests := []struct {
		name string
		in   time.Time
		want string
	}{
		{"utc", time.Date(2026, 9, 26, 21, 23, 17, 0, time.UTC), "2026-09-26T21:23:17Z"},
		{"other zone, across midnight", time.Date(2027, 1, 1, 1, 30, 0, 0, zone), "2026-12-31T23:30:00Z"},
		{"fraction is cut, not rounded", time.Date(2026, 1, 2, 3, 4, 5, 999999999, time.UTC), "2026-01-02T03:04:05Z"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := Format(tt.in)
			if got != tt.want {
				t.Errorf("Format = %q, want %q", got, tt.want)
			}
			if _, err := time.Parse(Layout, got); err != nil {
				t.Errorf("result does not parse with Layout: %v", err)
			}
		})
	}
}
