package lru

import "testing"

func TestEvictsLeastRecentlyUsed(t *testing.T) {
	c := New[string](10)
	c.Put("a", "a", 4)
	c.Put("b", "b", 4)
	c.Get("a") // a is now newer than b
	c.Put("c", "c", 4)
	if _, ok := c.Get("b"); ok {
		t.Fatal("b should have been evicted")
	}
	if _, ok := c.Get("a"); !ok {
		t.Fatal("a was used recently and should stay")
	}
	c.Put("huge", "x", 11)
	if _, ok := c.Get("huge"); ok {
		t.Fatal("a value bigger than the cache must not be kept")
	}
}
