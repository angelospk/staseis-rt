package server

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/geo"
	"github.com/angelospk/athens-transit-rt/internal/gtfs"
	"github.com/angelospk/athens-transit-rt/internal/gtfs/gtfstest"
	"github.com/angelospk/athens-transit-rt/internal/livespeed"
	"github.com/angelospk/athens-transit-rt/internal/match"
	"github.com/angelospk/athens-transit-rt/internal/sched"
	"github.com/angelospk/athens-transit-rt/internal/segspeed"
)

func stopBody(t *testing.T, a *App, id string) (StopResponse, int) {
	t.Helper()
	res, body := get(t, a, "/v1/stops/"+id)
	if res.StatusCode != 200 {
		t.Fatalf("%s: %d %s", id, res.StatusCode, body)
	}
	var sr StopResponse
	if err := json.Unmarshal(body, &sr); err != nil {
		t.Fatal(err)
	}
	return sr, maxAge(t, res)
}

// liveRows are the arrivals with a bus.
func liveRows(sr StopResponse) []StopArrival {
	var out []StopArrival
	for _, r := range sr.Arrivals {
		if r.Source == "live" {
			out = append(out, r)
		}
	}
	return out
}

func asJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// The test line: S0..S4 every ~880 m due east, trips every 10 min from 10:00, 5 min a stop.
// Vehicle 44548 is between S2 and S3 at 10:19:50, matched to T00 (next stop S3), 440 s late;
// vehicle 9 is far away. At S3 it arrives after half a stop's scheduled running time (10:22:20,
// 140 s after 10:20); the trips that have not left yet follow, from the timetable, three rows
// per variant in all.
func TestStopArrivals(t *testing.T) {
	a := newApp(t, monday1020)
	poll(a, monday1020)

	t.Run("the buses on their way, then the trips that have not left", func(t *testing.T) {
		sr, ma := stopBody(t, a, "S3")
		if ma != stopMaxAge || sr.Stop.ID != "S3" || sr.Stop.Name != "STOP 3" || strings.Join(sr.Lines, ",") != "L" ||
			sr.UpdatedAt != monday1020.Unix() || len(sr.Arrivals) != 3 {
			t.Fatalf("max-age %d, %s", ma, asJSON(sr))
		}
		live := sr.Arrivals[0]
		fix := monday1020.Add(-10 * time.Second).Unix()
		if live.Source != "live" || live.Line != "L" || live.Vehicle != "44548" || *live.TripID != "T00" || live.Variant != "SH" ||
			live.Headsign != "EAST" || live.DelayS != 440 || live.PositionAt != fix || *live.StopsAway != 1 ||
			math.Abs(float64(*live.DistanceM)-440) > 10 ||
			*live.Scheduled != time.Date(2026, 10, 5, 10, 15, 0, 0, gtfs.Athens).Unix() ||
			math.Abs(float64(live.At-fix-150)) > 3 || live.EtaS != int(live.At-monday1020.Unix()) {
			t.Fatalf("live row %s", asJSON(live))
		}
		// T01 left at 10:10 with no bus: not shown. T02 leaves now, T03 at 10:30.
		for i, want := range []string{"T02", "T03"} {
			r := sr.Arrivals[i+1]
			at := time.Date(2026, 10, 5, 10, 35+10*i, 0, 0, gtfs.Athens).Unix()
			if r.Source != "schedule" || *r.TripID != want || r.At != at || *r.Scheduled != at || r.Vehicle != "" ||
				r.PositionAt != 0 || r.StopsAway != nil || r.DistanceM != nil || r.Variant != "SH" {
				t.Fatalf("schedule row %d %s", i, asJSON(r))
			}
		}
		if !a.sched.IsWatched("L") {
			t.Error("a stop with a bus on the way must mark its line watched")
		}
	})

	t.Run("a stop the bus has passed: its lines, the timetable only", func(t *testing.T) {
		sr, _ := stopBody(t, a, "S0")
		if strings.Join(sr.Lines, ",") != "L" || len(sr.Arrivals) != 3 || len(liveRows(sr)) != 0 {
			t.Fatalf("got %s", asJSON(sr))
		}
	})

	t.Run("every trip ends at S4: its line, nobody gets on there", func(t *testing.T) {
		sr, _ := stopBody(t, a, "S4")
		if strings.Join(sr.Lines, ",") != "L" || sr.Arrivals == nil || len(sr.Arrivals) != 0 {
			t.Fatalf("got %s", asJSON(sr))
		}
	})

	t.Run("an unknown stop", func(t *testing.T) {
		res, body := get(t, a, "/v1/stops/NOPE")
		if res.StatusCode != 404 || !strings.Contains(string(body), `"unknown_stop"`) {
			t.Fatalf("%d %s", res.StatusCode, body)
		}
	})
}

