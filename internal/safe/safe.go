// Package safe runs background work without letting a single panic take the
// process down, and can track it so shutdown has something to wait for.
//
// An unrecovered panic in ANY goroutine terminates the whole Go process. The
// detached tasks in this server parse untrusted subscription bodies and checker
// payloads, so a malformed node or an unexpected nil is enough to kill the
// process mid-cycle — and because the log dies with it, the reason is lost.
package safe

import (
	"context"
	"runtime/debug"
	"sync"
	"time"

	"github.com/rs/zerolog/log"
)

// Call runs fn synchronously, logging a panic together with its stack
// instead of letting it reach the runtime. It reports whether fn panicked so
// callers that own state (a lease heartbeat, a retry timer) can fail closed.
func Call(name string, fn func()) (panicked bool) {
	defer func() {
		if r := recover(); r != nil {
			panicked = true
			log.Error().Interface("panic", r).Str("task", name).
				Bytes("stack", debug.Stack()).Msg("background task panicked")
		}
	}()
	fn()
	return false
}

// Go runs fn in its own goroutine under Call's panic guarantee.
func Go(name string, fn func()) {
	go func() { Call(name, fn) }()
}

// Restart backoff for GoLoop. Package vars so tests can shrink them.
var (
	loopRestartBase = time.Second
	loopRestartMax  = time.Minute
	// A run that survived this long resets the backoff: its panic is a new
	// incident, not the same crash loop.
	loopStableAfter = time.Minute
)

// loop runs fn until it returns normally or ctx is cancelled. A panic is
// recovered and fn is restarted after a bounded backoff: recovering alone
// (plain Go) left long-lived workers — the fetch inbox above all — silently
// dead until process restart, with work piling up behind them
// (reaudit5 concurrency M2). A normal return is not restarted: the loops
// here return only on ctx cancellation or a deliberate no-op exit.
func loop(ctx context.Context, name string, fn func()) {
	delay := loopRestartBase
	for ctx.Err() == nil {
		started := time.Now()
		if !Call(name, fn) {
			return
		}
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) >= loopStableAfter {
			delay = loopRestartBase
		}
		log.Error().Str("task", name).Dur("restart_in", delay).
			Msg("background loop panicked; restarting")
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		delay *= 2
		if delay > loopRestartMax {
			delay = loopRestartMax
		}
	}
}

// GoLoop runs a long-lived loop in its own goroutine, restarting it after a
// panic (see loop). Use it for every resident worker; plain Go is for
// one-shot detached work.
func GoLoop(ctx context.Context, name string, fn func()) {
	go loop(ctx, name, fn)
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

// GoLoop is GoLoop plus Group accounting: the loop counts as one task until
// it returns for good, so shutdown waits for the resident worker, not for
// each restart.
func (g *Group) GoLoop(ctx context.Context, name string, fn func()) {
	g.Go(name, func() { loop(ctx, name, fn) })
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
