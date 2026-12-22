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
	demandMaxBuckets    = 4096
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
	b, exists := l.buckets[client]
	if !exists && len(l.buckets) >= demandMaxBuckets {
		l.evictLocked(now)
	}
	if !exists || b.cold == nil || now.Sub(b.start) >= demandWindow || now.Before(b.start) {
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

func (l *demandLimiter) evictLocked(now time.Time) {
	for k, b := range l.buckets {
		if now.Sub(b.start) >= demandWindow || now.Before(b.start) {
			delete(l.buckets, k)
		}
	}
	if len(l.buckets) < demandMaxBuckets {
		return
	}
	var oldestKey string
	var oldestTime time.Time
	first := true
	for k, b := range l.buckets {
		if first || b.start.Before(oldestTime) {
			oldestKey, oldestTime, first = k, b.start, false
		}
	}
	if !first {
		delete(l.buckets, oldestKey)
	}
}

func isTrustedProxy(ip net.IP) bool {
	return ip != nil && (ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast())
}

func parseValidIP(s string) string {
	ip := net.ParseIP(strings.TrimSpace(s))
	if ip == nil {
		return ""
	}
	return ip.String()
}

func demandClient(r *http.Request) string {
	remote := strings.TrimSpace(r.RemoteAddr)
	if host, _, err := net.SplitHostPort(remote); err == nil {
		remote = host
	}
	remoteIP := net.ParseIP(remote)
	if isTrustedProxy(remoteIP) {
		if cf := parseValidIP(r.Header.Get("CF-Connecting-IP")); cf != "" {
			return cf
		}
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			for i := len(parts) - 1; i >= 0; i-- {
				if ipStr := parseValidIP(parts[i]); ipStr != "" {
					if !isTrustedProxy(net.ParseIP(ipStr)) {
						return ipStr
					}
				}
			}
			for _, p := range parts {
				if ipStr := parseValidIP(p); ipStr != "" {
					return ipStr
				}
			}
		}
	}
	if remoteIP != nil {
		return remoteIP.String()
	}
	return remote
}
