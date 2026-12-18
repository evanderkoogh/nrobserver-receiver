package nrobserverreceiver

import (
	"crypto/sha256"
	"encoding/hex"
	"sync"
	"time"
)

// runCache remembers the service name of each agent run. An agent keeps one agent_run_token for the life of the
// process and sends it as gRPC metadata on every stream (also after a reconnect), and the name an application
// gives its service does not change within a process, so one small entry per run replaces holding spans.
type runCache struct {
	mu   sync.Mutex
	m    map[string]runEntry
	ttl  time.Duration
	max  int
	last time.Time // the last prune
}

type runEntry struct {
	service string
	seen    time.Time
}

func newRunCache(ttl time.Duration, max int) *runCache {
	return &runCache{m: map[string]runEntry{}, ttl: ttl, max: max}
}

// runKey combines the run token with a digest of the licence key, so two accounts that happen to be handed the same
// token do not share a name, and the key itself is not kept.
func runKey(license, run string) string {
	h := sha256.Sum256([]byte(license))
	return hex.EncodeToString(h[:6]) + "/" + run
}

func (c *runCache) get(key string, now time.Time) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[key]
	if !ok || now.Sub(e.seen) > c.ttl {
		delete(c.m, key)
		return "", false
	}
	e.seen = now
	c.m[key] = e
	return e.service, true
}

func (c *runCache) set(key, service string, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.m[key] = runEntry{service: service, seen: now}
	if len(c.m) > c.max || now.Sub(c.last) > c.ttl/4 {
		c.prune(now)
	}
}

// prune drops expired runs, then the least recently used while over the limit. Called with the lock held.
func (c *runCache) prune(now time.Time) {
	c.last = now
	for k, e := range c.m {
		if now.Sub(e.seen) > c.ttl {
			delete(c.m, k)
		}
	}
	for len(c.m) > c.max {
		var oldest string
		var at time.Time
		for k, e := range c.m {
			if oldest == "" || e.seen.Before(at) {
				oldest, at = k, e.seen
			}
		}
		delete(c.m, oldest)
	}
}
