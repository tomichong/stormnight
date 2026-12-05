package app

import (
	"money-module/internal/domain"
	"money-module/internal/ledger"
	"sync"
)

// Value-only entries cannot retain arbitrary payloads or share mutable slices.
// The contract creates at most two native transfers per logical payment.
type historyMetadata struct {
	ID, SocietyID, Sender, Receiver domain.ID
	Transfers                       [2]ledger.Transfer
	Count                           int
}
type historyCache struct {
	mu             sync.Mutex
	entries        map[domain.ID]historyMetadata
	order          []domain.ID
	capacity, next int
	hits, misses   uint64
}

func newHistoryCache(capacity int) *historyCache {
	return &historyCache{entries: make(map[domain.ID]historyMetadata), capacity: capacity}
}
func (c *historyCache) get(society, id domain.ID) (historyMetadata, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	value, ok := c.entries[id]
	if ok && value.SocietyID == society {
		c.hits++
		return value, true
	}
	c.misses++
	return historyMetadata{}, false
}
func (c *historyCache) put(value historyMetadata) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.capacity == 0 {
		return
	}
	if _, ok := c.entries[value.ID]; ok {
		return
	}
	if len(c.order) < c.capacity {
		c.order = append(c.order, value.ID)
	} else {
		delete(c.entries, c.order[c.next])
		c.order[c.next] = value.ID
		c.next = (c.next + 1) % c.capacity
	}
	c.entries[value.ID] = value
}
func (c *historyCache) stats() map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	return map[string]any{"entries": len(c.entries), "capacity": c.capacity, "hits": c.hits, "misses": c.misses}
}