func TestStopArrivalsLateBusIsDueNow(t *testing.T) {
	// 4 minutes on, the bus is still before S3 by its last fix (due 10:22:20): due now, never a negative wait.
	a := newApp(t, monday1020)
	poll(a, monday1020)
	a.now = func() time.Time { return monday1020.Add(4 * time.Minute) }
	sr, _ := stopBody(t, a, "S3")
	if l := liveRows(sr); len(l) != 1 || l[0].EtaS != 0 || l[0].At != monday1020.Add(4*time.Minute).Unix() {
		t.Fatalf("got %s", asJSON(sr))
	}
}

func TestStopArrivalsDropOldFixes(t *testing.T) {
	// A bus not heard of for longer than staleFix may be gone: not promised.
	a := newAppWith(t, sched.DefaultConfig(), func() time.Time { return monday1020.Add(staleFix) })
	poll(a, monday1020)
	if sr, _ := stopBody(t, a, "S3"); len(liveRows(sr)) != 0 {
		t.Fatalf("got %s", asJSON(sr))
	}
}

func TestStopArrivalsBusThatChangedLines(t *testing.T) {
	// 44548 reports on another line after its fix on L: its L result is old news.
	a := newApp(t, monday1020)
	poll(a, monday1020)
	a.mu.Lock()
	a.setLineLocked("Α1", &lineData{updated: monday1020, feed: a.w.feed, results: []match.Result{{VehicleID: "44548", Line: "Α1", Trip: -1, Time: monday1020}}})
	a.mu.Unlock()
	if sr, _ := stopBody(t, a, "S3"); len(liveRows(sr)) != 0 {
		t.Fatalf("got %s", asJSON(sr))
	}
}

func TestStopWatchesOnlyLinesWithABusOnTheWay(t *testing.T) {
	// S0 is behind the only bus of L: nothing comes but the timetable, so L is not asked of OASA more often.
	a := newApp(t, monday1020)
	poll(a, monday1020)
	get(t, a, "/v1/stops/S0")
	if a.sched.IsWatched("L") {
		t.Fatal("a stop with no bus on the way must not mark its lines watched")
	}
	get(t, a, "/v1/stops/S3")
	if !a.sched.IsWatched("L") {
		t.Fatal("a stop with a bus on the way must mark its line watched")
	}
}

// With typical speeds (5 m/s over the shape) they replace the timetable's running time.
func TestStopBoardTypicalSpeeds(t *testing.T) {
	a := newApp(t, monday1020)
	a.segs.Store(typicalTable(t, monday1020, a.gtfsVersion()))
	poll(a, monday1020)
	sr, _ := stopBody(t, a, "S3")
	if r := sr.Arrivals[0]; r.Source != "live" || math.Abs(float64(r.At-r.PositionAt)-float64(*r.DistanceM)/5) > 3 {
		t.Fatalf("live row %s", asJSON(r))
	}
}

// A matched bus waiting at its first stop leaves at its scheduled departure: T03 at 10:30,
// at S2 ten minutes later.
func TestStopBoardWaitingAtFirstStop(t *testing.T) {
	now := time.Date(2026, 10, 5, 10, 25, 0, 0, gtfs.Athens)
	a := newApp(t, now)
	pollOne(a, now, "w", 23.7001, now.Add(-10*time.Second))
	sr, _ := stopBody(t, a, "S2")
	l := liveRows(sr)
	at := time.Date(2026, 10, 5, 10, 40, 0, 0, gtfs.Athens).Unix()
	if len(l) != 1 || *l[0].TripID != "T03" || l[0].At != at || *l[0].Scheduled != at || *l[0].StopsAway != 3 {
		t.Fatalf("arrivals %s", asJSON(sr.Arrivals))
	}
	for _, x := range sr.Arrivals {
		if x.TripID != nil && *x.TripID == "T03" && x.Source == "schedule" {
			t.Fatal("T03 listed twice: its bus and its timetable")
		}
	}
}

