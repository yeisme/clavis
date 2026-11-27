package uiapp

import (
	"container/list"
	"sync"
)

// ByteLRUStats summarizes entry count and byte occupancy of a ByteLRU cache.
type ByteLRUStats struct {
	Entries   int    `json:"entries"`
	UsedBytes int64  `json:"usedBytes"`
	MaxBytes  int64  `json:"maxBytes"`
	Hits      uint64 `json:"hits"`
	Misses    uint64 `json:"misses"`
	Evictions uint64 `json:"evictions"`
}

type byteLRUItem[K comparable, V any] struct {
	key  K
	val  V
	size int64
}

// ByteLRU is a thread-safe byte-budgeted Least-Recently-Used cache.
type ByteLRU[K comparable, V any] struct {
	mu        sync.Mutex
	maxBytes  int64
	usedBytes int64
	ll        *list.List
	entries   map[K]*list.Element
	hits      uint64
	misses    uint64
	evictions uint64
}

// NewByteLRU creates a ByteLRU bounded to maxBytes (defaults to 1 if <= 0).
func NewByteLRU[K comparable, V any](maxBytes int64) *ByteLRU[K, V] {
	if maxBytes <= 0 {
		maxBytes = 1
	}
	return &ByteLRU[K, V]{
		maxBytes: maxBytes,
		ll:       list.New(),
		entries:  make(map[K]*list.Element),
	}
}

// Get retrieves key and marks it most recently used.
func (c *ByteLRU[K, V]) Get(key K) (V, bool) {
	var zero V
	if c == nil {
		return zero, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.entries[key]; ok {
		c.ll.MoveToFront(el)
		c.hits++
		return el.Value.(*byteLRUItem[K, V]).val, true
	}
	c.misses++
	return zero, false
}

// Put inserts or replaces key with cost sizeBytes (clamped >= 1) and evicts LRU entries
// until usedBytes <= maxBytes.
func (c *ByteLRU[K, V]) Put(key K, val V, sizeBytes int64) {
	if c == nil {
		return
	}
	if sizeBytes <= 0 {
		sizeBytes = 1
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	if el, ok := c.entries[key]; ok {
		it := el.Value.(*byteLRUItem[K, V])
		c.usedBytes += sizeBytes - it.size
		it.val = val
		it.size = sizeBytes
		c.ll.MoveToFront(el)
	} else {
		it := &byteLRUItem[K, V]{key: key, val: val, size: sizeBytes}
		el := c.ll.PushFront(it)
		c.entries[key] = el
		c.usedBytes += sizeBytes
	}
	c.evictToLocked(c.maxBytes)
}

// Delete removes key if present.
func (c *ByteLRU[K, V]) Delete(key K) bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.entries[key]
	if !ok {
		return false
	}
	c.removeElementLocked(el, false)
	return true
}

// Clear removes all entries and resets usedBytes to 0.
func (c *ByteLRU[K, V]) Clear() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ll.Init()
	clear(c.entries)
	c.usedBytes = 0
}

// ShrinkTo evicts oldest entries until usedBytes <= targetBytes and returns number evicted.
func (c *ByteLRU[K, V]) ShrinkTo(targetBytes int64) int {
	if c == nil {
		return 0
	}
	if targetBytes < 0 {
		targetBytes = 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.evictToLocked(targetBytes)
}

// Stats returns a point-in-time ByteLRUStats snapshot.
func (c *ByteLRU[K, V]) Stats() ByteLRUStats {
	if c == nil {
		return ByteLRUStats{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return ByteLRUStats{
		Entries:   len(c.entries),
		UsedBytes: c.usedBytes,
		MaxBytes:  c.maxBytes,
		Hits:      c.hits,
		Misses:    c.misses,
		Evictions: c.evictions,
	}
}

func (c *ByteLRU[K, V]) evictToLocked(limit int64) int {
	evicted := 0
	for c.usedBytes > limit && c.ll.Len() > 0 {
		// Keep a single latest entry only when limit == maxBytes and the entry itself is
		// smaller than limit; when oversized compared to maxBytes, evict anyway so budget holds.
		back := c.ll.Back()
		if back == nil {
			break
		}
		c.removeElementLocked(back, true)
		evicted++
	}
	return evicted
}

func (c *ByteLRU[K, V]) removeElementLocked(el *list.Element, countEviction bool) {
	it := el.Value.(*byteLRUItem[K, V])
	c.ll.Remove(el)
	delete(c.entries, it.key)
	c.usedBytes -= it.size
	if c.usedBytes < 0 {
		c.usedBytes = 0
	}
	if countEviction {
		c.evictions++
	}
}
