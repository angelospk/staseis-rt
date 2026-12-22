package server

import (
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	demandWindow        = time.Minute
	demandRequestLimit  = 120
	demandColdLineLimit = 12
)

type demandBucket struct {
	start    time.Time
	requests int
	cold     map[string]struct{}
}

// demandLimiter limits only requests that can promote a cold line into the live scheduler.
// Repeated requests for an already-watched line do not consume the cold-line budget.
type demandLimiter struct {
	mu      sync.Mutex
	now     func() time.Time
	buckets map[string]demandBucket
}

func newDemandLimiter(now func() time.Time) *demandLimiter {
	return &demandLimiter{now: now, buckets: make(map[string]demandBucket)}
}

func (l *demandLimiter) allow(client, line string, cold bool) bool {
	if client == "" {
		client = "unknown"
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.buckets[client]
	if b.cold == nil || now.Sub(b.start) >= demandWindow || now.Before(b.start) {
		b = demandBucket{start: now, cold: make(map[string]struct{})}
	}
	if b.requests >= demandRequestLimit {
		l.buckets[client] = b
		return false
	}
	if cold {
		if _, ok := b.cold[line]; !ok && len(b.cold) >= demandColdLineLimit {
			l.buckets[client] = b
			return false
		}
		b.cold[line] = struct{}{}
	}
	b.requests++
	l.buckets[client] = b
	return true
}

func demandClient(r *http.Request) string {
	if forwarded := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-For"), ",")[0]); forwarded != "" {
		return forwarded
	}
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err == nil {
		return host
	}
	return strings.TrimSpace(r.RemoteAddr)
}
