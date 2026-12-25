package ner

import (
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// newTestCache returns a cache on a fixed clock, which the test moves, and
// closes it at the end of the test.
func newTestCache(t *testing.T, ttl time.Duration, max int) (*Cache, *time.Time) {
	c := NewCache([]byte("0123456789abcdef0123456789abcdef"), CacheOptions{TTL: ttl, MaxEntries: max})
	now := time.Unix(1_700_000_000, 0)
	c.now = func() time.Time { return now }
	t.Cleanup(c.Close)
	return c, &now
}

var testLabels = []string{"PERSON", "ORG"}

func TestCache_HitMissAndCopy(t *testing.T) {
	c, _ := newTestCache(t, time.Minute, 10)
	key := c.Key("org-1", "sha", testLabels, 0.5, "Anna Berger")
	if _, ok := c.Get(key); ok {
		t.Fatal("hit on an empty cache")
	}
	want := []Span{{Start: 0, End: 11, Type: "NAME", Score: 0.9}}
	c.Put(key, want)
	got, ok := c.Get(key)
	if !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("Get = %v %v, want %v", got, ok, want)
	}
	got[0].Start = 5
	again, _ := c.Get(key)
	if again[0].Start != 0 {
		t.Error("a caller changed the cached spans")
	}
	want[0].End = 99
	again, _ = c.Get(key)
	if again[0].End != 11 {
		t.Error("changing the stored slice changed the cache")
	}
}

func TestCache_EmptyResultIsCached(t *testing.T) {
	c, _ := newTestCache(t, time.Minute, 10)
	key := c.Key("org", "sha", testLabels, 0.5, "kein Name hier")
	c.Put(key, nil)
	if _, ok := c.Get(key); !ok {
		t.Error("a text without spans was not cached")
	}
}

func TestCache_TTL(t *testing.T) {
	c, now := newTestCache(t, time.Minute, 10)
	key := c.Key("org", "sha", testLabels, 0.5, "text")
	c.Put(key, nil)
	*now = now.Add(59 * time.Second)
	if _, ok := c.Get(key); !ok {
		t.Error("entry expired early")
	}
	// The hit extended the lifetime by the TTL.
	*now = now.Add(time.Minute)
	if _, ok := c.Get(key); ok {
		t.Error("entry served after its TTL")
	}
	if c.Len() != 0 {
		t.Errorf("expired entry still counted: %d", c.Len())
	}
}

// fakeTimer stands in for the timer of a cache and records what it was set to.
type fakeTimer struct {
	delay   time.Duration
	fire    func()
	stopped int
}

func (f *fakeTimer) after(d time.Duration, fire func()) func() bool {
	f.delay, f.fire = d, fire
	return func() bool { f.stopped++; return true }
}

// run advances the clock to the time the timer is set for and runs it.
func (f *fakeTimer) run(now *time.Time) {
	*now = now.Add(f.delay)
	fire := f.fire
	f.fire = nil
	fire()
}

func newTimedCache(t *testing.T, ttl time.Duration, max int) (*Cache, *time.Time, *fakeTimer) {
	c, now := newTestCache(t, ttl, max)
	timer := &fakeTimer{}
	c.after = timer.after
	return c, now, timer
}

func testKey(c *Cache, i int) [32]byte {
	return c.Key("org", "sha", testLabels, 0.5, fmt.Sprint("text", i))
}

func TestCache_HitExtendsLifetimeUpToTheLimit(t *testing.T) {
	c, now, _ := newTimedCache(t, 10*time.Minute, 10)
	key := testKey(c, 0)
	stored := *now
	c.Put(key, nil)
	// A hit every nine minutes keeps the entry for six times the TTL.
	for now.Sub(stored) < 54*time.Minute {
		*now = now.Add(9 * time.Minute)
		if _, ok := c.Get(key); !ok {
			t.Fatalf("expired after %v of use", now.Sub(stored))
		}
	}
	*now = stored.Add(time.Hour - time.Nanosecond)
	if _, ok := c.Get(key); !ok {
		t.Fatal("expired before the limit")
	}
	*now = stored.Add(time.Hour)
	if _, ok := c.Get(key); ok {
		t.Fatal("served after the limit")
	}
	// Storing again starts over.
	c.Put(key, nil)
	*now = now.Add(9 * time.Minute)
	if _, ok := c.Get(key); !ok {
		t.Fatal("a new entry kept the old limit")
	}
}

func TestCache_ExpiredEntriesAreRemovedWithoutALookup(t *testing.T) {
	c, now, timer := newTimedCache(t, 10*time.Minute, 10)
	c.Put(testKey(c, 0), nil)
	if timer.delay != 10*time.Minute+time.Second {
		t.Fatalf("timer set to %v", timer.delay)
	}
	*now = now.Add(5 * time.Minute)
	c.Put(testKey(c, 1), nil)
	c.Put(testKey(c, 2), nil)
	if _, ok := c.Get(testKey(c, 1)); !ok {
		t.Fatal("entry missing")
	}
	// The first entry goes, the others stay, and the timer is set for them.
	*now = now.Add(-5 * time.Minute)
	timer.run(now)
	if c.Len() != 2 {
		t.Fatalf("Len = %d after the first expiry", c.Len())
	}
	timer.run(now)
	if c.Len() != 0 || timer.fire != nil {
		t.Fatalf("Len = %d, timer pending %v", c.Len(), timer.fire != nil)
	}
}

