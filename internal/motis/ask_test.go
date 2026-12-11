package motis

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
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
	for range 2 { // and the second query without the metro (staseis-rt#217)
		if got := <-queries; got.Get("useRoutedTransfers") != "" {
			t.Fatalf("metro times: no street transfers: %v", got)
		}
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

// staseis-rt#217: with metro enter/exit times, a second query without the metro finds options
// that MOTIS pruned because a metro option beat them on paper only. Here metro A (06:00-06:47,
// 1 change) hides bus B (06:00-06:50, 1 change); with 5 min to enter and to leave the stations A
// takes 05:55-06:52, so B is the better one.
func TestItinerariesMetroAccessAsksWithoutMetro(t *testing.T) {
	metro, err := os.ReadFile("testdata/plan-athens-metro.json")
	if err != nil {
		t.Fatal(err)
	}
	bus := func(from, to, a, b, route string) Leg {
		return Leg{Mode: "BUS", RouteType: 3, StartTime: a, EndTime: b, RouteID: "athens_oasa:" + route,
			TripID: "20261204_06:00_athens_oasa:run:" + route, From: Place{StopID: "athens_oasa:" + from},
			To: Place{StopID: "athens_oasa:" + to}}
	}
	walk := func(a, b string) Leg { return Leg{Mode: "WALK", StartTime: a, EndTime: b} }
	alt, _ := json.Marshal(Response{Itineraries: []Itinerary{{StartTime: "2026-12-04T06:00:00Z",
		EndTime: "2026-12-04T06:50:00Z", Transfers: 1, Legs: []Leg{
			walk("2026-12-04T06:00:00Z", "2026-12-04T06:03:00Z"),
			bus("1", "2", "2026-12-04T06:03:00Z", "2026-12-04T06:20:00Z", "B1"),
			walk("2026-12-04T06:20:00Z", "2026-12-04T06:22:00Z"),
			bus("2", "3", "2026-12-04T06:22:00Z", "2026-12-04T06:46:00Z", "B2"),
			walk("2026-12-04T06:46:00Z", "2026-12-04T06:50:00Z")}}}})
	var mu sync.Mutex
	var asked []url.Values
	altStatus := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.URL.Query())
		st := altStatus
		mu.Unlock()
		if r.URL.Query().Get("transitModes") == "" {
			w.Write(metro)
			return
		}
		w.WriteHeader(st)
		w.Write(alt)
	}))
	defer srv.Close()
	c := &Client{Base: srv.URL}
	from, to := plan.LatLon{Lat: 37.9755, Lon: 23.7348}, plan.LatLon{Lat: 38.0739, Lon: 23.8113}
	after, end := unix("2026-12-04T05:50:00Z"), time.Unix(unix("2026-12-05T01:00:00Z"), 0)
	access := func(string) (int, int, bool) { return 300, 300, true }
	hasLine := func(its []plan.Itinerary, line string) bool {
		for _, it := range its {
			for _, l := range it.Legs {
				if l.Line == line {
					return true
				}
			}
		}
		return false
	}

	snapshot := func() []url.Values {
		mu.Lock()
		defer mu.Unlock()
		return append([]url.Values{}, asked...)
	}
	its, err := c.Itineraries(context.Background(), from, to, after, false, 3, end, Options{Access: access})
	if q := snapshot(); err != nil || len(q) != 2 {
		t.Fatalf("with metro times: %v, %d queries", err, len(q))
	}
	var modes string
	for _, q := range snapshot() {
		modes += q.Get("transitModes")
	}
	if !strings.Contains(modes, "BUS") || !strings.Contains(modes, "TRAM") || strings.Contains(modes, "SUBWAY") {
		t.Fatalf("the second query must leave out the metro only: %q", modes)
	}
	if !hasLine(its, "oasa:B1") || its[0].DepartAt != unix("2026-12-04T06:00:00Z") {
		t.Fatalf("the bus option is missing or not first: %+v", its)
	}
	for _, it := range its {
		if it.DepartAt == unix("2026-12-04T05:55:00Z") {
			t.Fatal("metro A (05:55-06:52 with its times) is beaten by the bus and must go")
		}
	}

	// The second query failing is no error: the metro answer stands.
	mu.Lock()
	asked, altStatus = nil, http.StatusInternalServerError
	mu.Unlock()
	its, err = c.Itineraries(context.Background(), from, to, after, false, 3, end, Options{Access: access})
	if err != nil || len(its) == 0 || hasLine(its, "oasa:B1") {
		t.Fatalf("second query down: %v %d", err, len(its))
	}

	// No metro times (Thessaloniki, citybus): one query, no mode filter.
	mu.Lock()
	asked = nil
	mu.Unlock()
	if _, err := c.Itineraries(context.Background(), from, to, after, false, 3, end, Options{}); err != nil ||
		len(snapshot()) != 1 || snapshot()[0].Get("transitModes") != "" {
		t.Fatalf("without metro times: %v %v", err, snapshot())
	}
}

