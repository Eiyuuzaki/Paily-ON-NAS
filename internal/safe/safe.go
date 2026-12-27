// Package safe runs background work without letting a single panic take the
// process down, and can track it so shutdown has something to wait for.
//
// An unrecovered panic in ANY goroutine terminates the whole Go process. The
// detached tasks in this server parse untrusted subscription bodies and checker
// payloads, so a malformed node or an unexpected nil is enough to kill the
// process mid-cycle — and because the log dies with it, the reason is lost.
package safe

import (
	"runtime/debug"
	"sync"
	"time"

	"github.com/rs/zerolog/log"
)

// Go runs fn in its own goroutine, logging a panic together with its stack
// instead of letting it reach the runtime.
func Go(name string, fn func()) {
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Error().Interface("panic", r).Str("task", name).
					Bytes("stack", debug.Stack()).Msg("background task panicked")
			}
		}()
		fn()
	}()
}

// Group is Go plus a Wait that shutdown can bound. A mutex-protected task
// count and drained channel keep concurrent Go calls part of the active wait,
// including when the group transitions from drained to busy.
type Group struct {
	mu      sync.Mutex
	count   int
	drained chan struct{}
}

// Go runs fn in its own goroutine under the same panic guarantee and counts it
// until it returns.
func (g *Group) Go(name string, fn func()) {
	g.mu.Lock()
	if g.count == 0 {
		g.drained = make(chan struct{})
	}
	g.count++
	g.mu.Unlock()

	Go(name, func() {
		defer func() {
			g.mu.Lock()
			g.count--
			if g.count == 0 {
				close(g.drained)
			}
			g.mu.Unlock()
		}()
		fn()
	})
}

// Wait blocks until every tracked task has returned, or d elapses. It reports
// whether the group drained; a false result means work was still in flight and
// the caller is about to exit with it unfinished. Tasks added while waiting
// share the same drain cycle and must also finish before the channel closes.
func (g *Group) Wait(d time.Duration) bool {
	g.mu.Lock()
	if g.count == 0 {
		g.mu.Unlock()
		return true
	}
	g.mu.Unlock()

	timer := time.NewTimer(d)
	defer timer.Stop()
	for {
		g.mu.Lock()
		if g.count == 0 {
			g.mu.Unlock()
			return true
		}
		drained := g.drained
		g.mu.Unlock()

		select {
		case <-drained:
			// A new task may have started after this drain notification.
			// Recheck the count and, if needed, wait on the new drain cycle.
		case <-timer.C:
			// Both may be ready at once and select picks randomly:
			// a group that did drain must not report false.
			g.mu.Lock()
			drainedNow := g.count == 0
			g.mu.Unlock()
			return drainedNow
		}
	}
}
