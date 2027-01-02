package plan

import (
	"math"
	"testing"
)

// buildAthensScaleInput constructs a synthetic Athens-scale timetable (~8,000 stops, ~500 routes,
// ~42 stops per route, ~400 shape vertices per route) where a query from origin to dest yields a
// full MaxPool (20) candidate set that RankAndGroup trims to 3.
func buildAthensScaleInput() (*Input, LatLon, LatLon, int64) {
	b := newBuilder()

	const (
		stopsPerRoute = 42
		shapeVerts    = 400
		corridorLines = 20
		bgRoutes      = 480
	)

	// Shared start/end area so 20 distinct routes all connect from -> to with staggered departures
	// and travel times (so all 20 are Pareto-optimal in the 3h window).
	for r := range corridorLines {
		// Offset each corridor slightly in y so stops are within AccessM (1000 m) of from/to
		// and each route has its own stop sequence and shape.
		yOff := float64(r-corridorLines/2) * 35.0
		var stops []int32
		for s := range stopsPerRoute {
			x := float64(s) * 250.0
			y := yOff + 25.0*math.Sin(float64(s)*0.3)
			stops = append(stops, b.stop("C"+itoa(r)+"_"+itoa(s), x, y))
		}
		totalX := float64(stopsPerRoute-1) * 250.0
		pts := make([][2]float64, shapeVerts)
		for v := range shapeVerts {
			frac := float64(v) / float64(shapeVerts-1)
			x := frac * totalX
			y := yOff + 25.0*math.Sin(frac*float64(stopsPerRoute-1)*0.3)
			p := ll(x, y)
			pts[v] = [2]float64{p.Lat, p.Lon}
		}
		shapeIdx := int32(len(b.in.Shapes))
		b.in.Shapes = append(b.in.Shapes, pts)

		// 12 trips per corridor route across the day; stagger departure by 3 min per route and
		// vary duration slightly so all 20 routes produce non-dominated options in the 3h window.
		for k := range 12 {
			dep0 := hm(8, 0) + int32(k*3600) + int32(r*180)
			// Slightly faster for later departures in the first batch so none dominates another.
			dur := int32(1800 - r*30)
			times := make([]int32, stopsPerRoute)
			for s := range stopsPerRoute {
				times[s] = dep0 + dur*int32(s)/int32(stopsPerRoute-1)
			}
			b.tripShape("CL"+itoa(r), "cr"+itoa(r)+"_"+itoa(k), shapeIdx, stops, times...)
		}
	}

	// Background routes across the basin to match Athens stop/route/event scale.
	const bgStopsPerRoute = 16
	for r := range bgRoutes {
		baseX := float64((r%24)*800) - 8000.0
		baseY := float64((r/24)*800) + 3000.0
		stops := make([]int32, bgStopsPerRoute)
		for s := range bgStopsPerRoute {
			stops[s] = b.stop("B"+itoa(r)+"_"+itoa(s), baseX+float64(s)*300, baseY)
		}
		for k := range 8 {
			dep0 := hm(6, 0) + int32(k*3600) + int32((r%20)*60)
			times := make([]int32, bgStopsPerRoute)
			for s := range bgStopsPerRoute {
				times[s] = dep0 + int32(s*90)
			}
			b.trip("BG"+itoa(r), "br"+itoa(r)+"_"+itoa(k), stops, times...)
		}
	}

	from := ll(0, 0)
	to := ll(float64(stopsPerRoute-1)*250.0, 0)
	after := at(hm(7, 55))
	return &b.in, from, to, after
}

func BenchmarkBuildAthensScale(b *testing.B) {
	in, _, _, _ := buildAthensScaleInput()
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		tt := Build(in)
		if tt.Stats().Routes == 0 {
			b.Fatal("empty timetable")
		}
	}
}

func BenchmarkPlanAthensScale(b *testing.B) {
	in, from, to, after := buildAthensScaleInput()
	tt := Build(in)

	// Sanity check that we get a full MaxPool candidate set.
	check := tt.Plan(Query{From: from, To: to, After: after, N: MaxPool})
	if len(check.Itineraries) < MaxPool {
		b.Fatalf("expected %d candidates, got %d", MaxPool, len(check.Itineraries))
	}

	b.Run("PlanPool20_Rank3", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			its := tt.Plan(Query{From: from, To: to, After: after, N: MaxPool}).Itineraries
			its = RankAndGroup(its, 3)
			if len(its) != 3 {
				b.Fatalf("got %d ranked itineraries, want 3", len(its))
			}
		}
	})

	b.Run("SkipShapesPool20_Rank3_FillShapes", func(b *testing.B) {
		ttDeferred := Build(in)
		// Warm up once so we measure steady-state warm requests.
		warm := RankAndGroup(ttDeferred.Plan(Query{From: from, To: to, After: after, N: MaxPool, SkipShapes: true}).Itineraries, 3)
		ttDeferred.FillShapes(warm)
		if len(warm) != 3 {
			b.Fatalf("got %d ranked itineraries, want 3", len(warm))
		}
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			its := ttDeferred.Plan(Query{From: from, To: to, After: after, N: MaxPool, SkipShapes: true}).Itineraries
			its = RankAndGroup(its, 3)
			ttDeferred.FillShapes(its)
			if len(its) != 3 {
				b.Fatalf("got %d ranked itineraries, want 3", len(its))
			}
		}
	})
}
