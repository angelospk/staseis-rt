package server

import (
	"fmt"
	"net/http/httptest"
	"testing"
	"time"
)

func TestDemandLimiterCapsDistinctColdLines(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	l := newDemandLimiter(func() time.Time { return now })
	for i := 0; i < demandColdLineLimit; i++ {
		if !l.allow("scraper", fmt.Sprintf("L%d", i), true) {
			t.Fatalf("cold line %d was rejected", i)
		}
	}
	for i := demandColdLineLimit; i < 50; i++ {
		if l.allow("scraper", fmt.Sprintf("L%d", i), true) {
			t.Fatalf("cold line %d bypassed the distinct-line budget", i)
		}
	}
	if !l.allow("rider", "L50", true) {
		t.Fatal("normal rider was coupled to scraper budget")
	}
	if !l.allow("scraper", "L0", true) {
		t.Fatal("repeating a known cold line should not consume another cold slot")
	}
	now = now.Add(demandWindow)
	if !l.allow("scraper", "L50", true) {
		t.Fatal("budget did not reset at the window boundary")
	}
}

func TestDemandLimiterCapsRequestsPerClient(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	l := newDemandLimiter(func() time.Time { return now })
	for i := 0; i < demandRequestLimit; i++ {
		if !l.allow("client", "same", false) {
			t.Fatalf("request %d was rejected", i)
		}
	}
	if l.allow("client", "same", false) {
		t.Fatal("request-rate limit was not enforced")
	}
	if !l.allow("other", "same", false) {
		t.Fatal("request-rate limit leaked across clients")
	}
}

func TestDemandClientUsesForwardedAddress(t *testing.T) {
	// Trusted private proxy: prefers CF-Connecting-IP, then rightmost non-private XFF IP.
	r := httptest.NewRequest("GET", "/v1/lines/L", nil)
	r.RemoteAddr = "10.0.0.4:1234"
	r.Header.Set("X-Forwarded-For", "203.0.113.1, 198.51.100.8, 10.0.0.4")
	if got := demandClient(r); got != "198.51.100.8" {
		t.Fatalf("client = %q, want rightmost public XFF", got)
	}
	r.Header.Set("CF-Connecting-IP", "198.51.100.99")
	if got := demandClient(r); got != "198.51.100.99" {
		t.Fatalf("client = %q, want CF-Connecting-IP", got)
	}
	// Untrusted public direct caller cannot spoof XFF or CF-Connecting-IP.
	pub := httptest.NewRequest("GET", "/v1/lines/L", nil)
	pub.RemoteAddr = "203.0.113.55:4321"
	pub.Header.Set("X-Forwarded-For", "198.51.100.8")
	pub.Header.Set("CF-Connecting-IP", "198.51.100.99")
	if got := demandClient(pub); got != "203.0.113.55" {
		t.Fatalf("untrusted remote spoofed to %q", got)
	}
}

func TestDemandLimiterEvictsAndStaysBounded(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	l := newDemandLimiter(func() time.Time { return now })
	for i := 0; i < demandMaxBuckets+250; i++ {
		if !l.allow(fmt.Sprintf("198.51.%d.%d", i/250, i%250), "L0", true) {
			t.Fatalf("fresh client %d rejected", i)
		}
	}
	if len(l.buckets) > demandMaxBuckets {
		t.Fatalf("buckets grew to %d > %d", len(l.buckets), demandMaxBuckets)
	}
	now = now.Add(demandWindow + time.Second)
	l.allow("203.0.113.1", "L0", true)
	if len(l.buckets) != 1 {
		t.Fatalf("expired buckets not evicted: got %d", len(l.buckets))
	}
}

func TestLineEndpointDemandLimitServesCacheOr429(t *testing.T) {
	now := monday1020
	a := newApp(t, now)
	for i := 0; i < demandColdLineLimit; i++ {
		if !a.demand.allow("scraper", fmt.Sprintf("cold-%d", i), true) {
			t.Fatal("failed to seed scraper budget")
		}
	}
	r := httptest.NewRequest("GET", "/v1/lines/L", nil)
	r.RemoteAddr = "scraper:1234"
	blocked := httptest.NewRecorder()
	a.Handler().ServeHTTP(blocked, r)
	if blocked.Code != 429 {
		t.Fatalf("cold uncached line status %d", blocked.Code)
	}
	if a.sched.IsWatched("L") {
		t.Fatal("rejected line was promoted into the scheduler")
	}
	poll(a, now)
	cached := httptest.NewRecorder()
	a.Handler().ServeHTTP(cached, r)
	if cached.Code != 200 {
		t.Fatalf("cached line status %d", cached.Code)
	}
}
