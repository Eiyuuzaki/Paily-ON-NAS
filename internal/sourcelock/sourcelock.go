// Package sourcelock provides the in-process per-source mutex shared by the
// node-upsert path and the source-death cleanup path. One lock makes the two
// serialize: without it a concurrently condemned source could get fresh
// mappings written after its cleanup ran (round 4 P0-2 / 1-2).
package sourcelock

import (
	"sync"

	"github.com/google/uuid"
)

// entry is one source's mutex plus the number of goroutines holding or
// waiting on it. The entry is dropped when the count reaches zero, so the
// map does not grow by one entry per source ever locked (deleted sources
// included) for the life of the process.
type entry struct {
	mu   sync.Mutex
	refs int
}

var (
	registryMu sync.Mutex
	locks      = make(map[uuid.UUID]*entry)
)

// Lock acquires the per-source mutex and returns its unlock function.
func Lock(id uuid.UUID) func() {
	registryMu.Lock()
	e, ok := locks[id]
	if !ok {
		e = &entry{}
		locks[id] = e
	}
	// Count waiters before blocking: an entry with refs > 0 is never
	// reclaimed, so a waiter can never end up on a different mutex than
	// the holder it queued behind.
	e.refs++
	registryMu.Unlock()

	e.mu.Lock()
	var once sync.Once
	return func() {
		once.Do(func() {
			e.mu.Unlock()
			registryMu.Lock()
			e.refs--
			if e.refs == 0 {
				delete(locks, id)
			}
			registryMu.Unlock()
		})
	}
}
