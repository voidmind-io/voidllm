package ner

import (
	"container/list"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"strconv"
	"sync"
	"time"
)

// CacheOptions configures a Cache.
type CacheOptions struct {
	// TTL is how long an entry is served.
	TTL time.Duration
	// MaxEntries caps the number of entries; the least recently used entry is
	// evicted first.
	MaxEntries int
}

// Cache remembers the spans of texts that were already checked, so that an
// unchanged conversation history is not sent to the model again. It is keyed
// by an HMAC-SHA256 fingerprint of the organization, the model, the label set,
// the minimum score and the text. It stores span offsets, types and scores
// only, never text, and it lives in memory only. It is safe for concurrent
// use.
//
// A text is never stored, but the fingerprint of a short or guessable text can
// be checked by anyone who holds the cache secret and the memory of the
// process; that is the same trust zone as the pseudonym secret.
type Cache struct {
	secret []byte
	opts   CacheOptions
	now    func() time.Time

	mu      sync.Mutex
	entries map[[sha256.Size]byte]*list.Element
	order   *list.List
	closed  bool
}

// cacheEntry is the value of one list element.
type cacheEntry struct {
	key     [sha256.Size]byte
	spans   []Span
	expires time.Time
}

// NewCache returns an empty cache. secret is the cache key, derived from the
// installation key with its own purpose string; the cache keeps a copy.
func NewCache(secret []byte, opts CacheOptions) *Cache {
	s := make([]byte, len(secret))
	copy(s, secret)
	return &Cache{
		secret:  s,
		opts:    opts,
		now:     time.Now,
		entries: make(map[[sha256.Size]byte]*list.Element),
		order:   list.New(),
	}
}

// Key returns the fingerprint of text for the given context, outside any
// policy scope. See KeyScoped.
func (c *Cache) Key(orgID, modelSHA string, labels []string, minScore float64, text string) [sha256.Size]byte {
	return c.KeyScoped(orgID, "", modelSHA, labels, minScore, text)
}

// KeyScoped returns the fingerprint of text for the given context. scope is
// the fingerprint of the PII policy the request runs under, so spans cached
// for one policy are never served to another. Every field is length prefixed,
// so no two different inputs share an encoding.
func (c *Cache) KeyScoped(orgID, scope, modelSHA string, labels []string, minScore float64, text string) [sha256.Size]byte {
	c.mu.Lock()
	mac := hmac.New(sha256.New, c.secret)
	c.mu.Unlock()
	var lenBuf [8]byte
	field := func(s string) {
		binary.BigEndian.PutUint64(lenBuf[:], uint64(len(s)))
		mac.Write(lenBuf[:])
		mac.Write([]byte(s))
	}
	field(orgID)
	field(scope)
	field(modelSHA)
	binary.BigEndian.PutUint64(lenBuf[:], uint64(len(labels)))
	mac.Write(lenBuf[:])
	for _, l := range labels {
		field(l)
	}
	field(strconv.FormatFloat(minScore, 'g', -1, 64))
	field(text)
	var key [sha256.Size]byte
	copy(key[:], mac.Sum(nil))
	return key
}

// Get returns the spans stored under key. The returned slice is a copy.
func (c *Cache) Get(key [sha256.Size]byte) ([]Span, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.entries[key]
	if !ok {
		return nil, false
	}
	e := el.Value.(*cacheEntry)
	if !c.now().Before(e.expires) {
		c.order.Remove(el)
		delete(c.entries, key)
		return nil, false
	}
	c.order.MoveToFront(el)
	return append([]Span(nil), e.spans...), true
}

// Put stores spans under key, replacing an existing entry. The slice is
// copied. A closed cache stores nothing.
func (c *Cache) Put(key [sha256.Size]byte, spans []Span) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	expires := c.now().Add(c.opts.TTL)
	if el, ok := c.entries[key]; ok {
		e := el.Value.(*cacheEntry)
		e.spans = append([]Span(nil), spans...)
		e.expires = expires
		c.order.MoveToFront(el)
		return
	}
	c.entries[key] = c.order.PushFront(&cacheEntry{key: key, spans: append([]Span(nil), spans...), expires: expires})
	for c.order.Len() > c.opts.MaxEntries {
		oldest := c.order.Back()
		c.order.Remove(oldest)
		delete(c.entries, oldest.Value.(*cacheEntry).key)
	}
}

// Len returns the number of entries, expired ones included until they are
// looked up or evicted.
func (c *Cache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.order.Len()
}

// Close zeros the cache secret and drops every entry.
func (c *Cache) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	for i := range c.secret {
		c.secret[i] = 0
	}
	c.entries = make(map[[sha256.Size]byte]*list.Element)
	c.order.Init()
}
