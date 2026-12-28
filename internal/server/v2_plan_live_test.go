package server

import (
	"testing"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/gtfs"
	"github.com/angelospk/athens-transit-rt/internal/gtfs/gtfstest"
	"github.com/angelospk/athens-transit-rt/internal/plan"
)

func TestPlanLiveAthensReplay(t *testing.T) {
	// MOTIS and /v2/stops/oasa:60002, Athens, 2026-12-28. Two daily
	// departures can share the same underlying timetable trip.
	const dep int64 = 1798493580
	day := time.Date(2026, 12, 28, 0, 0, 0, 0, gtfs.Athens)
	id := "1422_day_1_1215_2330"
	stop := "oasa:60002"
	scheduled := dep + 12
	row := StopArrival{Line: "Α3", Headsign: "ΑΚΑΔΗΜΙΑ - ΓΛΥΦΑΔΑ (ΜΕΣΩ Λ. ΒΟΥΛΙΑΓΜΕΝΗΣ)", Source: "live", TripID: &id, day: day, Scheduled: &scheduled, scheduledDep: scheduled, liveDep: dep + 192}
	ride := plan.Leg{Kind: plan.KindRide, From: plan.Place{Stop: &stop}, Run: "oasa:run:" + id + "@2330:2026-12-28", Line: "oasa:Α3", Headsign: row.Headsign, DepartAt: dep, ArriveAt: dep + 2100}
	if at, ok := planLiveTime(ride, []StopArrival{row}); !ok || at != dep+192 {
		t.Fatal(at, ok)
	}
	for _, change := range []func(*StopArrival){
		func(r *StopArrival) { r.day = day.AddDate(0, 0, 1) },
		func(r *StopArrival) { r.Line = "230" },
		func(r *StopArrival) { r.Headsign = "opposite" },
		func(r *StopArrival) { r.Source = "schedule" },
		func(r *StopArrival) { r.TripID = ptr("other") },
		func(r *StopArrival) { r.scheduledDep = dep + 600 },
	} {
		other := row
		change(&other)
		if _, ok := planLiveTime(ride, []StopArrival{other}); ok {
			t.Errorf("accepted %+v", other)
		}
	}
	if _, ok := planLiveTime(ride, []StopArrival{row, row}); ok {
		t.Fatal("ambiguous vehicles")
	}
}

func TestPlanLiveHTTP(t *testing.T) {
	now := monday1020.Add(-6 * time.Minute)
	a := planAt(t, &now)
	path := "/v2/plan?from=37.98,23.73&to=37.98,23.74"
	var p v2Plan
	code, age := v2get(t, a, path, &p)
	rows := a.stopRows(a.world(), a.world().feed.StopIndex("S3"), []string{"L"}, now, v2Horizon, nil)
	if code != 200 || age != 15 || len(p.Itineraries) < 2 || p.Itineraries[0].Legs[1].Source != "live" || p.Itineraries[0].DepartAt != rows[0].At || p.Itineraries[1].Legs[1].Source != "timetable" {
		t.Fatalf("age %d board %s plan %s", age, asJSON(rows), asJSON(p.Itineraries))
	}
	for _, url := range []string{path + "&last=true", path} {
		if url == path {
			now = now.Add(staleFix + time.Second)
		}
		var q v2Plan
		_, age = v2get(t, a, url, &q)
		if age != 60 || len(q.Itineraries) == 0 || q.Itineraries[0].Legs[1].Source != "timetable" {
			t.Fatal(url, age)
		}
	}
}

