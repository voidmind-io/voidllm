package ner

import (
	"container/heap"
	"container/list"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"math"
	"strconv"
	"sync"
	"time"
)

// maxLifetimeFactor limits how long hits can keep an entry, as a multiple of
// the TTL, counted from when the entry was stored. With the default TTL of ten
// minutes a running conversation is checked again once an hour instead of every
// ten minutes, and a fingerprint is removed about when that hour is over, by the
// next run of the sweep.
const maxLifetimeFactor = 6

// sweepBatch is the number of expired entries removed under one hold of the
// lock, so that lookups never wait for a sweep of the whole cache.
const sweepBatch = 512

// CacheOptions configures a Cache.
type CacheOptions struct {
	// TTL is how long an entry is served after it was stored or last used, up
	// to six times the TTL counted from when it was stored.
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
// An entry that expires is removed by a timer, without waiting for a lookup.
// There is one timer, set for the entry that is first in a queue ordered by
// expiry. A hit does not reorder that queue: the timer moves an entry that was
// used since to its new place when it gets to it.
//
// A text is never stored, but the fingerprint of a short or guessable text can
// be checked by anyone who holds the cache secret and the memory of the
// process; that is the same trust zone as the pseudonym secret.
type Cache struct {
	secret []byte
	opts   CacheOptions
	now    func() time.Time
	// after runs f once after d and returns what stops it.
	after func(d time.Duration, f func()) (stop func() bool)

	mu      sync.Mutex
	entries map[[sha256.Size]byte]*list.Element
	order   *list.List
	due     expiryQueue
	// stop stops the pending timer and wake is when it fires; wake is zero
	// while none is pending.
	stop   func() bool
	wake   time.Time
	closed bool
}

// cacheEntry is the value of one list element.
type cacheEntry struct {
	key     [sha256.Size]byte
	spans   []Span
	expires time.Time
	// deadline is the latest time a hit can move expires to.
	deadline time.Time
	// queued is the expiry the entry is ordered by in the queue. It is never
	// later than expires.
	queued time.Time
	// index is the position of the entry in the expiry queue.
	index int
}

// expiryQueue is a heap of the elements of the LRU list, ordered by queued.
type expiryQueue []*list.Element

func entryOf(el *list.Element) *cacheEntry { return el.Value.(*cacheEntry) }

// Len implements heap.Interface.
func (q expiryQueue) Len() int { return len(q) }

// Less implements heap.Interface.
func (q expiryQueue) Less(i, j int) bool { return entryOf(q[i]).queued.Before(entryOf(q[j]).queued) }

// Swap implements heap.Interface.
func (q expiryQueue) Swap(i, j int) {
	q[i], q[j] = q[j], q[i]
	entryOf(q[i]).index, entryOf(q[j]).index = i, j
}

// Push implements heap.Interface.
func (q *expiryQueue) Push(x any) {
	el := x.(*list.Element)
	entryOf(el).index = len(*q)
	*q = append(*q, el)
}

// Pop implements heap.Interface.
func (q *expiryQueue) Pop() any {
	old := *q
	el := old[len(old)-1]
	old[len(old)-1] = nil
	*q = old[:len(old)-1]
	return el
}

// NewCache returns an empty cache. secret is the cache key, derived from the
// installation key with its own purpose string; the cache keeps a copy.
func NewCache(secret []byte, opts CacheOptions) *Cache {
	s := make([]byte, len(secret))
	copy(s, secret)
	return &Cache{
		secret: s,
		opts:   opts,
		now:    time.Now,
		after: func(d time.Duration, f func()) func() bool {
			return time.AfterFunc(d, f).Stop
		},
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

// Get returns the spans stored under key and extends the lifetime of the
// entry. The returned slice is a copy.
func (c *Cache) Get(key [sha256.Size]byte) ([]Span, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.entries[key]
	if !ok {
		return nil, false
	}
	e := entryOf(el)
	now := c.now()
	if !now.Before(e.expires) {
		c.remove(el)
		return nil, false
	}
	e.expires = now.Add(c.opts.TTL)
	if e.expires.After(e.deadline) {
		e.expires = e.deadline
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
	now := c.now()
	expires, deadline := now.Add(c.opts.TTL), now.Add(c.maxLifetime())
	if el, ok := c.entries[key]; ok {
		e := entryOf(el)
		e.spans = append([]Span(nil), spans...)
		e.expires, e.queued, e.deadline = expires, expires, deadline
		heap.Fix(&c.due, e.index)
		c.order.MoveToFront(el)
		c.schedule()
		return
	}
	el := c.order.PushFront(&cacheEntry{key: key, spans: append([]Span(nil), spans...), expires: expires, queued: expires, deadline: deadline})
	c.entries[key] = el
	heap.Push(&c.due, el)
	for c.order.Len() > c.opts.MaxEntries {
		c.remove(c.order.Back())
	}
	c.schedule()
}

// maxLifetime is how long after it was stored an entry is served at most.
func (c *Cache) maxLifetime() time.Duration {
	if c.opts.TTL > math.MaxInt64/maxLifetimeFactor {
		return math.MaxInt64
	}
	return c.opts.TTL * maxLifetimeFactor
}

// remove drops one entry. The caller holds the lock.
func (c *Cache) remove(el *list.Element) {
	e := entryOf(el)
	heap.Remove(&c.due, e.index)
	c.order.Remove(el)
	delete(c.entries, e.key)
}

// schedule sets the timer for the first entry of the queue, unless one is
// pending that fires early enough. Entries that expire close to each other are
// left to one run of the timer, which may therefore be late by a hundredth of
// the TTL, at most by a second. The caller holds the lock.
func (c *Cache) schedule() {
	if c.closed || len(c.due) == 0 {
		return
	}
	now := c.now()
	wake := entryOf(c.due[0]).queued
	if wake.After(now) {
		wake = wake.Add(min(time.Second, c.opts.TTL/100))
	} else {
		wake = now
	}
	if !c.wake.IsZero() && !wake.Before(c.wake) {
		return
	}
	if c.stop != nil {
		c.stop()
	}
	c.wake = wake
	c.stop = c.after(wake.Sub(now), c.sweep)
}

// sweep removes expired entries and requeues the ones used since they were
// queued, at most sweepBatch of both together, and sets the timer again for the
// rest.
func (c *Cache) sweep() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.wake = time.Time{}
	if c.closed {
		return
	}
	now := c.now()
	for n := 0; n < sweepBatch && len(c.due) > 0 && !now.Before(entryOf(c.due[0]).queued); n++ {
		if e := entryOf(c.due[0]); now.Before(e.expires) {
			e.queued = e.expires
			heap.Fix(&c.due, 0)
		} else {
			c.remove(c.due[0])
		}
	}
	c.schedule()
}

// Len returns the number of entries, expired ones included until they are
// removed.
func (c *Cache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.order.Len()
}

// Close zeros the cache secret, drops every entry and stops the timer. A timer
// run that has already started finds the cache closed and does nothing.
func (c *Cache) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	if c.stop != nil {
		c.stop()
		c.stop = nil
	}
	for i := range c.secret {
		c.secret[i] = 0
	}
	c.entries = make(map[[sha256.Size]byte]*list.Element)
	c.order.Init()
	c.due = nil
}
