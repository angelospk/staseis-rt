package plan

import (
	"slices"
	"sync"
	"testing"
)

// TestShapeCacheAndFillShapesEquivalence verifies that Leg.Shape coordinates are identical across
// cold and warm Timetable.Plan calls and across the SkipShapes + RankAndGroup + FillShapes path
// for snapped routes, looped routes, unsnappable fallback routes, and no-shape routes.
func TestShapeCacheAndFillShapesEquivalence(t *testing.T) {
	makeInput := func() *Input {
		b := newBuilder()

		// Shape 0: looped route (out east along y=0 to x=4000, back west along y=20).
		var loopPts [][2]float64
		for x := 0.0; x <= 4000; x += 250 {
			p := ll(x, 0)
			loopPts = append(loopPts, [2]float64{p.Lat, p.Lon})
		}
		for x := 4000.0; x >= 0; x -= 250 {
			p := ll(x, 20)
			loopPts = append(loopPts, [2]float64{p.Lat, p.Lon})
		}
		b.in.Shapes = append(b.in.Shapes, loopPts)

		// Shape 1: straight snapped route along y=5000.
		var straightPts [][2]float64
		for x := 0.0; x <= 4000; x += 200 {
			p := ll(x, 5000)
			straightPts = append(straightPts, [2]float64{p.Lat, p.Lon})
		}
		b.in.Shapes = append(b.in.Shapes, straightPts)

		// Shape 2: far away from its stops (> geo.StopSnapM = 150 m) so SnapStops returns nil.
		var badPts [][2]float64
		for x := 0.0; x <= 4000; x += 500 {
			p := ll(x, 12000)
			badPts = append(badPts, [2]float64{p.Lat, p.Lon})
		}
		b.in.Shapes = append(b.in.Shapes, badPts)

		// Looped route using shape 0.
		loopStops := []int32{
			b.stop("L0", 0, 0), b.stop("L1", 1000, 0), b.stop("L2", 3000, 0),
			b.stop("L3", 4000, 10), b.stop("L4", 3000, 20), b.stop("L5", 1000, 20), b.stop("L6", 0, 20),
		}
		b.tripShape("LOOP", "loop1", 0, loopStops,
			hm(10, 0), hm(10, 5), hm(10, 15), hm(10, 20), hm(10, 25), hm(10, 35), hm(10, 40))

		// Snapped straight route using shape 1.
		strStops := []int32{b.stop("S0", 0, 5000), b.stop("S1", 2000, 5000), b.stop("S2", 4000, 5000)}
		b.tripShape("STR", "str1", 1, strStops, hm(10, 0), hm(10, 8), hm(10, 16))

		// Unsnappable route using shape 2 (stops at y=10000, shape at y=12000 -> 2000 m off).
		badStops := []int32{b.stop("U0", 0, 10000), b.stop("U1", 2000, 10000), b.stop("U2", 4000, 10000)}
		b.tripShape("UNSNAP", "unsnap1", 2, badStops, hm(10, 0), hm(10, 10), hm(10, 20))

		// No-shape route (shape = -1).
		nsStops := []int32{b.stop("N0", 0, 15000), b.stop("N1", 2000, 15000), b.stop("N2", 4000, 15000)}
		b.trip("NOSHAPE", "ns1", nsStops, hm(10, 0), hm(10, 10), hm(10, 20))

		return &b.in
	}

	queries := []struct {
		name string
		q    Query
	}{
		{"loop_inbound", Query{From: ll(3000, 60), To: ll(-300, 20), After: at(hm(10, 0)), N: MaxPool}},
		{"loop_outbound", Query{From: ll(1000, -60), To: ll(3000, -300), After: at(hm(10, 0)), N: MaxPool}},
		{"snapped_straight", Query{From: ll(0, 5000), To: ll(4000, 5000), After: at(hm(9, 30)), N: MaxPool}},
		{"unsnappable_fallback", Query{From: ll(0, 10000), To: ll(4000, 10000), After: at(hm(9, 30)), N: MaxPool}},
		{"no_shape_fallback", Query{From: ll(0, 15000), To: ll(4000, 15000), After: at(hm(9, 30)), N: MaxPool}},
	}

	assertEqualShapes := func(t *testing.T, label string, want, got []Itinerary) {
		t.Helper()
		if len(want) != len(got) {
			t.Fatalf("%s: got %d itineraries, want %d", label, len(got), len(want))
		}
		for i := range want {
			checkShape(t, got[i])
			if len(want[i].Legs) != len(got[i].Legs) {
				t.Fatalf("%s[%d]: got %d legs, want %d", label, i, len(got[i].Legs), len(want[i].Legs))
			}
			for j := range want[i].Legs {
				if !slices.Equal(want[i].Legs[j].Shape, got[i].Legs[j].Shape) {
					t.Errorf("%s[%d].Legs[%d] (%s %s) shape mismatch:\n got  %v\n want %v",
						label, i, j, got[i].Legs[j].Kind, got[i].Legs[j].Line,
						got[i].Legs[j].Shape, want[i].Legs[j].Shape)
				}
			}
		}
	}

	ttDirect := Build(makeInput())
	ttDeferred := Build(makeInput())

	for _, tc := range queries {
		t.Run(tc.name, func(t *testing.T) {
			// Cold direct Plan -> RankAndGroup.
			cold := RankAndGroup(ttDirect.Plan(tc.q).Itineraries, 3)
			if len(cold) == 0 {
				t.Fatal("expected at least 1 itinerary")
			}

			// Warm direct Plan -> RankAndGroup.
			warm := RankAndGroup(ttDirect.Plan(tc.q).Itineraries, 3)
			assertEqualShapes(t, "warm_direct", cold, warm)

			// Cold deferred path: SkipShapes -> RankAndGroup -> FillShapes.
			qSkip := tc.q
			qSkip.SkipShapes = true
			skipped := ttDeferred.Plan(qSkip).Itineraries
			for i, it := range skipped {
				for j, leg := range it.Legs {
					if leg.Shape != nil {
						t.Fatalf("SkipShapes[%d].Legs[%d].Shape = %v, want nil", i, j, leg.Shape)
					}
				}
			}
			deferredCold := RankAndGroup(skipped, 3)
			ttDeferred.FillShapes(deferredCold)
			assertEqualShapes(t, "cold_deferred", cold, deferredCold)

			// Warm deferred path.
			deferredWarm := RankAndGroup(ttDeferred.Plan(qSkip).Itineraries, 3)
			ttDeferred.FillShapes(deferredWarm)
			assertEqualShapes(t, "warm_deferred", cold, deferredWarm)
		})
	}
}

