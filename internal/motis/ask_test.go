package motis

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/plan"
)

// An error never carries the request URL: it holds the user's origin and destination, and the
// callers log it.
func TestClientErrorHidesThePoints(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	base := srv.URL
	srv.Close() // connection refused
	c := &Client{Base: base}
	_, err := c.Plan(context.Background(), Query{From: plan.LatLon{Lat: 35.33921, Lon: 25.13361},
		To: plan.LatLon{Lat: 35.308, Lon: 25.078}, Time: time.Unix(1796400000, 0), N: 3})
	if err == nil {
		t.Fatal("want an error")
	}
	if s := err.Error(); strings.Contains(s, "35.3") || strings.Contains(s, "fromPlace") {
		t.Fatalf("error shows the points: %s", s)
	}
}

// The options of a plan: at most 3 transfers asked. last=true asks for arrivals until 30 min
// after the end of the service day and keeps only departures before that end; last=false keeps
// departures at most plan.Window (3 h) after `after`.
func TestItinerariesQuery(t *testing.T) {
	b, err := os.ReadFile("testdata/plan-her.json")
	if err != nil {
		t.Fatal(err)
	}
	queries := make(chan url.Values, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries <- r.URL.Query()
		w.Write(b)
	}))
	defer srv.Close()
	c := &Client{Base: srv.URL}
	from, to := plan.LatLon{Lat: 35.3392, Lon: 25.1336}, plan.LatLon{Lat: 35.308, Lon: 25.078}
	after := unix("2026-12-04T15:00:00Z")

	its, err := c.Itineraries(context.Background(), from, to, after, false, 3, time.Unix(unix("2026-12-05T01:00:00Z"), 0), Options{})
	got := <-queries
	if err != nil || len(its) != 3 || got.Get("maxTransfers") != "3" || got.Get("arriveBy") != "" {
		t.Fatalf("forward: %v %d %v", err, len(its), got)
	}
	if got.Get("useRoutedTransfers") != "true" {
		t.Fatalf("no metro times: street transfers (staseis-rt#216): %v", got)
	}
	// With metro times (Athens) MOTIS keeps its own transfers: routed ones skip a station's change
	// time, so a change from the metro to a bus would take 2 min.
	access := func(string) (int, int, bool) { return 120, 120, true }
	if _, err := c.Itineraries(context.Background(), from, to, after, false, 3, time.Unix(unix("2026-12-05T01:00:00Z"), 0), Options{Access: access}); err != nil {
		t.Fatal(err)
	}
	if got := <-queries; got.Get("useRoutedTransfers") != "" {
		t.Fatalf("metro times: no street transfers: %v", got)
	}

	// The fixture's options leave 15:32, 16:34 and 17:16; a day that ends 17:00 keeps two.
	end := time.Unix(unix("2026-12-04T17:00:00Z"), 0)
	its, err = c.Itineraries(context.Background(), from, to, after, true, 3, end, Options{})
	got = <-queries
	if err != nil || got.Get("arriveBy") != "true" || got.Get("time") != "2026-12-04T17:30:00Z" || got.Get("numItineraries") != "12" {
		t.Fatalf("last: %v %v", err, got)
	}
	if len(its) != 2 || its[1].DepartAt != unix("2026-12-04T16:34:00Z") {
		t.Fatalf("last: %d options %v", len(its), its)
	}

	// after 14:00: 17:16 is more than 3 h later.
	its, err = c.Itineraries(context.Background(), from, to, unix("2026-12-04T14:00:00Z"), false, 3, time.Unix(unix("2026-12-05T01:00:00Z"), 0), Options{})
	<-queries
	if err != nil || len(its) != 2 {
		t.Fatalf("window: %v %d options", err, len(its))
	}
}

// A timeout says so, and also hides the points.
func TestClientTimeoutHidesThePoints(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := (&Client{Base: srv.URL}).Plan(ctx, Query{From: plan.LatLon{Lat: 35.33921, Lon: 25.13361}, To: plan.LatLon{Lat: 35.308, Lon: 25.078}, Time: time.Unix(1796400000, 0)})
	if err == nil || strings.Contains(err.Error(), "35.3") || !strings.Contains(err.Error(), "deadline") {
		t.Fatalf("%v", err)
	}
}
