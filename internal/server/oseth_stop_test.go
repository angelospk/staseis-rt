package server

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/gtfs/gtfstest"
	"github.com/angelospk/athens-transit-rt/internal/model"
	"github.com/angelospk/athens-transit-rt/internal/oseth"
	"github.com/angelospk/athens-transit-rt/internal/telematics"
)

const stopTimetable = `{"status_code":200,"data":{"id":"S3","trips":[
	{"id":"T02","route":{"id":"R1"},"shapeId":"SH","vehicle":{"id":"9999"},"arrivalInMinutes":1,"monitored":true},
	{"id":"T02","route":{"id":"R1"},"shapeId":"SH","vehicle":{"id":"0104"},"arrivalInMinutes":2,"monitored":true},
	{"id":"T03","route":{"id":"R1"},"shapeId":"SH","vehicle":{"id":"0202"},"arrivalInMinutes":6,"monitored":true,"delay":0},
	{"id":"T03","route":{"id":"R1"},"shapeId":"SH","vehicle":{"id":"999"},"arrivalInMinutes":7,"monitored":true},
	{"id":"T04","route":{"id":"R1"},"shapeId":"SH","vehicle":{"id":"444"},"arrivalInMinutes":1,"monitored":false,"delay":0}
]}}`

func TestV2OSETHStopBoard(t *testing.T) {
	now := monday1020
	a := oasaOnly(newThessApp(t, func() time.Time { return now }))
	a.stopArrivals = func(context.Context, string) ([]telematics.Arrival, error) {
		return []telematics.Arrival{{RouteCode: "SH", VehCode: "104", Minutes: 8}}, nil
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/stop/S3/timetable" {
			t.Errorf("asked %s", r.URL)
		}
		io.WriteString(w, stopTimetable)
	}))
	defer srv.Close()
	a.oseth.BaseURL = srv.URL
	raw, body := get(t, a, "/v1/stops/S3/arrivals")
	if raw.StatusCode != 200 || len(decodeArrivals(t, body).Arrivals) != 1 {
		t.Fatal(string(body))
	}
	v2get(t, a, "/v2/stops", nil)
	v2get(t, a, "/v2/stops/oseth:unknown", nil)
	if a.osethPollStop(t.Context()) {
		t.Fatal("unwatched stop fetched")
	}

	board := func(ns string) []model.Arrival {
		t.Helper()
		var s v2Stop
		if code, _ := v2get(t, a, "/v2/stops/"+esc(ns+":S3"), &s); code != 200 {
			t.Fatal(code)
		}
		return s.Arrivals
	}
	// Reads do not wait or hit OSETH inline. Both spellings share one request.
	cold := board("oseth")
	board("oasa")
	if a.oseth.Requests() != 0 || len(cold) == 0 || cold[0].VehicleLabel == nil || *cold[0].VehicleLabel != "104" {
		t.Fatalf("cold: %s", asJSON(cold))
	}
	if !a.osethPollStop(t.Context()) || a.osethPollStop(t.Context()) {
		t.Fatal("expected one refresh")
	}
	got := board("oseth")
	if len(got) != 4 || a.oseth.Requests() != 1 {
		t.Fatalf("warm: %s", asJSON(got))
	}
	want := model.Arrival{
		Line: "oseth:L", Stop: "oseth:S3", Headsign: "EAST", Source: model.SourceLive,
		At: now.Add(6 * time.Minute).Unix(), ScheduledAt: model.Ptr(now.Add(25 * time.Minute).Unix()),
		Run: model.Ptr("oseth:run:T03:2026-10-05"), Vehicle: model.Ptr("oseth:202"), VehicleLabel: model.Ptr("202"), Status: model.Running,
	}
	if asJSON(got[0]) != asJSON(want) || asJSON(got[1]) != asJSON(cold[0]) || got[1].At != now.Add(8*time.Minute).Unix() ||
		got[2].Source != model.SourceTable || got[2].Run == nil || *got[2].Run != "oseth:run:T04:2026-10-05" || got[3].Source != model.SourceTable {
		t.Fatalf("merged: %s", asJSON(got))
	}
	if code, _ := v2get(t, a, "/v2/runs/"+esc(*want.Run), nil); code != 200 {
		t.Fatalf("unresolvable run: %d", code)
	}
	if a.osethPollStop(t.Context()) {
		t.Fatal("polled again inside TTL")
	}
}

func TestOSETHStopDemandAndExpiry(t *testing.T) {
	now := monday1020
	a := newThessApp(t, func() time.Time { return now })
	w := a.world()
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/stop/S3/timetable" {
			t.Errorf("asked %s", r.URL)
		}
		if a.oseth.Requests() > 1 {
			rw.WriteHeader(503)
			return
		}
		io.WriteString(rw, stopTimetable)
	}))
	defer srv.Close()
	a.oseth.BaseURL = srv.URL
	a.watchOSETHStop(w, "S2", now)
	now = now.Add(stopArrivalsTTL)
	if a.osethPollStop(t.Context()) {
		t.Fatal("expired demand polled")
	}
	a.watchOSETHStop(w, "S3", now)
	if !a.osethPollStop(t.Context()) {
		t.Fatal("no poll")
	}
	now = now.Add(stopArrivalsTTL)
	if a.osethPollStop(t.Context()) {
		t.Fatal("recurring poll without a reader")
	}
	before := a.watchOSETHStop(w, "S3", now)
	if len(before) == 0 || !a.osethPollStop(t.Context()) || a.oseth.Errors() != 1 {
		t.Fatal("expected failed refresh")
	}
	after := a.watchOSETHStop(w, "S3", now)
	if len(after) == 0 || before[0].At != after[0].At || a.osethPollStop(t.Context()) {
		t.Fatal("retimed arrival or immediate retry")
	}
	now = now.Add(osethFresh - stopArrivalsTTL + time.Second)
	if len(a.watchOSETHStop(w, "S3", now)) != 0 {
		t.Fatal("stale answer")
	}
}

