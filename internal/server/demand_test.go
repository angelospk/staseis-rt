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
	r := httptest.NewRequest("GET", "/v1/lines/L", nil)
	r.RemoteAddr = "10.0.0.4:1234"
	r.Header.Set("X-Forwarded-For", "198.51.100.8, 10.0.0.4")
	if got := demandClient(r); got != "198.51.100.8" {
		t.Fatalf("client = %q", got)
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