func TestPlanLiveTransfer(t *testing.T) {
	it := plan.Itinerary{Legs: []plan.Leg{
		{Kind: plan.KindWalk, DepartAt: 100, ArriveAt: 150},
		{Kind: plan.KindRide, DepartAt: 150, ArriveAt: 250},
		{Kind: plan.KindWalk, DepartAt: 250, ArriveAt: 280},
		{Kind: plan.KindRide, DepartAt: 400, ArriveAt: 500},
		{Kind: plan.KindWalk, DepartAt: 500, ArriveAt: 530},
	}}
	for _, tc := range []struct {
		name          string
		first, second int64
		want          bool
	}{
		{"early first bus", 149, 400, false},
		{"missed connection", 300, 400, false},
		{"large delay", 1200, 400, false},
		{"early second bus", 150, 339, false},
		{"both late", 450, 700, true},
		{"buffer preserved", 210, 400, true},
		{"on time", 150, 400, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, changed := liveOptions([]plan.Itinerary{it}, 100, func(l plan.Leg) (int64, bool) {
				if l.DepartAt == 150 {
					return tc.first, true
				}
				return tc.second, true
			})
			if !changed || (len(got) == 1) != tc.want {
				t.Fatal(got)
			}
			if tc.want && (got[0].DepartAt != tc.first-50 || got[0].ArriveAt != tc.second+130 || got[0].DurationS != tc.second-tc.first+180) {
				t.Fatal(got)
			}
		})
	}
	it.Legs[2].ArriveAt = 400
	got, _ := liveOptions([]plan.Itinerary{it}, 100, func(l plan.Leg) (int64, bool) { return l.DepartAt, true })
	if len(got) != 1 || !got[0].Legs[1].Live {
		t.Fatal("change time already inside walk")
	}
}

func TestPlanLiveBoardingDwell(t *testing.T) {
	now := monday1020.Add(-6 * time.Minute)
	a := planAt(t, &now, func(a *App) {
		a.SetFeed(gtfstest.StraightLine{Stops: 5, Trips: 6, First: 10 * 3600, Headway: 10, Leg: 5, Dwell: 60}.Feed(t), nil)
		poll(a, now)
	})
	rows := a.stopRows(a.world(), a.world().feed.StopIndex("S3"), []string{"L"}, now, v2Horizon, nil)
	var p v2Plan
	v2get(t, a, "/v2/plan?from=37.98,23.73&to=37.98,23.74", &p)
	if len(rows) == 0 || rows[0].Source != "live" || len(p.Itineraries) == 0 {
		t.Fatal("missing board or plan")
	}
	ride := p.Itineraries[0].Legs[1]
	if ride.Source != "live" || ride.DepartAt != rows[0].At+60 {
		t.Fatalf("departure %d (%s), boarding arrival %d", ride.DepartAt, ride.Source, rows[0].At)
	}
}

func TestPlanLiveWaitingAtOrigin(t *testing.T) {
	now := monday1020.Add(5 * time.Minute)
	a := planAt(t, &now, func(a *App) {
		a.SetFeed(gtfstest.StraightLine{Stops: 5, Trips: 6, First: 10 * 3600, Headway: 10, Leg: 5, Dwell: 60}.Feed(t), nil)
		pollOne(a, now, "w", 23.7001, now.Add(-10*time.Second))
	})
	var p v2Plan
	v2get(t, a, "/v2/plan?from="+atS0+"&to="+atS3, &p)
	ride := p.Itineraries[0].Legs[1]
	if ride.Source != "live" || ride.DepartAt != now.Add(6*time.Minute).Unix() {
		t.Fatalf("expected 10:31, got %s (%s)", time.Unix(ride.DepartAt, 0), ride.Source)
	}
}

func TestLiveOptionsAfterDelay(t *testing.T) {
	var its []plan.Itinerary
	for _, pair := range [][2]int64{{200, 350}, {100, 300}, {120, 280}} {
		dep, arr := pair[0], pair[1]
		its = append(its, plan.Itinerary{DepartAt: dep, ArriveAt: arr, Legs: []plan.Leg{
			{Kind: plan.KindWalk, DepartAt: dep, ArriveAt: dep},
			{Kind: plan.KindRide, DepartAt: dep, ArriveAt: arr},
			{Kind: plan.KindWalk, DepartAt: arr, ArriveAt: arr},
		}})
	}
	got, _ := liveOptions(its, 0, func(l plan.Leg) (int64, bool) { return 160, l.DepartAt == 100 })
	if len(got) != 2 || got[0].DepartAt != 200 || got[1].DepartAt != 120 || its[1].Legs[1].DepartAt != 100 {
		t.Fatal(got)
	}
}