// At night no trip fits, so the bus is unmatched: placed on its shape, it comes at the default
// speed with no trip; standing at its first stop, it has no time and is left out.
func TestStopBoardUnmatched(t *testing.T) {
	now := time.Date(2026, 10, 5, 3, 0, 0, 0, gtfs.Athens)
	a := newApp(t, now)
	pollOne(a, now, "u", 23.715, now.Add(-10*time.Second))
	sr, _ := stopBody(t, a, "S3")
	if len(sr.Arrivals) != 1 {
		t.Fatalf("arrivals %s", asJSON(sr.Arrivals))
	}
	r := sr.Arrivals[0]
	if r.TripID != nil || r.Scheduled != nil || r.Vehicle != "u" || r.DelayS != 0 || *r.StopsAway != 2 ||
		math.Abs(float64(r.At-r.PositionAt)-float64(*r.DistanceM)/boardDefaultMS) > 2 {
		t.Fatalf("unmatched row %s", asJSON(r))
	}
	// Standing at S0 over two polls (speed 0).
	a2 := newApp(t, now)
	pollOne(a2, now, "s", 23.7001, now.Add(-60*time.Second))
	pollOne(a2, now, "s", 23.7001, now.Add(-10*time.Second))
	if sr, _ = stopBody(t, a2, "S2"); len(sr.Arrivals) != 0 {
		t.Fatalf("waiting unmatched %s", asJSON(sr.Arrivals))
	}
}

// After the timetable expired, buses still match (PlanningTime) and come; the timetable's own
// trips are not listed, their times may not be OASA's any more.
func TestStopBoardExpiredTimetable(t *testing.T) {
	after := time.Date(2026, 10, 12, 10, 20, 0, 0, gtfs.Athens) // Monday; feed ended 2026-10-06
	a := newApp(t, after)
	poll(a, after)
	sr, _ := stopBody(t, a, "S3")
	if len(sr.Arrivals) != 1 || sr.Arrivals[0].Source != "live" || sr.Arrivals[0].TripID == nil {
		t.Fatalf("arrivals %s", asJSON(sr.Arrivals))
	}
}

// A matched bus standing at the stop (its next stop already the one after) is due now.
func TestStopBoardAtTheStop(t *testing.T) {
	a := newApp(t, monday1020)
	pollOne(a, monday1020, "at", 23.7201, monday1020.Add(-10*time.Second)) // ~9 m past S2
	sr, _ := stopBody(t, a, "S2")
	l := liveRows(sr)
	if len(l) != 1 || l[0].TripID == nil || *l[0].TripID != "T01" || *l[0].StopsAway != 1 || *l[0].DistanceM != 0 ||
		l[0].EtaS != 0 || l[0].At != monday1020.Unix() {
		t.Fatalf("arrivals %s", asJSON(sr.Arrivals))
	}
}

func TestStopBoardErrors(t *testing.T) {
	a := newApp(t, monday1020)
	for _, p := range []string{"/v1/stops/NOPE", "/v1/stops/S3/x", "/v1/stops/..%2FS3", "/v1/stops/" + strings.Repeat("9", 2048), "/v1/stops/"} {
		res, body := get(t, a, p)
		if res.StatusCode != 404 || !json.Valid(body) || maxAge(t, res) > 60 {
			t.Fatalf("%.40s: %d %s", p, res.StatusCode, body)
		}
	}
	a.mu.Lock()
	a.w = nil
	a.mu.Unlock()
	if res, body := get(t, a, "/v1/stops/S3"); res.StatusCode != 503 || !strings.Contains(string(body), "warming_up") {
		t.Fatalf("no feed: %d %s", res.StatusCode, body)
	}
}

// The JSON field names must be exactly those of the contract fixture.
func TestStopJSONMatchesFixture(t *testing.T) {
	a := newApp(t, monday1020)
	poll(a, monday1020)
	_, body := get(t, a, "/v1/stops/S3")
	fix, err := os.ReadFile("../../docs/fixtures/stop-61000.json")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := keys(t, body), keys(t, fix); !reflect.DeepEqual(got, want) {
		t.Fatalf("keys %v, fixture %v", got, want)
	}
}

// The timetable's running time to the stop ends at its arrival, not after its wait there; the
// waits at the stops on the way count.
func TestStopBoardTravelEndsAtArrival(t *testing.T) {
	a := newApp(t, monday1020)
	a.SetFeed(gtfstest.StraightLine{Stops: 5, Trips: 6, First: 10 * 3600, Headway: 10, Leg: 5, Dwell: 60}.Feed(t), nil)
	w := a.world()
	f := w.feed
	trip := f.Trip(0)
	g := w.matcher.Geometry(trip)
	if got := boardTravel(f, g, f.ShapeID(trip), nil, nil, 0, 0, trip, g.StopAlong[2], g.StopAlong[3]); math.Abs(got-240) > 1 {
		t.Fatalf("S2 to S3: %.0f s, want 240 (leaves 10:11, due 10:15)", got)
	}
	if got := boardTravel(f, g, f.ShapeID(trip), nil, nil, 0, 0, trip, g.StopAlong[1], g.StopAlong[3]); math.Abs(got-540) > 1 {
		t.Fatalf("S1 to S3: %.0f s, want 540 (the wait at S2 counts)", got)
	}
}

