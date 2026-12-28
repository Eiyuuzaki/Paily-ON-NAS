package main

import (
	"context"
	"sync"
	"time"

	"github.com/rs/zerolog/log"
)

// healthChecker singleflights and briefly caches the /health database
// ping (reaudit4 storage M2). /health is unauthenticated; pinging the
// pool on every request lets external traffic queue real queries behind
// health checks on a small pool, and a DB outage turns the request rate
// into a Warn-log rate. Concurrent probes share one ping and the result
// is reused for ttl — compose's 10s healthcheck still sees fresh state,
// while a flood collapses to at most one ping (and one failure log) per
// ttl. The ping runs on a background context so one probe client
// disconnecting cannot fail the shared result for everyone else.
type healthChecker struct {
	ping func(context.Context) error
	ttl  time.Duration

	mu       sync.Mutex
	expires  time.Time
	err      error
	inflight chan struct{}
}

func newHealthChecker(ping func(context.Context) error) *healthChecker {
	return &healthChecker{ping: ping, ttl: 1500 * time.Millisecond}
}

func (h *healthChecker) check(ctx context.Context) error {
	for {
		h.mu.Lock()
		if time.Now().Before(h.expires) {
			err := h.err
			h.mu.Unlock()
			return err
		}
		if h.inflight != nil {
			done := h.inflight
			h.mu.Unlock()
			select {
			case <-done:
				continue
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		done := make(chan struct{})
		h.inflight = done
		h.mu.Unlock()

		pingCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		err := h.ping(pingCtx)
		cancel()
		if err != nil {
			log.Warn().Err(err).Msg("health: database ping failed")
		}

		h.mu.Lock()
		h.err = err
		h.expires = time.Now().Add(h.ttl)
		h.inflight = nil
		close(done)
		h.mu.Unlock()
		return err
	}
}
