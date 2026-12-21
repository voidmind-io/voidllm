package ner

import (
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func newTestCache(ttl time.Duration, max int) (*Cache, *time.Time) {
	c := NewCache([]byte("0123456789abcdef0123456789abcdef"), CacheOptions{TTL: ttl, MaxEntries: max})
	now := time.Unix(1_700_000_000, 0)
	c.now = func() time.Time { return now }
	return c, &now
}

var testLabels = []string{"PERSON", "ORG"}

func TestCache_HitMissAndCopy(t *testing.T) {
	c, _ := newTestCache(time.Minute, 10)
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
	c, _ := newTestCache(time.Minute, 10)
	key := c.Key("org", "sha", testLabels, 0.5, "kein Name hier")
	c.Put(key, nil)
	if _, ok := c.Get(key); !ok {
		t.Error("a text without spans was not cached")
	}
}

func TestCache_TTL(t *testing.T) {
	c, now := newTestCache(time.Minute, 10)
	key := c.Key("org", "sha", testLabels, 0.5, "text")
	c.Put(key, nil)
	*now = now.Add(59 * time.Second)
	if _, ok := c.Get(key); !ok {
		t.Error("entry expired early")
	}
	*now = now.Add(2 * time.Second)
	if _, ok := c.Get(key); ok {
		t.Error("entry served after its TTL")
	}
	if c.Len() != 0 {
		t.Errorf("expired entry still counted: %d", c.Len())
	}
}

func TestCache_LRUEviction(t *testing.T) {
	c, _ := newTestCache(time.Minute, 3)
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
	c, _ := newTestCache(time.Minute, 10)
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
	if other.Key("org-1", "sha", testLabels, 0.5, "text") == base {
		t.Error("the key does not depend on the secret")
	}
}

func TestCache_NeverHoldsText(t *testing.T) {
	c, _ := newTestCache(time.Minute, 10)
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
	c, _ := newTestCache(time.Minute, 10)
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
	c, _ := newTestCache(time.Minute, 10)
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