// A bus whose fix is stale, or that went on to another line, no longer runs its trip: the
// trip's timetable row comes back.
func TestStopBoardGoneBusLeavesItsTripToTheTimetable(t *testing.T) {
	now := time.Date(2026, 10, 5, 10, 25, 0, 0, gtfs.Athens)
	isT03 := func(sr StopResponse) (live, sched bool) {
		for _, r := range sr.Arrivals {
			if r.TripID != nil && *r.TripID == "T03" {
				live, sched = live || r.Source == "live", sched || r.Source == "schedule"
			}
		}
		return
	}
	a := newAppWith(t, sched.DefaultConfig(), func() time.Time { return now.Add(staleFix) })
	pollOne(a, now, "w", 23.7001, now.Add(-10*time.Second)) // waiting at S0 for T03 (10:30)
	if live, sch := isT03(func() StopResponse { sr, _ := stopBody(t, a, "S2"); return sr }()); live || !sch {
		t.Fatalf("stale bus: live %v, schedule %v", live, sch)
	}
	b := newApp(t, now)
	pollOne(b, now, "w", 23.7001, now.Add(-10*time.Second))
	b.mu.Lock()
	b.setLineLocked("Α1", &lineData{updated: now, feed: b.w.feed, results: []match.Result{{VehicleID: "w", Line: "Α1", Trip: -1, Time: now}}})
	b.mu.Unlock()
	if live, sch := isT03(func() StopResponse { sr, _ := stopBody(t, b, "S2"); return sr }()); live || !sch {
		t.Fatalf("bus on another line: live %v, schedule %v", live, sch)
	}
}

// At 23:50 on Sunday the trips of Monday's service from 00:10 are within the hour.
func TestStopBoardScheduleAcrossMidnight(t *testing.T) {
	now := time.Date(2026, 10, 4, 23, 50, 0, 0, gtfs.Athens)
	a := newApp(t, now)
	a.SetFeed(gtfstest.StraightLine{Stops: 5, Trips: 6, First: 10 * 60, Headway: 10, Leg: 5}.Feed(t), nil)
	sr, _ := stopBody(t, a, "S2")
	at := time.Date(2026, 10, 5, 0, 20, 0, 0, gtfs.Athens).Unix()
	if len(sr.Arrivals) == 0 || sr.Arrivals[0].Source != "schedule" || *sr.Arrivals[0].TripID != "T00" || sr.Arrivals[0].At != at {
		t.Fatalf("arrivals %s", asJSON(sr.Arrivals))
	}
}

// After a restart a line polled now has no poll yet: the board says so (warming, short cache)
// instead of passing an empty board off as no bus coming (#130).
func TestStopBoardWarmingUntilLinesArePolled(t *testing.T) {
	a := newApp(t, monday1020)
	sr, ma := stopBody(t, a, "S3")
	if !sr.Warming || ma != minMaxAge {
		t.Fatalf("before the first poll: warming %v, max-age %d", sr.Warming, ma)
	}
	poll(a, monday1020)
	sr, ma = stopBody(t, a, "S3")
	if sr.Warming || ma != stopMaxAge {
		t.Fatalf("after the poll: warming %v, max-age %d", sr.Warming, ma)
	}
	a.mu.Lock()
	a.warming["L"] = true // its route codes are not known yet
	a.mu.Unlock()
	if sr, _ = stopBody(t, a, "S3"); !sr.Warming {
		t.Fatal("a line whose routes are not known yet must make the board warming")
	}
}

