package motis

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/plan"
)

func load(t *testing.T, name string) *Response {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	var r Response
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	return &r
}

func unix(s string) int64 {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t.Unix()
}

func TestStripIDs(t *testing.T) {
	cases := map[string]string{
		"her_her:0114":                     "her:0114",
		"athens_stasy:54":                  "stasy:54",
		"athens_oasa:run:1_2@x:2026-12-04": "oasa:run:1_2@x:2026-12-04",
		"noprefix":                         "noprefix",
	}
	for in, want := range cases {
		if got := StripTag(in); got != want {
			t.Errorf("StripTag(%q) = %q, want %q", in, got, want)
		}
	}
	runs := map[string]string{
		"20261204_17:30_her_her:run:64851909:2026-12-04":        "her:run:64851909:2026-12-04",
		"20261204_07:47_athens_oasa:run:a_b-c@07:47:2026-12-04": "oasa:run:a_b-c@07:47:2026-12-04",
		"garbage": "",
	}
	for in, want := range runs {
		if got := RunOf(in); got != want {
			t.Errorf("RunOf(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMapHeraklion(t *testing.T) {
	r := load(t, "plan-her.json")
	its := Map(r, Options{})
	if len(its) != 3 {
		t.Fatalf("%d itineraries, want 3", len(its))
	}
	it := its[0]
	if it.DepartAt != unix("2026-12-04T15:32:00Z") || it.ArriveAt != unix("2026-12-04T16:24:00Z") ||
		it.DurationS != 52*60 || it.Transfers != 1 || it.WalkM != 498+868 {
		t.Fatalf("itinerary %+v", it)
	}
	if len(it.Modes) != 1 || it.Modes[0] != "bus" {
		t.Fatalf("modes %v", it.Modes)
	}
	kinds := []string{}
	for _, l := range it.Legs {
		kinds = append(kinds, l.Kind)
	}
	if strings.Join(kinds, ",") != "walk,ride,walk,ride,walk" {
		t.Fatalf("legs %v", kinds)
	}
	w0, r1, w2 := it.Legs[0], it.Legs[1], it.Legs[2]
	if w0.From.Stop != nil || w0.From.Lat != 35.3392 || w0.To.Stop == nil || *w0.To.Stop != "her:0114" {
		t.Fatalf("first walk places %+v %+v", w0.From, w0.To)
	}
	if w0.DistanceM != 498 || w0.DepartAt != unix("2026-12-04T15:32:00Z") || w0.ArriveAt != unix("2026-12-04T15:40:00Z") {
		t.Fatalf("first walk %+v", w0)
	}
	if len(w0.Shape) < 10 {
		t.Fatalf("walk shape along streets has %d points", len(w0.Shape))
	}
	if w0.Shape[0] != [2]float64{35.3392, 25.1336} || w0.Shape[len(w0.Shape)-1] != [2]float64{35.33798, 25.12867} {
		t.Fatalf("walk shape ends %v %v (5 decimals, ends at the leg's points)", w0.Shape[0], w0.Shape[len(w0.Shape)-1])
	}
	if len(w0.Steps) == 0 || w0.Steps[0].Turn != "continue" || w0.Steps[0].DistanceM != 25 {
		t.Fatalf("steps %+v", w0.Steps)
	}
	if s := w0.Steps[1]; s.Street != "Δαιδάλου" || s.DistanceM != 5 || s.Lat == 0 || s.Lon == 0 {
		t.Fatalf("second step %+v", s)
	}
	if r1.Line != "her:11" || r1.Mode != "bus" || r1.Run != "her:run:64851909:2026-12-04" ||
		r1.Headsign != "ΛΙΜΑΝΙ - ΠΑΓΝΗ - ΙΤΕ (Μ)" || r1.Hops != 21 {
		t.Fatalf("ride %+v", r1)
	}
	if r1.From.Stop == nil || *r1.From.Stop != "her:0114" || r1.To.Stop == nil || *r1.To.Stop != "her:2018" {
		t.Fatal("ride stops")
	}
	if len(r1.Shape) < 2 || r1.Steps != nil {
		t.Fatalf("ride shape %d steps %v", len(r1.Shape), r1.Steps)
	}
	if w2.DistanceM != 0 || w2.ArriveAt != unix("2026-12-04T16:03:00Z") || len(w2.Shape) < 2 {
		t.Fatalf("transfer walk %+v", w2)
	}
}

func TestMapEmpty(t *testing.T) {
	if its := Map(load(t, "plan-her-empty.json"), Options{}); its == nil || len(its) != 0 {
		t.Fatalf("want an empty non-nil slice, got %v", its)
	}
}

func TestMapMetroAccess(t *testing.T) {
	r := load(t, "plan-athens-metro.json")
	plain := Map(r, Options{})
	access := func(stop string) (int, int, bool) {
		switch stop {
		case "stasy:234":
			return 140, 120, true // first ride boards here
		case "stasy:130":
			return 80, 70, true // last ride alights here
		}
		return 0, 0, false
	}
	got := Map(r, Options{Access: access})
	if len(got) != len(plain) {
		t.Fatal("access changed the count")
	}
	a, b := plain[0], got[0]
	if b.DepartAt != a.DepartAt-140 || b.Legs[0].DepartAt != a.Legs[0].DepartAt-140 {
		t.Fatalf("enter time not added to the first walk: %d vs %d", b.DepartAt, a.DepartAt)
	}
	n := len(b.Legs) - 1
	if b.ArriveAt != a.ArriveAt+70 || b.Legs[n].ArriveAt != a.Legs[n].ArriveAt+70 {
		t.Fatalf("exit time not added to the last walk: %d vs %d", b.ArriveAt, a.ArriveAt)
	}
	if b.DurationS != a.DurationS+210 {
		t.Fatalf("duration %d vs %d", b.DurationS, a.DurationS)
	}
	if b.Legs[1].DepartAt != a.Legs[1].DepartAt || b.Legs[1].Mode != "metro" {
		t.Fatal("the ride itself must not move")
	}
}

func TestMapInsertsZeroWalks(t *testing.T) {
	// A response that starts on a stop with a ride and has two rides back to back.
	r := load(t, "plan-her.json")
	it := r.Itineraries[0]
	it.Legs = []Leg{it.Legs[1], it.Legs[3]}
	it.StartTime, it.EndTime = it.Legs[0].StartTime, it.Legs[1].EndTime
	r.Itineraries = []Itinerary{it}
	got := Map(r, Options{})[0]
	kinds := []string{}
	for _, l := range got.Legs {
		kinds = append(kinds, l.Kind)
	}
	if strings.Join(kinds, ",") != "walk,ride,walk,ride,walk" {
		t.Fatalf("legs %v: every itinerary starts and ends with a walk and walks alternate with rides", kinds)
	}
	for _, i := range []int{0, 2, 4} {
		l := got.Legs[i]
		if l.DistanceM != 0 || l.ArriveAt != l.DepartAt || len(l.Shape) != 2 {
			t.Fatalf("inserted walk %d: %+v", i, l)
		}
	}
	if got.Legs[2].DepartAt != got.Legs[1].ArriveAt {
		t.Fatal("the inserted transfer walk starts when the ride arrives")
	}
}

func it(dep, arr int64, tr int) plan.Itinerary {
	return plan.Itinerary{DepartAt: dep, ArriveAt: arr, Transfers: tr, DurationS: arr - dep}
}

func TestSelect(t *testing.T) {
	// §9: an option is left out when another leaves at the same time or later, arrives at the
	// same time or earlier and has no more transfers. Options leaving before after are dropped.
	in := []plan.Itinerary{
		it(1000, 5000, 1), // dominated by 1100-4800 (1 transfer)
		it(900, 4000, 0),  // before after
		it(1100, 4800, 1),
		it(1100, 4800, 2), // dominated: same times, more transfers
		it(1200, 5200, 1),
		it(1300, 6000, 0),
		it(1400, 6100, 2),
	}
	got := Select(in, 1000, false, 3)
	want := [][3]int64{{1100, 4800, 1}, {1200, 5200, 1}, {1300, 6000, 0}}
	if len(got) != len(want) {
		t.Fatalf("got %d: %+v", len(got), got)
	}
	for i, w := range want {
		if got[i].DepartAt != w[0] || got[i].ArriveAt != w[1] || int64(got[i].Transfers) != w[2] {
			t.Fatalf("%d: %+v, want %v", i, got[i], w)
		}
	}
	last := Select(in, 1000, true, 2)
	if len(last) != 2 || last[0].DepartAt != 1300 || last[1].DepartAt != 1400 {
		t.Fatalf("last=true: %+v", last)
	}
	if got := Select(nil, 0, false, 3); got == nil || len(got) != 0 {
		t.Fatal("Select(nil) is an empty non-nil slice")
	}
}

func TestLegJSONSteps(t *testing.T) {
	r := load(t, "plan-her.json")
	l := Map(r, Options{})[0].Legs[0]
	b, err := json.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"steps":[{"turn":"continue","street":"","distance_m":25,"lat":`) {
		t.Fatalf("walk JSON: %s", b)
	}
	ride, _ := json.Marshal(Map(r, Options{})[0].Legs[1])
	if strings.Contains(string(ride), "steps") {
		t.Fatal("a ride has no steps key")
	}
	plainWalk, _ := json.Marshal(plan.Leg{Kind: plan.KindWalk, Shape: [][2]float64{{1, 2}, {1, 2}}})
	if strings.Contains(string(plainWalk), "steps") {
		t.Fatal("a walk with no steps has no steps key (RAPTOR answers stay as in rev 16)")
	}
}

func TestClient(t *testing.T) {
	body, _ := os.ReadFile("testdata/plan-her.json")
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Path + "?" + r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		w.Write(body)
	}))
	defer srv.Close()
	c := &Client{Base: srv.URL, HTTP: srv.Client()}
	at := time.Unix(unix("2026-12-04T15:30:00Z"), 0)
	r, err := c.Plan(context.Background(), Query{From: plan.LatLon{Lat: 35.3392, Lon: 25.1336},
		To: plan.LatLon{Lat: 35.308, Lon: 25.078}, Time: at, N: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Itineraries) != 3 {
		t.Fatalf("%d itineraries", len(r.Itineraries))
	}
	for _, want := range []string{"/api/v6/plan?", "fromPlace=35.3392%2C25.1336", "toPlace=35.308%2C25.078",
		"time=2026-12-04T15%3A30%3A00Z", "numItineraries=5"} {
		if !strings.Contains(got, want) {
			t.Fatalf("request %s lacks %s", got, want)
		}
	}
	if strings.Contains(got, "arriveBy=true") {
		t.Fatal("arriveBy only when asked")
	}
	if _, err := c.Plan(context.Background(), Query{Time: at, N: 2, ArriveBy: true}); err != nil || !strings.Contains(got, "arriveBy=true") {
		t.Fatalf("arriveBy: %v %s", err, got)
	}
	// staseis-rt#216: every change at least 2 min, walks at 1.33 m/s, both directions; street
	// transfers between stops only when asked.
	for _, q := range []Query{{Time: at, N: 2}, {Time: at, N: 2, ArriveBy: true, RoutedTransfers: true}} {
		if _, err := c.Plan(context.Background(), q); err != nil {
			t.Fatal(err)
		}
		v, _ := url.ParseQuery(strings.SplitN(got, "?", 2)[1])
		routed := ""
		if q.RoutedTransfers {
			routed = "true"
		}
		if v.Get("minTransferTime") != "2" || v.Get("pedestrianSpeed") != "1.33" || v.Get("useRoutedTransfers") != routed {
			t.Fatalf("%+v: %v", q, v)
		}
	}
}

func TestClientErrors(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	}))
	defer slow.Close()
	c := &Client{Base: slow.URL, HTTP: slow.Client()}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	t0 := time.Now()
	if _, err := c.Plan(ctx, Query{Time: time.Now(), N: 1}); err == nil || time.Since(t0) > time.Second {
		t.Fatalf("timeout: err %v after %v", err, time.Since(t0))
	}
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"x"}`, http.StatusInternalServerError)
	}))
	defer bad.Close()
	c = &Client{Base: bad.URL, HTTP: bad.Client()}
	if _, err := c.Plan(context.Background(), Query{Time: time.Now(), N: 1}); err == nil {
		t.Fatal("HTTP 500: want an error")
	}
	var nilClient *Client
	if _, err := nilClient.Plan(context.Background(), Query{}); err == nil {
		t.Fatal("nil client: want an error (MOTIS not configured)")
	}
}
