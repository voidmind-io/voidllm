package usage

import (
	"sync"
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/ratelimit"
)

type recordedAdd struct {
	scopes ratelimit.Scopes
	mask   ratelimit.ScopeMask
	tokens int64
}

type fakeTokenRecorder struct {
	mu   sync.Mutex
	adds []recordedAdd
}

func (f *fakeTokenRecorder) AddTokens(s ratelimit.Scopes, mask ratelimit.ScopeMask, tokens int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.adds = append(f.adds, recordedAdd{s, mask, tokens})
}

func TestLogger_TokenRateRecorder(t *testing.T) {
	t.Parallel()
	d := openTestDB(t, "file:usage_tpm?mode=memory&cache=shared")
	l := newTestLogger(d, config.UsageConfig{BufferSize: 10})
	rec := &fakeTokenRecorder{}
	l.SetTokenRateRecorder(rec)
	l.Start()
	defer l.Stop()

	mask := ratelimit.ScopeKey | ratelimit.ScopeOrg
	base := Event{KeyID: "k", BudgetKeyID: "root", OrgID: "o", TeamID: "t", UserID: "u", ModelName: "m"}

	counted := base
	counted.TotalTokens, counted.CachedReadTokens, counted.TokenRateScopes = 1000, 300, mask
	l.Log(counted)

	allCached := base
	allCached.TotalTokens, allCached.CachedReadTokens, allCached.TokenRateScopes = 200, 500, mask
	l.Log(allCached)

	noScopes := base
	noScopes.TotalTokens = 900
	l.Log(noScopes)

	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.adds) != 1 {
		t.Fatalf("adds = %+v, want exactly one", rec.adds)
	}
	got := rec.adds[0]
	if got.tokens != 700 || got.mask != mask {
		t.Errorf("add = %+v, want 700 tokens for mask %b (cache reads excluded)", got, mask)
	}
	if got.scopes != (ratelimit.Scopes{KeyID: "k", BudgetKeyID: "root", UserID: "u", TeamID: "t", OrgID: "o"}) {
		t.Errorf("scopes = %+v", got.scopes)
	}
}