// Today's traffic counts on the stop board as on the path ahead of a bus: two buses of any
// line that just crawled over a stretch make the ETA over it longer than the timetable says,
// and a stretch no bus crossed lately keeps the timetable's time.
func TestStopBoardTravelFollowsLiveSpeeds(t *testing.T) {
	a := newApp(t, monday1020)
	a.SetFeed(gtfstest.StraightLine{Stops: 5, Trips: 6, First: 10 * 3600, Headway: 10, Leg: 5, Dwell: 60}.Feed(t), nil)
	w := a.world()
	f := w.feed
	trip := f.Trip(0)
	g := w.matcher.Geometry(trip)
	g = &geo.Geometry{Line: g.Line, StopAlong: g.StopAlong, FromShape: true}
	now := monday1020.Unix()
	roads := livespeed.New()
	from, to := g.StopAlong[2], g.StopAlong[3]
	// Two buses crossed the whole stretch at 1 m/s, 100 m between fixes, ending a minute ago.
	for _, id := range []string{"A", "B"} {
		for s0 := from; s0 < to; s0 += 100 {
			s1 := math.Min(s0+100, to)
			t1 := now - 60 - int64(to-s1)
			roads.Pass(id, g.Line, s0, s1, t1-int64(s1-s0), t1)
		}
	}
	base := boardTravel(f, g, f.ShapeID(trip), nil, nil, now, 0, trip, from, to)
	live := boardTravel(f, g, f.ShapeID(trip), nil, roads, now, 0, trip, from, to)
	if want := to - from; math.Abs(live-want) > 1 {
		t.Fatalf("with live speeds: %.0f s, want %.0f (1 m/s over %.0f m), timetable alone %.0f", live, want, to-from, base)
	}
	// Live on part of a bin only: each piece at its live time or at the timetable's own time
	// there, so a stop's dwell in the bin stays where it is (staseis-rt#107 review).
	stop := g.StopAlong[3]
	b0 := math.Floor(stop/segspeed.BinM) * segspeed.BinM
	b1 := b0 + segspeed.BinM
	part := livespeed.New()
	for _, id := range []string{"A", "B"} {
		part.Pass(id, g.Line, b1-50, b1, now-110, now-60)
	}
	want, liveM, liveS := 0.0, 0.0, 0.0
	for p := b0; p < b1; p += boardPieceM {
		q := min(b1, p+boardPieceM)
		if v, ok := part.Over(g.Line, p, q, nil, now); ok {
			want += (q - p) / max(v, boardMinBinMS)
			liveM, liveS = liveM+q-p, liveS+(q-p)/max(v, boardMinBinMS)
		} else {
			want += schedAt(f, g, trip, q, false) - schedAt(f, g, trip, p, false)
		}
	}
	fixed := boardTravel(f, g, f.ShapeID(trip), nil, nil, now, 0, trip, b0, b1)
	if liveM == 0 || liveM >= b1-b0 || stop >= b1-liveM {
		t.Fatalf("test road: live over %.0f m of [%.0f, %.0f), stop at %.0f", liveM, b0, b1, stop)
	}
	if prorated := liveS + (b1-b0-liveM)*fixed/(b1-b0); math.Abs(prorated-want) < 5 {
		t.Fatalf("the test needs a bin where the dwell is not spread evenly: %.0f vs %.0f", prorated, want)
	}
	if got := boardTravel(f, g, f.ShapeID(trip), nil, part, now, 0, trip, b0, b1); math.Abs(got-want) > 1 {
		t.Fatalf("partly live bin: %.0f s, want %.0f (timetable alone %.0f)", got, want, fixed)
	}
	// A stretch nobody crossed: as before.
	if got := boardTravel(f, g, f.ShapeID(trip), nil, roads, now, 0, trip, g.StopAlong[0], g.StopAlong[1]); math.Abs(got-base) > 1 {
		t.Fatalf("no live speeds: %.0f s, want %.0f", got, base)
	}
}

// referenceBoardTravel is the pre-optimization boardTravel using per-piece roads.Over and schedAt.
func referenceBoardTravel(f *gtfs.Feed, g *geo.Geometry, shape string, tab *segspeed.Table, roads *livespeed.Grid, now int64, slot int, trip *gtfs.Trip, from, to float64) float64 {
	if !g.FromShape {
		tab, roads = nil, nil
	}
	if trip != nil && f.NumStops(trip) < 2 {
		trip = nil
	}
	secs := 0.0
	for x := from; x < to; {
		bin := int(math.Floor(x / segspeed.BinM))
		end := min(to, float64(bin+1)*segspeed.BinM)
		var typical *float64
		if v, ok := tab.Speed(shape, bin, slot); ok {
			v = max(v, boardMinBinMS)
			typical = &v
		}
		switch {
		case typical != nil:
			if v, ok := roads.Over(g.Line, x, end, typical, now); ok {
				secs += (end - x) / max(v, boardMinBinMS)
			} else {
				secs += (end - x) / *typical
			}
		default:
			for p := x; p < end; {
				q := min(end, p+boardPieceM)
				if v, ok := roads.Over(g.Line, p, q, nil, now); ok {
					secs += (q - p) / max(v, boardMinBinMS)
				} else if trip != nil {
					secs += schedAt(f, g, trip, q, q == to) - schedAt(f, g, trip, p, false)
				} else {
					secs += (q - p) / boardDefaultMS
				}
				p = q
			}
		}
		x = end
	}
	return secs
}