// TestShapeCacheAndDeferredSlicingRegression verifies that:
// 1. Build does not eagerly allocate or populate shape/snap caches.
// 2. Repeated Plan calls snap each (shape, route) at most once, including unsnappable routes.
// 3. SkipShapes + RankAndGroup + FillShapes never snaps routes discarded by RankAndGroup.
func TestShapeCacheAndDeferredSlicingRegression(t *testing.T) {
	b := newBuilder()

	// Build 6 distinct routes from x=0 to x=5000 with staggered departures/durations so all 6 are
	// non-dominated in Plan, but RankAndGroup(..., 2) keeps only the 2 best.
	for r := range 6 {
		y := float64(r) * 30.0
		stops := []int32{
			b.stop("R"+itoa(r)+"_0", 0, y),
			b.stop("R"+itoa(r)+"_1", 2500, y),
			b.stop("R"+itoa(r)+"_2", 5000, y),
		}
		var pts [][2]float64
		for x := 0.0; x <= 5000; x += 250 {
			p := ll(x, y)
			pts = append(pts, [2]float64{p.Lat, p.Lon})
		}
		shapeIdx := int32(len(b.in.Shapes))
		b.in.Shapes = append(b.in.Shapes, pts)

		// Later routes depart later and finish slightly faster so none dominates another,
		// while earlier departures win RankAndGroup's wait+duration score.
		dep := hm(10, r*10)
		dur := int32(1800 - r*60)
		b.tripShape("L"+itoa(r), "run"+itoa(r), shapeIdx, stops, dep, dep+dur/2, dep+dur)
	}

	// Add an unsnappable route in a separate area (shape 2 km off from stops).
	uStops := []int32{b.stop("U0", 0, 15000), b.stop("U1", 3000, 15000)}
	var uPts [][2]float64
	for x := 0.0; x <= 3000; x += 500 {
		p := ll(x, 17000)
		uPts = append(uPts, [2]float64{p.Lat, p.Lon})
	}
	uShape := int32(len(b.in.Shapes))
	b.in.Shapes = append(b.in.Shapes, uPts)
	b.tripShape("UNSNAP", "urun", uShape, uStops, hm(10, 0), hm(10, 15))

	tt := Build(&b.in)

	// 1. Build must not eagerly populate caches.
	if tt.shapeLines != nil || tt.snapAlong != nil {
		t.Fatalf("Build populated caches eagerly: shapeLines=%v snapAlong=%v", tt.shapeLines, tt.snapAlong)
	}

	var mu sync.Mutex
	snaps := map[snapKey]int{}
	tt.snapHook = func(shape, route int32) {
		mu.Lock()
		snaps[snapKey{shape: shape, route: route}]++
		mu.Unlock()
	}

	// 2. SkipShapes -> RankAndGroup(2) -> FillShapes must snap 0 during Plan and only the 2 kept routes.
	qSkip := Query{From: ll(0, 0), To: ll(5000, 0), After: at(hm(9, 50)), N: MaxPool, SkipShapes: true}
	pool := tt.Plan(qSkip).Itineraries
	if len(pool) != 6 {
		t.Fatalf("expected 6 candidates in pool, got %d", len(pool))
	}
	if len(snaps) != 0 {
		t.Fatalf("SkipShapes=true snapped %d routes during Plan, want 0", len(snaps))
	}

	kept := RankAndGroup(pool, 2)
	if len(kept) != 2 {
		t.Fatalf("expected 2 ranked itineraries, got %d", len(kept))
	}
	tt.FillShapes(kept)
	for _, it := range kept {
		checkShape(t, it)
	}
	if len(snaps) != 2 {
		t.Fatalf("FillShapes snapped %d (shape, route) pairs, want exactly 2 (discarded routes must not be snapped)", len(snaps))
	}
	for k, n := range snaps {
		if n != 1 {
			t.Errorf("snapKey %+v snapped %d times, want 1", k, n)
		}
	}

	// Running the same deferred query again must perform 0 additional snaps.
	kept2 := RankAndGroup(tt.Plan(qSkip).Itineraries, 2)
	tt.FillShapes(kept2)
	for k, n := range snaps {
		if n != 1 {
			t.Errorf("after repeat query, snapKey %+v snapped %d times, want 1", k, n)
		}
	}

	// 3. Repeated direct Plan on an unsnappable route must negatively cache nil and snap only once.
	qUnsnap := Query{From: ll(0, 15000), To: ll(3000, 15000), After: at(hm(9, 50)), N: 1}
	for range 3 {
		res := tt.Plan(qUnsnap)
		if len(res.Itineraries) != 1 {
			t.Fatalf("unsnappable query returned %d itineraries, want 1", len(res.Itineraries))
		}
		checkShape(t, res.Itineraries[0])
	}
	uCount := 0
	for k, n := range snaps {
		if k.shape == uShape {
			uCount += n
		}
	}
	if uCount != 1 {
		t.Errorf("unsnappable route snapped %d times across 3 calls, want 1 (negative cache miss)", uCount)
	}
}