func TestCache_SweepFollowsAHit(t *testing.T) {
	c, now, timer := newTimedCache(t, 10*time.Minute, 10)
	c.Put(testKey(c, 0), nil)
	*now = now.Add(5 * time.Minute)
	if _, ok := c.Get(testKey(c, 0)); !ok {
		t.Fatal("entry missing")
	}
	*now = now.Add(-5 * time.Minute)
	// The timer of the first lifetime fires early and is set again.
	timer.run(now)
	if c.Len() != 1 || timer.fire == nil {
		t.Fatalf("Len = %d, timer pending %v", c.Len(), timer.fire != nil)
	}
	timer.run(now)
	if c.Len() != 0 {
		t.Fatalf("Len = %d", c.Len())
	}
}

func TestCache_SweepRemovesInBatches(t *testing.T) {
	const n = 2*sweepBatch + 3
	c, now, timer := newTimedCache(t, time.Minute, n)
	for i := range n {
		c.Put(testKey(c, i), nil)
	}
	for _, want := range []int{sweepBatch + 3, 3, 0} {
		timer.run(now)
		if c.Len() != want {
			t.Fatalf("Len = %d, want %d", c.Len(), want)
		}
		if want > 0 && timer.delay > time.Second {
			t.Fatalf("the rest waits %v", timer.delay)
		}
	}
}

// The queue of expiries holds exactly the entries of the cache, whatever
// removes them.
func TestCache_QueueFollowsEvictionAndReplacement(t *testing.T) {
	c, now, timer := newTimedCache(t, time.Minute, 20)
	for i := range 3000 {
		switch i % 3 {
		case 0, 1:
			c.Put(testKey(c, i%37), nil)
		default:
			c.Get(testKey(c, i%11))
		}
		*now = now.Add(time.Duration(i%7) * time.Second)
		if i%50 == 0 {
			c.sweep()
		}
		if len(c.due) != c.order.Len() || len(c.entries) != c.order.Len() || c.order.Len() > 20 {
			t.Fatalf("step %d: queue %d, list %d, map %d", i, len(c.due), c.order.Len(), len(c.entries))
		}
		for k, el := range c.due {
			e := entryOf(el)
			if e.index != k || c.entries[e.key] != el || e.queued.After(e.expires) || (k > 0 && e.queued.Before(entryOf(c.due[(k-1)/2]).queued)) {
				t.Fatalf("step %d: queue out of order at %d", i, k)
			}
		}
	}
	for timer.fire != nil {
		timer.run(now)
	}
	if c.Len() != 0 {
		t.Fatalf("Len = %d", c.Len())
	}
}

func TestCache_CloseStopsTheTimer(t *testing.T) {
	c, now, timer := newTimedCache(t, time.Minute, 10)
	c.Put(testKey(c, 0), nil)
	pending := timer.fire
	c.Close()
	if timer.stopped != 1 {
		t.Fatalf("stopped %d times", timer.stopped)
	}
	// A run that had already started does nothing and sets no timer.
	timer.fire = nil
	*now = now.Add(time.Hour)
	pending()
	c.Put(testKey(c, 1), nil)
	if timer.fire != nil || c.Len() != 0 {
		t.Fatal("a closed cache set a timer or kept an entry")
	}
}

// The real timer removes an entry that nobody looks up. The clock of the cache
// stands still until the timer fires, and then shows the time it was set for.
func TestCache_RealTimerRemoves(t *testing.T) {
	c := NewCache([]byte("0123456789abcdef0123456789abcdef"), CacheOptions{TTL: time.Millisecond, MaxEntries: 10})
	defer c.Close()
	var passed atomic.Int64
	start := time.Unix(1_700_000_000, 0)
	c.now = func() time.Time { return start.Add(time.Duration(passed.Load())) }
	ran := make(chan struct{}, 1)
	after := c.after
	c.after = func(d time.Duration, f func()) func() bool {
		return after(d, func() {
			passed.Add(int64(d))
			f()
			ran <- struct{}{}
		})
	}
	c.Put(testKey(c, 0), nil)
	select {
	case <-ran:
	case <-time.After(4 * time.Second):
		t.Fatal("the timer did not run")
	}
	if c.Len() != 0 {
		t.Fatalf("Len = %d", c.Len())
	}
}