func TestBoardTravelParity(t *testing.T) {
	f := gtfstest.StraightLine{Stops: 8, Trips: 6, First: 10 * 3600, Headway: 10, Leg: 4, Dwell: 60}.Feed(t)
	trip := f.Trip(0)
	shape := f.ShapeID(trip)
	// Multi-vertex curved route with turns and duplicate zero-span vertices.
	pts := [][2]float64{
		{0, 0}, {0, 0}, {400, 0}, {400, 0}, {400, 500},
		{900, 1000}, {900, 1000}, {1600, 1000}, {1600, 1800}, {2600, 1800},
	}
	line := geo.NewPolyline(pts)
	length := line.Length()
	stops := make([]float64, 8)
	for i := range stops {
		stops[i] = float64(i) * (length / 7.0)
	}
	// Include a duplicate zero-span stop pair in a separate geometry to test bisect_right parity.
	stopsWithDup := slices.Clone(stops)
	stopsWithDup[4] = stopsWithDup[3]

	now := monday1020.Unix()
	slot := segspeed.Slot(monday1020, gtfs.Athens)
	tab := typicalTable(t, monday1020, "test")

	partialRoads := livespeed.New()
	for _, id := range []string{"A", "B"} {
		// Cover parts of several 200 m bins, including across a stop and a slow < boardMinBinMS jam.
		partialRoads.Pass(id, line, 150, 450, now-200, now-100)
		partialRoads.Pass(id, line, 950, 1100, now-180, now-150)
		partialRoads.Pass(id, line, 1750, 1850, now-360, now-100) // ~0.38 m/s < boardMinBinMS
	}
	emptyRoads := livespeed.New()

	ranges := [][2]float64{
		{stops[0], stops[7]},          // full route ending at stop (arrive=true)
		{stops[1], stops[5]},          // stop-to-stop with dwells in between and at end
		{stops[2] + 13, stops[4]},     // mid-segment to exact stop (q == to with dwell)
		{stops[2] + 13, stops[4] + 7}, // mid-segment to mid-segment
		{stops[3], stops[3]},          // zero distance (from == to)
		{stops[5], stops[2]},          // inverted (from > to)
		{-10, stops[2]},               // before first stop
		{stops[6], length + 50},       // past last stop
	}

	for _, geomCase := range []struct {
		name      string
		stopAlong []float64
		fromShape bool
	}{
		{"from_shape", stops, true},
		{"from_shape_dup_stops", stopsWithDup, true},
		{"not_from_shape", stops, false},
	} {
		g := &geo.Geometry{Line: line, StopAlong: geomCase.stopAlong, FromShape: geomCase.fromShape}
		for _, tabCase := range []struct {
			name string
			tab  *segspeed.Table
		}{
			{"no_tab", nil},
			{"with_tab", tab},
		} {
			for _, roadsCase := range []struct {
				name  string
				roads *livespeed.Grid
			}{
				{"nil_roads", nil},
				{"empty_roads", emptyRoads},
				{"partial_roads", partialRoads},
			} {
				for _, tripCase := range []struct {
					name string
					trip *gtfs.Trip
				}{
					{"with_trip", trip},
					{"nil_trip", nil},
				} {
					for _, r := range ranges {
						got := boardTravel(f, g, shape, tabCase.tab, roadsCase.roads, now, slot, tripCase.trip, r[0], r[1])
						want := referenceBoardTravel(f, g, shape, tabCase.tab, roadsCase.roads, now, slot, tripCase.trip, r[0], r[1])
						if math.Abs(got-want) > 1e-12 {
							t.Fatalf("%s/%s/%s/%s [%.2f, %.2f]: got %.17g, want %.17g (diff %.3e)",
								geomCase.name, tabCase.name, roadsCase.name, tripCase.name, r[0], r[1], got, want, got-want)
						}
					}
				}
			}
		}
	}
}