// A second query that hangs never holds a ready first answer for long: altGrace, then the metro
// answer alone.
func TestItinerariesStalledSecondQuery(t *testing.T) {
	metro, err := os.ReadFile("testdata/plan-athens-metro.json")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("transitModes") != "" {
			<-r.Context().Done()
			return
		}
		w.Write(metro)
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	t0 := time.Now()
	its, err := (&Client{Base: srv.URL}).Itineraries(ctx, plan.LatLon{Lat: 37.9755, Lon: 23.7348},
		plan.LatLon{Lat: 38.0739, Lon: 23.8113}, unix("2026-12-04T05:50:00Z"), false, 3,
		time.Unix(unix("2026-12-05T01:00:00Z"), 0), Options{Access: func(string) (int, int, bool) { return 60, 60, true }})
	if err != nil || len(its) == 0 {
		t.Fatalf("%v %d", err, len(its))
	}
	if d := time.Since(t0); d > time.Second {
		t.Fatalf("waited %s for the second query", d)
	}
}

// The grace starts only when the first answer has an option to give: here its one metro option
// leaves before `after` once the 15 min to enter is added, so the slow second query is awaited.
func TestItinerariesSecondQueryAwaitedWhenFirstHasNothing(t *testing.T) {
	r := load(t, "plan-athens-metro.json")
	r.Itineraries = r.Itineraries[:1] // metro, leaves 06:00
	first, _ := json.Marshal(r)
	walk := func(a, b string) Leg { return Leg{Mode: "WALK", StartTime: a, EndTime: b} }
	second, _ := json.Marshal(Response{Itineraries: []Itinerary{{StartTime: "2026-12-04T06:00:00Z",
		EndTime: "2026-12-04T06:50:00Z", Legs: []Leg{
			walk("2026-12-04T06:00:00Z", "2026-12-04T06:03:00Z"),
			{Mode: "BUS", RouteType: 3, StartTime: "2026-12-04T06:03:00Z", EndTime: "2026-12-04T06:46:00Z",
				RouteID: "athens_oasa:B1", TripID: "20261204_06:00_athens_oasa:run:B1",
				From: Place{StopID: "athens_oasa:1"}, To: Place{StopID: "athens_oasa:2"}},
			walk("2026-12-04T06:46:00Z", "2026-12-04T06:50:00Z")}}}})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("transitModes") != "" {
			time.Sleep(altGrace + 200*time.Millisecond)
			w.Write(second)
			return
		}
		w.Write(first)
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	its, err := (&Client{Base: srv.URL}).Itineraries(ctx, plan.LatLon{Lat: 37.9755, Lon: 23.7348},
		plan.LatLon{Lat: 38.0739, Lon: 23.8113}, unix("2026-12-04T06:00:00Z"), false, 3,
		time.Unix(unix("2026-12-05T01:00:00Z"), 0), Options{Access: func(string) (int, int, bool) { return 900, 60, true }})
	if err != nil || len(its) != 1 || its[0].Legs[1].Line != "oasa:B1" {
		t.Fatalf("%v %+v", err, its)
	}
}

