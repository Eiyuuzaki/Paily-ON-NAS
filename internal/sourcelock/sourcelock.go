// Package sourcelock provides the in-process per-source mutex shared by the
// node-upsert path and the source-death cleanup path. One lock makes the two
// serialize: without it a concurrently condemned source could get fresh
// mappings written after its cleanup ran (round 4 P0-2 / 1-2).
package sourcelock

import (
	"sync"

	"github.com/google/uuid"
)

var locks sync.Map

// Lock acquires the per-source mutex and returns its unlock function.
func Lock(id uuid.UUID) func() {
	l, _ := locks.LoadOrStore(id, &sync.Mutex{})
	m := l.(*sync.Mutex)
	m.Lock()
	return m.Unlock
}