// TestShapeCacheConcurrency exercises parallel Timetable.Plan and Timetable.FillShapes calls
// against a shared Timetable under -race.
func TestShapeCacheConcurrency(t *testing.T) {
	in, from, to, after := buildAthensScaleInput()
	ttRef := Build(in)
	want := RankAndGroup(ttRef.Plan(Query{From: from, To: to, After: after, N: MaxPool}).Itineraries, 3)

	tt := Build(in)
	const workers = 16
	const iters = 8
	var wg sync.WaitGroup
	errs := make(chan string, workers*iters)

	for w := range workers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range iters {
				var got []Itinerary
				if (id+i)%2 == 0 {
					its := tt.Plan(Query{From: from, To: to, After: after, N: MaxPool, SkipShapes: true}).Itineraries
					got = RankAndGroup(its, 3)
					tt.FillShapes(got)
				} else {
					its := tt.Plan(Query{From: from, To: to, After: after, N: MaxPool}).Itineraries
					got = RankAndGroup(its, 3)
				}
				if len(got) != len(want) {
					errs <- "itinerary count mismatch"
					return
				}
				for k := range want {
					for j := range want[k].Legs {
						if !slices.Equal(got[k].Legs[j].Shape, want[k].Legs[j].Shape) {
							errs <- "leg shape mismatch under concurrency"
							return
						}
					}
				}
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for msg := range errs {
		t.Fatal(msg)
	}
}