func TestCache_LRUEviction(t *testing.T) {
	c, _ := newTestCache(t, time.Minute, 3)
	keys := make([][32]byte, 5)
	for i := range keys {
		keys[i] = c.Key("org", "sha", testLabels, 0.5, fmt.Sprint("text", i))
	}
	for i := 0; i < 3; i++ {
		c.Put(keys[i], nil)
	}
	if _, ok := c.Get(keys[0]); !ok { // touch 0, so 1 is the oldest
		t.Fatal("entry 0 missing")
	}
	c.Put(keys[3], nil)
	if _, ok := c.Get(keys[1]); ok {
		t.Error("least recently used entry was not evicted")
	}
	for _, i := range []int{0, 2, 3} {
		if _, ok := c.Get(keys[i]); !ok {
			t.Errorf("entry %d evicted", i)
		}
	}
	c.Put(keys[4], nil)
	if c.Len() != 3 {
		t.Errorf("Len = %d, want 3", c.Len())
	}
}

func TestCache_KeyIsolation(t *testing.T) {
	c, _ := newTestCache(t, time.Minute, 10)
	base := c.Key("org-1", "sha", testLabels, 0.5, "text")
	variants := map[string][32]byte{
		"org":       c.Key("org-2", "sha", testLabels, 0.5, "text"),
		"model":     c.Key("org-1", "sha2", testLabels, 0.5, "text"),
		"labels":    c.Key("org-1", "sha", []string{"PERSON"}, 0.5, "text"),
		"min score": c.Key("org-1", "sha", testLabels, 0.6, "text"),
		"text":      c.Key("org-1", "sha", testLabels, 0.5, "text2"),
	}
	for name, k := range variants {
		if k == base {
			t.Errorf("changing the %s does not change the key", name)
		}
	}
	// Field boundaries are part of the encoding.
	if c.Key("ab", "c", testLabels, 0.5, "t") == c.Key("a", "bc", testLabels, 0.5, "t") {
		t.Error("keys collide across the org and model boundary")
	}
	if c.Key("org-1", "sha", testLabels, 0.5, "text") != base {
		t.Error("the key is not deterministic")
	}
	other := NewCache([]byte("another-secret-another-secret-00"), CacheOptions{TTL: time.Minute, MaxEntries: 1})
	defer other.Close()
	if other.Key("org-1", "sha", testLabels, 0.5, "text") == base {
		t.Error("the key does not depend on the secret")
	}
}

func TestCache_NeverHoldsText(t *testing.T) {
	c, _ := newTestCache(t, time.Minute, 10)
	secret := "Anna Berger wohnt in der Beispielstrasse"
	key := c.Key("org", "sha", testLabels, 0.5, secret)
	c.Put(key, []Span{{Start: 0, End: 11, Type: "NAME", Score: 0.9}})
	dump := fmt.Sprintf("%+v %+v", c.entries, c.order.Front().Value)
	for _, part := range []string{"Anna", "Berger", "Beispielstrasse"} {
		if strings.Contains(dump, part) {
			t.Errorf("cache state contains %q", part)
		}
	}
	// The stored value type has no string field other than the span type.
	typ := reflect.TypeOf(cacheEntry{})
	for i := 0; i < typ.NumField(); i++ {
		if typ.Field(i).Type.Kind() == reflect.String {
			t.Errorf("cacheEntry has a string field %s", typ.Field(i).Name)
		}
	}
}

func TestCache_CloseZeroesSecret(t *testing.T) {
	c, _ := newTestCache(t, time.Minute, 10)
	c.Put(c.Key("o", "s", testLabels, 0.5, "t"), nil)
	secret := c.secret
	c.Close()
	for _, b := range secret {
		if b != 0 {
			t.Fatal("secret not zeroed")
		}
	}
	if c.Len() != 0 {
		t.Error("entries left after Close")
	}
}

func TestCache_Concurrent(t *testing.T) {
	c := NewCache([]byte("0123456789abcdef0123456789abcdef"), CacheOptions{TTL: time.Minute, MaxEntries: 50})
	defer c.Close()
	c.now = func() time.Time { return time.Unix(1_700_000_000, 0) }
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 500; i++ {
				k := c.Key("org", "sha", testLabels, 0.5, fmt.Sprint(i%80))
				c.Put(k, []Span{{Start: 0, End: 1}})
				c.Get(k)
			}
		}()
	}
	wg.Wait()
	if c.Len() > 50 {
		t.Errorf("Len = %d exceeds the cap", c.Len())
	}
}

func TestCache_LabelsAreLengthPrefixed(t *testing.T) {
	c, _ := newTestCache(t, time.Minute, 10)
	a := c.Key("org", "sha", []string{"PERSON,ORG"}, 0.5, "t")
	b := c.Key("org", "sha", []string{"PERSON", "ORG"}, 0.5, "t")
	if a == b {
		t.Error("a label that contains a comma collides with two labels")
	}
	if c.Key("org", "sha", []string{"A", "B"}, 0.5, "t") == c.Key("org", "sha", []string{"B", "A"}, 0.5, "t") {
		t.Error("the label order is not part of the key")
	}
	if c.Key("org", "sha", []string{"AB"}, 0.5, "t") == c.Key("org", "sha", []string{"A", "B"}, 0.5, "t") {
		t.Error("label boundaries are not part of the key")
	}
}
