package uiapp

import (
	"fmt"
	"sync"
	"testing"
)

func TestByteLRUEvictionShrinkAndConcurrency(t *testing.T) {
	lru := NewByteLRU[string, string](100)
	lru.Put("a", "1", 40)
	lru.Put("b", "2", 40)
	// Promote "a" so "b" becomes LRU.
	if v, ok := lru.Get("a"); !ok || v != "1" {
		t.Fatalf("Get(a) = (%q, %v)", v, ok)
	}
	// Inserting 50B forces eviction of "b" (40+40+50 = 130 > 100 -> evict b -> 90B).
	lru.Put("c", "3", 50)
	if _, ok := lru.Get("b"); ok {
		t.Fatal("expected b to be evicted")
	}
	if _, ok := lru.Get("a"); !ok {
		t.Fatal("expected promoted a to survive")
	}
	// Updating "a" in-place from 40 to 70 evicts "c" (90-40+70=120 > 100).
	lru.Put("a", "1-updated", 70)
	if st := lru.Stats(); st.UsedBytes != 70 || st.Entries != 1 {
		t.Fatalf("unexpected stats after update: %+v", st)
	}
	if evicted := lru.ShrinkTo(50); evicted != 1 || lru.Stats().UsedBytes != 0 {
		t.Fatalf("ShrinkTo(50) evicted=%d stats=%+v", evicted, lru.Stats())
	}

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				k := fmt.Sprintf("k-%d-%d", id, i%10)
				lru.Put(k, "val", 20)
				_, _ = lru.Get(k)
				_ = lru.Stats()
			}
		}(g)
	}
	wg.Wait()
}
