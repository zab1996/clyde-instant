package usenet

import (
	"container/list"
	"context"
	"errors"
	"sync"
)

// cache keeps recently read articles in memory, least recently used out
// first, and makes concurrent fetches of one article share a single read.
type cache struct {
	max int64

	mu      sync.Mutex
	size    int64
	order   *list.List // front = most recent; values are *cacheEntry
	byID    map[string]*list.Element
	flights map[string]*flight
}

type cacheEntry struct {
	id string
	a  *Article
}

type flight struct {
	done chan struct{}
	a    *Article
	err  error
}

func calledOff(err error) bool {
	return errors.Is(err, context.Canceled)
}

func newCache(max int64) *cache {
	return &cache{max: max, order: list.New(), byID: map[string]*list.Element{}, flights: map[string]*flight{}}
}

func (c *cache) get(id string) *Article {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.byID[id]; ok {
		c.order.MoveToFront(el)
		return el.Value.(*cacheEntry).a
	}
	return nil
}

func (c *cache) put(id string, a *Article) {
	n := int64(len(a.Data))
	if n > c.max {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.byID[id]; ok {
		return
	}
	c.byID[id] = c.order.PushFront(&cacheEntry{id, a})
	c.size += n
	for c.size > c.max {
		el := c.order.Back()
		e := el.Value.(*cacheEntry)
		c.order.Remove(el)
		delete(c.byID, e.id)
		c.size -= int64(len(e.a.Data))
	}
}

// do runs fn once per id at a time; callers arriving meanwhile wait for
// its result, or until their own ctx ends. A failure is not cached. A
// waiter whose shared fetch was called off (cancelled readahead) while it
// still wants the article runs its own.
func (c *cache) do(ctx context.Context, id string, fn func() (*Article, error)) (*Article, error) {
	for {
		c.mu.Lock()
		f, ok := c.flights[id]
		if !ok {
			break // c.mu stays locked for the new flight below
		}
		c.mu.Unlock()
		select {
		case <-f.done:
			if calledOff(f.err) && ctx.Err() == nil {
				continue
			}
			return f.a, f.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	f := &flight{done: make(chan struct{})}
	c.flights[id] = f
	c.mu.Unlock()

	f.a, f.err = fn()
	c.mu.Lock()
	delete(c.flights, id)
	c.mu.Unlock()
	close(f.done)
	return f.a, f.err
}