func TestOSETHStopValidatesRun(t *testing.T) {
	a := newThessApp(t, func() time.Time { return monday1020 })
	f := gtfstest.StraightLine{Stops: 5, Trips: 1, First: 23*3600 + 50*60, Leg: 5}.Feed(t)
	now := monday1020.Add(13*time.Hour + 41*time.Minute) // Tuesday 00:01, Monday's 24:05 at S3
	p := oseth.StopTrip{TripID: "T00", RouteID: "R1", ShapeID: "SH", VehicleID: "42", Minutes: 4}
	unknown, route, shape, far := p, p, p, p
	unknown.TripID = "bad"
	route.RouteID = "other"
	shape.ShapeID = "other"
	far.Minutes = 121
	rows := a.osethStopRows(f, "S3", now, []oseth.StopTrip{unknown, route, shape, far, p})
	if len(rows) != 1 || *rows[0].Run != "oseth:run:T00:2026-10-05" || *rows[0].ScheduledAt != now.Add(4*time.Minute).Unix() {
		t.Fatalf("overnight: %s", asJSON(rows))
	}
	if len(a.osethStopRows(f, "S4", now, []oseth.StopTrip{p})) != 0 || len(a.osethStopRows(f, "S3", now.AddDate(0, 0, 7), []oseth.StopTrip{p})) != 0 {
		t.Fatal("terminal or expired GTFS accepted")
	}
	primary := rows[0]
	primary.VehicleLabel = model.Ptr("99")
	primary.Vehicle = model.Ptr("oseth:99")
	primary.At += 60
	if got := mergeOSETHArrivals([]model.Arrival{primary}, rows, now); len(got) != 1 || got[0].At != primary.At {
		t.Fatal("same run twice or primary replaced")
	}
}

// The production worker can populate a board without any OASTH answer. While
// OSETH is pending, the handler still returns the normal timetable immediately.
func TestOSETHStopWithoutOASTH(t *testing.T) {
	now := monday1020
	a := oasaOnly(newThessApp(t, func() time.Time { return now }))
	a.stopArrivals = func(context.Context, string) ([]telematics.Arrival, error) { return nil, errQueueFull }
	wait, release := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(wait)
		select {
		case <-release:
			io.WriteString(w, stopTimetable)
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	a.oseth.BaseURL = srv.URL
	board := func() v2Stop {
		t.Helper()
		var s v2Stop
		if c, _ := v2get(t, a, "/v2/stops/oseth:S3", &s); c != 200 || len(s.Arrivals) == 0 {
			t.Fatalf("board: %d %s", c, asJSON(s))
		}
		return s
	}
	board()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); a.osethRun(ctx) }()
	select {
	case <-wait:
	case <-ctx.Done():
		t.Fatal("no stop request")
	}
	if b := board(); b.Arrivals[0].Source != model.SourceTable {
		t.Fatalf("cold: %s", asJSON(b))
	}
	close(release)
	for {
		if b := board(); b.Arrivals[0].Source == model.SourceLive {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("no OSETH fallback")
		case <-time.After(time.Millisecond):
		}
	}
	cancel()
	<-done
	if a.oseth.Requests() != 1 || a.oseth.Errors() != 0 {
		t.Fatal("duplicate refresh or failure")
	}
	if _, ok := a.cachedArrivals("S3", staleArrivalsMax); ok {
		t.Fatal("OSETH polluted the primary cache")
	}
	a.SetFeed(a.world().feed, nil)
	if b := board(); b.Arrivals[0].Source != model.SourceTable {
		t.Fatalf("previous feed leaked: %s", asJSON(b))
	}
}

// Equal times alone do not identify a run. Do not lose a different bus on
// the same line, or mutate the cached ETA while clamping a due arrival.
func TestOSETHStopEqualTimes(t *testing.T) {
	now := monday1020
	a := newThessApp(t, func() time.Time { return now })
	candidates := a.osethStopRows(a.world().feed, "S3", now, []oseth.StopTrip{
		{TripID: "T01", RouteID: "R1", ShapeID: "SH", VehicleID: "101"},
		{TripID: "T02", RouteID: "R1", ShapeID: "SH", VehicleID: "102"},
	})
	got := mergeOSETHArrivals(nil, candidates, now.Add(time.Second))
	if len(got) != 2 || got[0].At != now.Unix()+1 || candidates[0].At != now.Unix() {
		t.Fatalf("equal ETAs: %s", asJSON(got))
	}
}
