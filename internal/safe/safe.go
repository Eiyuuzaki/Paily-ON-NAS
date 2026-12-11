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

// Group is Go plus a Wait that shutdown can bound. Tasks are tracked before
// they start, so a Wait issued after the last Go sees all of them.
type Group struct {
	wg sync.WaitGroup
}

// Go runs fn in its own goroutine under the same panic guarantee and counts it
// until it returns.
func (g *Group) Go(name string, fn func()) {
	g.wg.Add(1)
	Go(name, func() {
		defer g.wg.Done()
		fn()
	})
}

// Wait blocks until every tracked task has returned, or d elapses. It reports
// whether the group drained; a false result means work was still in flight and
// the caller is about to exit with it unfinished.
func (g *Group) Wait(d time.Duration) bool {
	done := make(chan struct{})
	go func() {
		g.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}
