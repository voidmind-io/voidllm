package userauth

import (
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/db"
)

// TestRememberIgnoresAnInvalidatedEpoch proves a reader or refresh that began
// before a disconnect or reconnect cannot put its token back into memory
// afterwards.
func TestRememberIgnoresAnInvalidatedEpoch(t *testing.T) {
	t.Parallel()
	s := NewService(Config{})
	pair := pairKey("server", "user")
	b := db.OAuthUserBinding{ServerURL: "https://rs.example/mcp"}
	m := memoryToken{access: "stale", loaded: time.Now(), binding: b}

	started := s.epochOf(pair)
	s.forget("server", "user") // disconnect or reconnect while the reader is in flight
	s.remember(pair, b, m, started)
	if len(s.memory) != 0 {
		t.Fatal("a result of a reader that began before the invalidation was published")
	}
	s.remember(pair, b, m, s.epochOf(pair))
	if len(s.memory) != 1 {
		t.Fatal("a reader that began after the invalidation could not publish")
	}
	// Another binding of the same pair is a separate entry.
	other := db.OAuthUserBinding{ServerURL: "https://rs.example/other"}
	s.remember(pair, other, m, s.epochOf(pair))
	if len(s.memory) != 2 {
		t.Errorf("entries = %d, want one per binding", len(s.memory))
	}
	// An invalidation of the pair drops every binding's entry.
	s.forget("server", "user")
	if len(s.memory) != 0 {
		t.Errorf("forget left %d entries", len(s.memory))
	}
}