func TestStopRowsNewestIndexTieBreakingAndLineSwitches(t *testing.T) {
	a := newApp(t, monday1020)
	poll(a, monday1020)
	// Vehicle 44548 has its fix on "L" at monday1020 - 10s.
	fixAt := monday1020.Add(-10 * time.Second)
	w := a.world()

	// Equal timestamp on a lexicographically larger line ("Z" > "L"): "L" must still win.
	a.mu.Lock()
	a.setLineLocked("Z", &lineData{updated: monday1020, feed: w.feed, results: []match.Result{{VehicleID: "44548", Line: "Z", Trip: -1, Time: fixAt}}})
	a.mu.Unlock()
	if sr, _ := stopBody(t, a, "S3"); len(liveRows(sr)) != 1 || liveRows(sr)[0].Vehicle != "44548" {
		t.Fatalf("equal timestamp with Z > L: expected L to win, got %s", asJSON(sr))
	}

	// Equal timestamp on a lexicographically smaller line ("A" < "L"): "A" must win.
	a.mu.Lock()
	a.setLineLocked("A", &lineData{updated: monday1020, feed: w.feed, results: []match.Result{{VehicleID: "44548", Line: "A", Trip: -1, Time: fixAt}}})
	a.mu.Unlock()
	if sr, _ := stopBody(t, a, "S3"); len(liveRows(sr)) != 0 {
		t.Fatalf("equal timestamp with A < L: expected A to win, got %s", asJSON(sr))
	}

	// Updating "A" to no longer report 44548 restores "L" as the winner (over "Z" via tie-break).
	a.mu.Lock()
	a.setLineLocked("A", &lineData{updated: monday1020, feed: w.feed, results: nil})
	a.mu.Unlock()
	if sr, _ := stopBody(t, a, "S3"); len(liveRows(sr)) != 1 || liveRows(sr)[0].Vehicle != "44548" {
		t.Fatalf("after A drops 44548: expected L to win again, got %s", asJSON(sr))
	}

	// A newer fix on "Z" beats "L".
	a.mu.Lock()
	a.setLineLocked("Z", &lineData{updated: monday1020, feed: w.feed, results: []match.Result{{VehicleID: "44548", Line: "Z", Trip: -1, Time: monday1020}}})
	a.mu.Unlock()
	if sr, _ := stopBody(t, a, "S3"); len(liveRows(sr)) != 0 {
		t.Fatalf("newer fix on Z: expected Z to win, got %s", asJSON(sr))
	}
}

func TestStopRowsForgetRestoresPriorLineAndCleansIndex(t *testing.T) {
	now := monday1020
	a := newApp(t, now)
	poll(a, now)
	w := a.world()

	// 44548 switches to "A1" with a newer fix, and "A1" also has a unique bus "onlyA1".
	a.mu.Lock()
	a.setLineLocked("A1", &lineData{
		updated: now.Add(-2 * time.Hour), // older than 1h so forget() drops it
		feed:    w.feed,
		results: []match.Result{
			{VehicleID: "44548", Line: "A1", Trip: -1, Time: now},
			{VehicleID: "onlyA1", Line: "A1", Trip: -1, Time: now},
		},
	})
	a.mu.Unlock()
	if sr, _ := stopBody(t, a, "S3"); len(liveRows(sr)) != 0 {
		t.Fatalf("before forget: expected A1 to hide L, got %s", asJSON(sr))
	}

	// forget() drops A1 (updated > 1h ago), keeps L (updated now).
	a.forget()
	if sr, _ := stopBody(t, a, "S3"); len(liveRows(sr)) != 1 || liveRows(sr)[0].Vehicle != "44548" {
		t.Fatalf("after forget: expected L to be restored, got %s", asJSON(sr))
	}

	a.mu.RLock()
	_, hasOnlyA1Newest := a.newest["onlyA1"]
	_, hasOnlyA1Lines := a.vehicleLines["onlyA1"]
	_, hasA1For44548 := a.vehicleLines["44548"]["A1"]
	a.mu.RUnlock()
	if hasOnlyA1Newest || hasOnlyA1Lines || hasA1For44548 {
		t.Fatalf("stale entries left in index after forget: newest=%v vehicleLines=%v hasA1=%v",
			hasOnlyA1Newest, hasOnlyA1Lines, hasA1For44548)
	}
}