// staseis-rt#221: when MOTIS returns 0 itineraries because an endpoint had 0 street offsets,
// Itineraries retries with cardinal 90 m nudges on the unsnapped endpoint only (handling the
// arriveBy swap in debugOutput) and never retries when both endpoints already snapped.
func TestItinerariesSnapRetry(t *testing.T) {
	intPtr := func(v int) *int { return &v }
	good := load(t, "plan-her.json")
	after := unix("2026-12-04T15:00:00Z")
	end := time.Unix(unix("2026-12-05T01:00:00Z"), 0)
	from := plan.LatLon{Lat: 40.6323, Lon: 22.9409}
	to := plan.LatLon{Lat: 40.5197, Lon: 22.9709} // Thessaloniki airport unsnapped point

	t.Run("unsnapped dest retries and succeeds on nudge", func(t *testing.T) {
		var seen []url.Values
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			seen = append(seen, q)
			if q.Get("toPlace") == ll(to) {
				_ = json.NewEncoder(w).Encode(Response{
					DebugOutput: DebugOutput{StartOffsets: intPtr(12), DestOffsets: intPtr(0)},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(good)
		}))
		defer srv.Close()

		its, err := (&Client{Base: srv.URL}).Itineraries(context.Background(), from, to, after, false, 3, end, Options{})
		if err != nil || len(its) == 0 {
			t.Fatalf("expected itineraries after snap retry, got err=%v len=%d", err, len(its))
		}
		if len(seen) != 2 {
			t.Fatalf("expected 2 MOTIS calls (original + 1st nudge), got %d", len(seen))
		}
		if seen[1].Get("fromPlace") != ll(from) {
			t.Fatalf("fromPlace must stay unchanged: %q != %q", seen[1].Get("fromPlace"), ll(from))
		}
		if seen[1].Get("toPlace") == ll(to) {
			t.Fatal("toPlace must be nudged on retry")
		}
	})

	t.Run("arriveBy swaps start/dest offsets so n_start_offsets=0 nudges toPlace", func(t *testing.T) {
		var seen []url.Values
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			seen = append(seen, q)
			if q.Get("toPlace") == ll(to) {
				// Under arriveBy=true, MOTIS puts destination offsets in n_start_offsets.
				_ = json.NewEncoder(w).Encode(Response{
					DebugOutput: DebugOutput{StartOffsets: intPtr(0), DestOffsets: intPtr(12)},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(good)
		}))
		defer srv.Close()

		its, err := (&Client{Base: srv.URL}).Itineraries(context.Background(), from, to, after, true, 3, end, Options{})
		if err != nil || len(its) == 0 {
			t.Fatalf("expected itineraries under arriveBy snap retry, got err=%v len=%d", err, len(its))
		}
		if len(seen) != 2 {
			t.Fatalf("expected 2 calls, got %d", len(seen))
		}
		if seen[1].Get("fromPlace") != ll(from) || seen[1].Get("toPlace") == ll(to) {
			t.Fatalf("arriveBy retry must nudge toPlace only: from=%q to=%q", seen[1].Get("fromPlace"), seen[1].Get("toPlace"))
		}
	})

	t.Run("genuine empty with positive offsets makes no retry", func(t *testing.T) {
		calls := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			_ = json.NewEncoder(w).Encode(Response{
				DebugOutput: DebugOutput{StartOffsets: intPtr(5), DestOffsets: intPtr(3)},
			})
		}))
		defer srv.Close()

		its, err := (&Client{Base: srv.URL}).Itineraries(context.Background(), from, to, after, false, 3, end, Options{})
		if err != nil || len(its) != 0 {
			t.Fatalf("expected empty without error, got err=%v len=%d", err, len(its))
		}
		if calls != 1 {
			t.Fatalf("must not retry when both endpoints snapped, got %d calls", calls)
		}
	})

	t.Run("stops retrying once a nudge snaps even if no trips exist", func(t *testing.T) {
		calls := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			if calls == 1 {
				_ = json.NewEncoder(w).Encode(Response{
					DebugOutput: DebugOutput{StartOffsets: intPtr(5), DestOffsets: intPtr(0)},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(Response{
				DebugOutput: DebugOutput{StartOffsets: intPtr(5), DestOffsets: intPtr(2)},
			})
		}))
		defer srv.Close()

		its, err := (&Client{Base: srv.URL}).Itineraries(context.Background(), from, to, after, false, 3, end, Options{})
		if err != nil || len(its) != 0 {
			t.Fatalf("expected empty without error, got err=%v len=%d", err, len(its))
		}
		if calls != 2 {
			t.Fatalf("expected 2 calls (original + snapped empty), got %d", calls)
		}
	})
}
