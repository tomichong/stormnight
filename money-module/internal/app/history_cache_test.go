package app

import (
	"money-module/internal/domain"
	"money-module/internal/ledger"
	"sync"
	"testing"
)

func TestHistoryCacheIsolationBoundsAndValueOwnership(t *testing.T) {
	society := domain.ID{9}
	value := func(n byte) historyMetadata {
		return historyMetadata{ID: domain.ID{n}, SocietyID: society, Count: 1, Transfers: [2]ledger.Transfer{{Amount: 7}}}
	}
	c := newHistoryCache(2)
	first := value(1)
	c.put(first)
	first.Transfers[0].Amount = 99
	cached, ok := c.get(society, domain.ID{1})
	if !ok || cached.Transfers[0].Amount != 7 {
		t.Fatal("cache aliases input")
	}
	cached.Transfers[0].Amount = 88
	cached, _ = c.get(society, domain.ID{1})
	if cached.Transfers[0].Amount != 7 {
		t.Fatal("cache aliases returned value")
	}
	if _, ok := c.get(domain.ID{8}, domain.ID{1}); ok {
		t.Fatal("cross-society cache hit")
	}
	c.put(value(2))
	c.put(value(3))
	if _, ok := c.get(society, domain.ID{1}); ok {
		t.Fatal("oldest entry not evicted")
	}
	if len(c.entries) != 2 || len(c.order) != 2 {
		t.Fatal("capacity exceeded")
	}
	disabled := newHistoryCache(0)
	disabled.put(value(1))
	if _, ok := disabled.get(society, domain.ID{1}); ok {
		t.Fatal("disabled cache populated")
	}
}
func TestHistoryCacheConcurrentAccess(t *testing.T) {
	c := newHistoryCache(8)
	var wg sync.WaitGroup
	for n := 0; n < 16; n++ {
		wg.Add(1)
		go func(n byte) {
			defer wg.Done()
			v := historyMetadata{ID: domain.ID{n}, SocietyID: domain.ID{99}, Count: 1}
			for j := 0; j < 100; j++ {
				c.put(v)
				c.get(v.SocietyID, v.ID)
				c.stats()
			}
		}(byte(n))
	}
	wg.Wait()
	if len(c.entries) > 8 || len(c.order) > 8 {
		t.Fatal("concurrent capacity exceeded")
	}
}