func TestStopRowsFeedSwapRebuildsIndexAndFallsBackForOldSnapshot(t *testing.T) {
	a := newApp(t, monday1020)
	poll(a, monday1020)
	w1 := a.world()

	// Add a newer fix for 44548 on A1 on feed 1.
	a.mu.Lock()
	a.setLineLocked("A1", &lineData{updated: monday1020, feed: w1.feed, results: []match.Result{{VehicleID: "44548", Line: "A1", Trip: -1, Time: monday1020}}})
	a.mu.Unlock()

	// Swap to a new feed f2 and publish a different line on f2, rebuilding the index for f2.
	f2 := gtfstest.StraightLine{Stops: 5, Trips: 6, First: 10 * 3600, Headway: 10, Leg: 5}.Feed(t)
	a.SetFeed(f2, nil)
	w2 := a.world()
	a.mu.Lock()
	a.setLineLocked("B2", &lineData{updated: monday1020, feed: w2.feed, results: []match.Result{{VehicleID: "999", Line: "B2", Trip: -1, Time: monday1020}}})
	a.mu.Unlock()

	a.mu.RLock()
	gotFeed := a.newestFeed
	gotWinner := a.newest["999"].line
	_, hasOldVeh := a.newest["44548"]
	a.mu.RUnlock()
	if gotFeed != w2.feed || gotWinner != "B2" || hasOldVeh {
		t.Fatalf("after feed swap: newestFeed match=%v winner=%q hasOldVeh=%v", gotFeed == w2.feed, gotWinner, hasOldVeh)
	}

	// Querying stopRows with the old world w1 (whose feed != a.newestFeed) must still filter 44548 via fallback.
	rows := a.stopRows(w1, w1.feed.StopIndex("S3"), []string{"L"}, monday1020, boardHorizon, nil)
	for _, r := range rows {
		if r.Source == "live" && r.Vehicle == "44548" {
			t.Fatalf("old feed snapshot fallback failed to filter switched vehicle: %s", asJSON(rows))
		}
	}

	// A straggler publish on w1.feed must not flip a.newestFeed away from w2.feed.
	a.mu.Lock()
	a.setLineLocked("C3", &lineData{updated: monday1020, feed: w1.feed, results: []match.Result{{VehicleID: "888", Line: "C3", Trip: -1, Time: monday1020}}})
	a.mu.Unlock()
	a.mu.RLock()
	stillF2 := a.newestFeed == w2.feed
	still999 := a.newest["999"].line == "B2"
	a.mu.RUnlock()
	if !stillF2 || !still999 {
		t.Fatalf("straggler publish corrupted newestFeed: stillF2=%v still999=%v", stillF2, still999)
	}

	// Now publish L on f2 and confirm 44548 appears live on f2.
	poll(a, monday1020)
	if sr, _ := stopBody(t, a, "S3"); len(liveRows(sr)) != 1 || liveRows(sr)[0].Vehicle != "44548" {
		t.Fatalf("after polling L on f2: got %s", asJSON(sr))
	}
}

// BenchmarkStopRowsLargeFleet simulates a 150-line, 1,500-bus city fleet queried for a 1-line stop.
func BenchmarkStopRowsLargeFleet(b *testing.B) {
	f := gtfstest.StraightLine{Stops: 5, Trips: 6, First: 10 * 3600, Headway: 10, Leg: 5}.Feed(b)
	now := monday1020
	a := &App{
		log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		now:    func() time.Time { return now },
		lines:  map[string]*lineData{},
		motion: newMotion(nil),
	}
	w := &world{feed: f, matcher: match.New(f, nil, match.Hungarian), stopLines: stopLines(f)}
	a.w = w

	const (
		numLines    = 150
		busesPerLin = 10
	)
	fixTime := now.Add(-10 * time.Second)
	trip := f.Trip(0)
	g := w.matcher.Geometry(trip)
	mid := (g.StopAlong[2] + g.StopAlong[3]) / 2

	a.mu.Lock()
	for li := 0; li < numLines; li++ {
		lineID := "L"
		if li > 0 {
			lineID = fmt.Sprintf("L%03d", li)
		}
		results := make([]match.Result, busesPerLin)
		board := make([]boardPos, busesPerLin)
		for bi := 0; bi < busesPerLin; bi++ {
			vid := fmt.Sprintf("v-%03d-%02d", li, bi)
			if li == 0 {
				results[bi] = match.Result{
					VehicleID: vid,
					Line:      lineID,
					Trip:      0,
					Day:       gtfs.Midnight(now),
					Time:      fixTime,
				}
				board[bi] = boardPos{
					g:       g,
					trip:    0,
					along:   mid,
					next:    3,
					waiting: false,
					ok:      true,
				}
			} else {
				results[bi] = match.Result{
					VehicleID: vid,
					Line:      lineID,
					Trip:      -1,
					Time:      fixTime,
				}
			}
		}
		a.setLineLocked(lineID, &lineData{updated: now, feed: f, results: results, board: board})
	}
	a.mu.Unlock()

	stop := f.StopIndex("S3")
	reqLines := []string{"L"}
	if rows := a.stopRows(w, stop, reqLines, now, boardHorizon, nil); len(rows) == 0 {
		b.Fatal("expected rows from stopRows")
	}

	b.ResetTimer()
	for b.Loop() {
		_ = a.stopRows(w, stop, reqLines, now, boardHorizon, nil)
	}
}
