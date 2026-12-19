package cache

import (
	"context"
	"fmt"
	"maps"
	"time"

	"github.com/rs/zerolog/log"
)

// SubscriptionSample counts generated leaves, not estimated pool size or a
// connectivity assertion. No sample is different from an empty subscription.
type SubscriptionSample struct {
	GeneratedAt time.Time `json:"generated_at"`
	Entries     int       `json:"entries"`
}

type RebuildStatus struct {
	Version       uint64                        `json:"version"`
	LastSuccess   *time.Time                    `json:"last_success"`
	LastFailure   *time.Time                    `json:"last_failure"`
	Failures      int                           `json:"consecutive_failures"`
	Stale         bool                          `json:"stale"`
	Entries       int                           `json:"entries"`
	Subscriptions map[string]SubscriptionSample `json:"subscriptions"`
}

func (c *AliveCache) RecordGeneration(format string, entries int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.status.Subscriptions == nil {
		c.status.Subscriptions = make(map[string]SubscriptionSample)
	}
	c.status.Subscriptions[format] = SubscriptionSample{GeneratedAt: time.Now().UTC(), Entries: entries}
}

func (c *AliveCache) Status() RebuildStatus {
	c.mu.RLock()
	defer c.mu.RUnlock()
	s := c.status
	if global := c.tags[""]; global != nil {
		s.Entries = len(global.entries)
	}
	s.Stale = s.LastSuccess == nil || s.Failures > 0 || time.Since(*s.LastSuccess) > 12*time.Hour
	s.Subscriptions = maps.Clone(s.Subscriptions)
	return s
}

func attemptRebuild(parent context.Context, rebuild func(context.Context) error) (err error) {
	ctx, cancel := context.WithTimeout(parent, rebuildTimeout)
	defer cancel()
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("cache rebuild panic: %T", p)
		}
	}()
	return rebuild(ctx)
}

// Coalesce triggers for a bounded interval: an endless stream of updates must
// not postpone the first attempt. A trigger during a rebuild stays queued.
//
// After the trigger the loop keeps retrying with a capped exponential backoff
// until a rebuild succeeds. Stopping after four attempts waited on the NEXT
// trigger, so a persistent failure with no incoming updates left the cache
// stale forever (audit: 缓存重试停摆).
func (c *AliveCache) rebuildLoop(ctx context.Context, delay time.Duration, rebuild func(context.Context) error) {
	// Periodic rebuild (audit 5-12): freshness gates only run at
	// rebuild time, so without a ticker a stalled checker would freeze
	// the cache indefinitely.
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.rebuildCh:
		case <-ticker.C:
		}
		for attempt := 0; ; attempt++ {
			backoff := delay << min(attempt, 6)
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			select {
			case <-c.rebuildCh:
			default:
			}
			if ctx.Err() != nil {
				return
			}
			err := attemptRebuild(ctx, rebuild)
			if err == nil {
				break
			}
			if ctx.Err() != nil {
				return
			}
			now := time.Now().UTC()
			c.mu.Lock()
			c.status.LastFailure = &now
			c.status.Failures++
			c.mu.Unlock()
			log.Warn().Err(err).Int("attempt", attempt+1).Msg("cache: rebuild failed, keeping previous snapshot")
		}
	}
}
