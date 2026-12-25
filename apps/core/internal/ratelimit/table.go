package ratelimit

import "container/list"

// table is a map with a bounded size. When it is full, the entry that was touched the longest ago
// makes room, so new subjects never share a count. Its user has the lock.
type table[K comparable, V any] struct {
	size    int
	order   list.List // of slot, the latest first
	entries map[K]*list.Element
}

type slot[K comparable, V any] struct {
	key   K
	value *V
}

func newTable[K comparable, V any](size int) *table[K, V] {
	return &table[K, V]{size: size, entries: map[K]*list.Element{}}
}

// peek returns the value of a key, or nil. It does not touch the entry.
func (t *table[K, V]) peek(key K) *V {
	if e, ok := t.entries[key]; ok {
		return e.Value.(slot[K, V]).value
	}
	return nil
}

// touch returns the value of a key, a zero value if it is new.
func (t *table[K, V]) touch(key K) *V {
	if e, ok := t.entries[key]; ok {
		t.order.MoveToFront(e)
		return e.Value.(slot[K, V]).value
	}
	if t.order.Len() >= t.size {
		oldest := t.order.Back()
		delete(t.entries, oldest.Value.(slot[K, V]).key)
		t.order.Remove(oldest)
	}
	value := new(V)
	t.entries[key] = t.order.PushFront(slot[K, V]{key, value})
	return value
}

func (t *table[K, V]) remove(key K) {
	if e, ok := t.entries[key]; ok {
		delete(t.entries, key)
		t.order.Remove(e)
	}
}
