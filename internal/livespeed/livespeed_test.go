package livespeed

import (
	"fmt"
	"math"
	"sync"
	"testing"

	"github.com/angelospk/athens-transit-rt/internal/geo"
	"github.com/angelospk/athens-transit-rt/internal/segspeed"
)

// A straight 2 km road eastwards.
var east = geo.NewPolyline([][2]float64{{0, 0}, {2000, 0}})

// pass drives vehicle id over [s0, s1] of line at speed v (m/s), ending at time end.
func pass(g *Grid, id string, line *geo.Polyline, s0, s1, v float64, end int64) {
	g.Pass(id, line, s0, s1, end-int64((s1-s0)/v), end)
}

func near(t *testing.T, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 0.05 {
		t.Fatalf("got %.2f want %.2f", got, want)
	}
}

func TestTwoBusesGiveTheRoadSpeed(t *testing.T) {
	g := New()
	pass(g, "a", east, 0, 1000, 5, 1000)
	if _, ok := g.Speed([2]float64{500, 0}, 0, 1000); ok {
		t.Fatal("one bus is not traffic yet")
	}
	pass(g, "b", east, 0, 1000, 10, 1100)
	v, ok := g.Speed([2]float64{500, 0}, 0, 1100)
	if !ok {
		t.Fatal("no speed from two buses")
	}
	near(t, v, 2*100/(100.0/5+100.0/10)) // time-weighted over the cell: 6.67 m/s
	if _, ok := g.Speed([2]float64{500, 0}, math.Pi, 1100); ok {
		t.Fatal("the other side of the road has its own speed")
	}
	if _, ok := g.Speed([2]float64{1500, 0}, 0, 1100); ok {
		t.Fatal("a cell nobody crossed")
	}
}

func TestOtherLinesCountOnASharedRoad(t *testing.T) {
	g := New()
	other := geo.NewPolyline([][2]float64{{-3000, 0}, {0, 0}, {2000, 0}}) // another line joins the road
	pass(g, "line1", east, 0, 1000, 8, 1000)
	pass(g, "line2", other, 3000, 4000, 8, 1000)
	v, ok := g.Speed([2]float64{700, 0}, 0, 1000)
	if !ok {
		t.Fatal("two lines on one road are two buses")
	}
	near(t, v, 8)
}

func TestOldPassesAreForgotten(t *testing.T) {
	g := New()
	pass(g, "a", east, 0, 1000, 5, 1000)
	pass(g, "b", east, 0, 1000, 5, 1000)
	if _, ok := g.Speed([2]float64{500, 0}, 0, 1000+int64(Window.Seconds())+1); ok {
		t.Fatal("traffic from more than the window ago")
	}
	g.Prune(1000 + int64(Window.Seconds()) + 1)
	if n := g.Cells(); n != 0 {
		t.Fatalf("%d cells after the prune", n)
	}
}

func TestImplausiblePassesAreIgnored(t *testing.T) {
	g := New()
	for _, p := range []struct {
		s0, s1 float64
		t0, t1 int64
	}{
		{1000, 0, 0, 100},   // backwards
		{0, 1000, 0, 10},    // 100 m/s: a GPS jump
		{0, 1000, 0, 1000},  // a gap of 1000 s: a layover or a detour
		{0, 1000, 100, 100}, // no time
	} {
		g.Pass("a", east, p.s0, p.s1, p.t0, p.t1)
		g.Pass("b", east, p.s0, p.s1, p.t0, p.t1)
	}
	if g.Cells() != 0 {
		t.Fatalf("%d cells from implausible passes", g.Cells())
	}
}

func TestBlendIntoTheStepsAhead(t *testing.T) {
	g := New()
	pass(g, "a", east, 0, 400, 10, 1000)
	pass(g, "b", east, 0, 400, 10, 1000)
	five := 5.0
	typical := []*float64{&five, nil, &five}
	got := g.Blend(typical, east, 0, 1000)
	near(t, *got[0], 0.7*10+0.3*5) // live traffic and the usual speed at this hour
	near(t, *got[1], 10)           // no usual speed: live alone
	near(t, *got[2], 5)            // nobody crossed: the usual speed
	if typical[0] != &five || *typical[0] != 5 {
		t.Fatal("the typical steps were changed in place")
	}
	if g.Blend(nil, east, 1500, 1000) != nil {
		t.Fatal("no data anywhere ahead: nil, as before")
	}
	if got := g.Blend(nil, east, 0, 1000); len(got) < 2 || got[0] == nil || got[1] == nil {
		t.Fatalf("live traffic without a typical table: %v", got)
	}
}

// Live traffic over half a step: that half is blended, the other half keeps the usual speed
// (Codex). 100 m at 0.7×10 + 0.3×5 = 8.5 m/s and 100 m at 5 m/s: 200 m in 31.8 s.
func TestBlendHalfAStep(t *testing.T) {
	g := New()
	pass(g, "a", east, 0, 100, 10, 1000)
	pass(g, "b", east, 0, 100, 10, 1000)
	five := 5.0
	got := g.Blend([]*float64{&five}, east, 0, 1000)
	near(t, *got[0], math.Round(200/(100/8.5+100/5.0)*10)/10)
}

// Passes reach a cell out of time order (vehicles polled at different times): an expired one
// behind a newer one is pruned too (Codex).
func TestPruneOutOfOrder(t *testing.T) {
	g := New()
	pass(g, "a", east, 0, 100, 10, 2000)
	pass(g, "b", east, 0, 100, 10, 500) // older, arrives later
	g.Prune(500 + int64(Window.Seconds()) + 1)
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, ss := range g.cells {
		for _, s := range ss {
			if s.t == 500 {
				t.Fatal("an expired pass kept behind a newer one")
			}
		}
	}
}

func TestNilGridKnowsNoTraffic(t *testing.T) {
	var g *Grid
	five := 5.0
	if got := g.Blend([]*float64{&five}, east, 0, 0); len(got) != 1 || got[0] != &five {
		t.Fatalf("%v", got)
	}
	if _, ok := g.Over(east, 0, 100, &five, 0); ok {
		t.Fatal("nil grid returned live speed from Over")
	}
	g.Pass("a", east, 0, 100, 0, 20)
	g.Prune(0)
	if g.Cells() != 0 {
		t.Fatal("cells in a nil grid")
	}
}

func TestShortAndNilPolylineGuards(t *testing.T) {
	g := New()
	five := 5.0
	typical := []*float64{&five}
	for _, line := range []*geo.Polyline{
		nil,
		{},
		geo.NewPolyline([][2]float64{{10, 20}}),
	} {
		g.Pass("a", line, 0, 100, 0, 20)
		if g.Cells() != 0 {
			t.Fatalf("short/nil polyline added cells")
		}
		if got := g.Blend(typical, line, 0, 100); len(got) != 1 || got[0] != &five {
			t.Fatalf("Blend modified typical on short/nil polyline: %v", got)
		}
		if _, ok := g.Over(line, 0, 100, &five, 100); ok {
			t.Fatal("Over returned ok on short/nil polyline")
		}
	}
}

// referenceStepSpeed computes stepSpeed directly via Polyline.At for parity testing.
func referenceStepSpeed(g *Grid, line *geo.Polyline, from, to float64, typical *float64, now int64) (float64, bool) {
	m, secs, live := 0.0, 0.0, false
	for a := from; a < to; a += pieceM {
		b := math.Min(a+pieceM, to)
		mid := (a + b) / 2
		p0, p1 := line.At(mid-5), line.At(mid+5)
		k := cellOf(line.At(mid), sector(p1[0]-p0[0], p1[1]-p0[1]))
		v, ok := g.speedAt(k, now)
		switch {
		case ok && typical != nil:
			v = LiveWeight*v + (1-LiveWeight)**typical
		case typical != nil:
			v = *typical
		case !ok:
			continue
		}
		live = live || ok
		m += b - a
		secs += (b - a) / math.Max(v, segspeed.MinBinSpeed)
	}
	if !live || secs == 0 {
		return 0, false
	}
	return m / secs, true
}

func referenceBlend(g *Grid, typical []*float64, line *geo.Polyline, s float64, now int64) []*float64 {
	if g == nil || line == nil || len(line.XY) < 2 {
		return typical
	}
	length := line.Length()
	var out []*float64
	seen := false
	for k := 0; k < segspeed.NSteps; k++ {
		start := s + float64(k)*segspeed.StepM
		if start >= length {
			break
		}
		var v *float64
		if k < len(typical) {
			v = typical[k]
		}
		if b, ok := referenceStepSpeed(g, line, start, math.Min(start+segspeed.StepM, length), v, now); ok {
			b = math.Max(segspeed.MinBinSpeed, math.Round(b*10)/10)
			v = &b
		}
		seen = seen || v != nil
		out = append(out, v)
	}
	if !seen {
		return nil
	}
	return out
}

func TestPolyCursorParity(t *testing.T) {
	// Multi-vertex polyline with turns and duplicate zero-span vertices at start, middle, and end.
	line := geo.NewPolyline([][2]float64{
		{0, 0},
		{0, 0},
		{120, 0},
		{120, 0},
		{120, 260},
		{310, 450},
		{310, 450},
		{500, 450},
		{500, 450},
	})
	length := line.Length()

	// Monotonic sweep from below 0 to past length.
	cur := newPolyCursor(line, -20)
	for d := -20.0; d <= length+30; d += 3.5 {
		got := cur.at(d)
		want := line.At(d)
		if got != want {
			t.Fatalf("at(%.2f): got %v want %v", d, got, want)
		}
	}

	// Exact vertex distances and non-monotonic queries.
	queries := []float64{-5, 0, 120, 0, length, length + 10, 120, 120.0001, 380, 10, length}
	cur = newPolyCursor(line, 250)
	for _, d := range queries {
		got := cur.at(d)
		want := line.At(d)
		if got != want {
			t.Fatalf("non-monotonic at(%.4f): got %v want %v", d, got, want)
		}
	}
}

func TestBlendAndOverParityMultiVertex(t *testing.T) {
	// Route with 90° and 45° turns plus duplicate zero-span vertices.
	route := geo.NewPolyline([][2]float64{
		{0, 0},
		{0, 0},
		{250, 0},
		{250, 0},
		{250, 300},
		{550, 600},
		{550, 600},
		{900, 600},
		{900, 200},
		{1200, 200},
	})
	g := New()
	// Populate partial and overlapping passes at different speeds along the route.
	pass(g, "v1", route, 0, 600, 6, 1000)
	pass(g, "v2", route, 0, 600, 9, 1020)
	pass(g, "v3", route, 500, 1300, 12, 1040)
	pass(g, "v4", route, 500, 1300, 4, 1060)
	// Also a short pass (< pieceM) near the end to exercise endpoint clamping.
	length := route.Length()
	g.Pass("v5", route, length-12, length, 1000, 1020)
	g.Pass("v6", route, length-12, length, 1010, 1030)

	six := 6.0
	eight := 8.0
	typical := []*float64{&six, nil, &eight, &six, nil, &eight}

	for _, start := range []float64{-10, 0, 15, 240, 510, length - 40, length, length + 20} {
		for _, typ := range [][]*float64{nil, typical} {
			got := g.Blend(typ, route, start, 1060)
			want := referenceBlend(g, typ, route, start, 1060)
			if len(got) != len(want) {
				t.Fatalf("Blend(start=%.1f) len=%d want=%d", start, len(got), len(want))
			}
			for i := range got {
				if (got[i] == nil) != (want[i] == nil) {
					t.Fatalf("Blend(start=%.1f)[%d] nil mismatch: got=%v want=%v", start, i, got[i], want[i])
				}
				if got[i] != nil && *got[i] != *want[i] {
					t.Fatalf("Blend(start=%.1f)[%d]=%.6f want=%.6f", start, i, *got[i], *want[i])
				}
			}
		}
	}

	ranges := [][2]float64{
		{0, 100},
		{0, length},
		{15, 480},
		{230, 820},
		{length - 50, length + 20},
		{length + 5, length + 25},
	}
	for _, r := range ranges {
		for _, typ := range []*float64{nil, &six} {
			gotV, gotOK := g.Over(route, r[0], r[1], typ, 1060)
			wantV, wantOK := referenceStepSpeed(g, route, r[0], r[1], typ, 1060)
			if gotOK != wantOK || (gotOK && math.Abs(gotV-wantV) > 1e-12) {
				t.Fatalf("Over(%.1f..%.1f, typ=%v) = (%.12f, %v), want (%.12f, %v)", r[0], r[1], typ != nil, gotV, gotOK, wantV, wantOK)
			}
		}
	}
}

func TestConcurrentReadWrite(t *testing.T) {
	g := New()
	route := geo.NewPolyline([][2]float64{
		{0, 0}, {500, 0}, {500, 500}, {1000, 500}, {1000, 1000},
	})
	five := 5.0
	typical := []*float64{&five, nil, &five}

	var wg sync.WaitGroup
	// Writers: Pass and Prune.
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				tEnd := int64(1000 + i*10)
				s0 := float64((id*130 + i*17) % 1500)
				g.Pass(fmt.Sprintf("v-%d-%d", id, i%5), route, s0, s0+200, tEnd-20, tEnd)
				if i%25 == 0 {
					g.Prune(tEnd)
				}
			}
		}(w)
	}
	// Readers: Blend, Over, WithRoute, Speed, Cells.
	for r := 0; r < 8; r++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 150; i++ {
				now := int64(1000 + i*10)
				s := float64((id*90 + i*13) % 1500)
				_ = g.Blend(typical, route, s, now)
				_, _ = g.Over(route, s, s+400, &five, now)
				g.WithRoute(route, s, now, func(rc RouteCursor) {
					for p := s; p < s+400; p += pieceM {
						_, _ = rc.Over(p, min(s+400, p+pieceM), nil)
					}
				})
				_, _ = g.Speed([2]float64{250, 0}, 0, now)
				_ = g.Cells()
			}
		}(r)
	}
	wg.Wait()
}

func TestSectorParity(t *testing.T) {
	ref := func(dx, dy float64) uint8 {
		a := math.Atan2(dy, dx)
		return uint8(int(math.Floor((a+math.Pi)/(2*math.Pi)*sectors+0.5)) % sectors)
	}
	for _, pt := range [][2]float64{
		{0, 0}, {1, 0}, {-1, 0}, {0, 1}, {0, -1},
		{1, 1}, {-1, 1}, {-1, -1}, {1, -1},
	} {
		if got, want := sector(pt[0], pt[1]), ref(pt[0], pt[1]); got != want {
			t.Fatalf("sector(%v,%v) = %d, want %d", pt[0], pt[1], got, want)
		}
	}
	for deg := 0.0; deg < 360.0; deg += 1.0 {
		// Skip exact half-octant boundaries (22.5 + 45*k) where float rounding differs by 1 ULP.
		if math.Mod(deg+22.5, 45.0) == 0 {
			continue
		}
		rad := deg * math.Pi / 180
		dx, dy := math.Cos(rad), math.Sin(rad)
		if got, want := sector(dx, dy), ref(dx, dy); got != want {
			t.Fatalf("sector(%.1f deg) = %d, want %d", deg, got, want)
		}
	}
}

func TestWithRouteParity(t *testing.T) {
	curved := geo.NewPolyline([][2]float64{
		{0, 0},
		{0, 0},
		{250, 0},
		{250, 0},
		{250, 300},
		{550, 600},
		{550, 600},
		{900, 600},
		{900, 200},
		{1200, 200},
	})
	g := New()
	// Populate straight and curved routes with partial and overlapping passes.
	pass(g, "e1", east, 0, 1000, 7, 1000)
	pass(g, "e2", east, 0, 1000, 11, 1020)
	pass(g, "c1", curved, 0, 600, 6, 1000)
	pass(g, "c2", curved, 0, 600, 9, 1020)
	pass(g, "c3", curved, 500, 1300, 12, 1040)
	pass(g, "c4", curved, 500, 1300, 4, 1060)
	cLen := curved.Length()
	g.Pass("c5", curved, cLen-12, cLen, 1000, 1020)
	g.Pass("c6", curved, cLen-12, cLen, 1010, 1030)

	six := 6.0
	for _, tc := range []struct {
		name string
		line *geo.Polyline
	}{
		{"straight", east},
		{"curved_zero_span", curved},
	} {
		t.Run(tc.name, func(t *testing.T) {
			length := tc.line.Length()
			for _, typ := range []*float64{nil, &six} {
				// Consecutive 25 m pieces along the full route (as in boardTravel).
				g.WithRoute(tc.line, 0, 1060, func(rc RouteCursor) {
					for p := 0.0; p < length+25; p += pieceM {
						q := p + pieceM
						gotV, gotOK := rc.Over(p, q, typ)
						overV, overOK := g.Over(tc.line, p, q, typ, 1060)
						refV, refOK := referenceStepSpeed(g, tc.line, p, q, typ, 1060)
						if gotOK != overOK || gotV != overV {
							t.Fatalf("WithRoute.Over(%.1f..%.1f, typ=%v) = (%.17g, %v), Grid.Over = (%.17g, %v)",
								p, q, typ != nil, gotV, gotOK, overV, overOK)
						}
						if gotOK != refOK || gotV != refV {
							t.Fatalf("WithRoute.Over(%.1f..%.1f, typ=%v) = (%.17g, %v), ref = (%.17g, %v)",
								p, q, typ != nil, gotV, gotOK, refV, refOK)
						}
					}
					// Zero-span and inverted ranges.
					if v, ok := rc.Over(100, 100, typ); ok || v != 0 {
						t.Fatalf("zero-span Over(100, 100) = (%v, %v), want (0, false)", v, ok)
					}
					if v, ok := rc.Over(200, 100, typ); ok || v != 0 {
						t.Fatalf("inverted Over(200, 100) = (%v, %v), want (0, false)", v, ok)
					}
				})
				// 200 m bins starting mid-route.
				g.WithRoute(tc.line, 137, 1060, func(rc RouteCursor) {
					for p := 137.0; p < length; p += 200 {
						q := min(length, p+200)
						gotV, gotOK := rc.Over(p, q, typ)
						overV, overOK := g.Over(tc.line, p, q, typ, 1060)
						if gotOK != overOK || gotV != overV {
							t.Fatalf("bin Over(%.1f..%.1f, typ=%v) = (%.17g, %v), Grid.Over = (%.17g, %v)",
								p, q, typ != nil, gotV, gotOK, overV, overOK)
						}
					}
				})
			}
		})
	}

	// Nil grid and nil/short polylines must invoke fn without locking and return (0, false).
	var nilGrid *Grid
	called := false
	nilGrid.WithRoute(east, 0, 1060, func(rc RouteCursor) {
		called = true
		if v, ok := rc.Over(0, 100, &six); ok || v != 0 {
			t.Fatalf("nil grid Over = (%v, %v), want (0, false)", v, ok)
		}
	})
	if !called {
		t.Fatal("nil grid WithRoute did not invoke callback")
	}
	for _, line := range []*geo.Polyline{nil, {}, geo.NewPolyline([][2]float64{{10, 20}})} {
		called = false
		g.WithRoute(line, 0, 1060, func(rc RouteCursor) {
			called = true
			// Must not hold g.mu.RLock on invalid polyline.
			if !g.mu.TryLock() {
				t.Fatal("WithRoute held lock for nil/short polyline")
			}
			g.mu.Unlock()
			if v, ok := rc.Over(0, 100, &six); ok || v != 0 {
				t.Fatalf("short/nil polyline Over = (%v, %v), want (0, false)", v, ok)
			}
		})
		if !called {
			t.Fatal("WithRoute did not invoke callback for nil/short polyline")
		}
	}
}

// TestWithRouteSingleLockAndCellCache regresses both core guarantees of WithRoute:
//  1. A single g.mu.RLock is held across all consecutive 25 m Over calls (no per-piece locking).
//  2. The 100 m cell cache is carried across consecutive 25 m Over calls inside the same cell.
func TestWithRouteSingleLockAndCellCache(t *testing.T) {
	g := New()
	pass(g, "a", east, 0, 600, 8, 1000)
	pass(g, "b", east, 0, 600, 8, 1000)

	// Part 1: Single-lock guarantee.
	// While inside WithRoute, queue a writer on g.mu.Lock(). Once a writer is waiting on
	// sync.RWMutex, any new RLock() call blocks until the writer runs. Walking 20 consecutive
	// 25 m stretches must complete without deadlocking, proving Over never re-acquires RLock.
	writerDone := make(chan struct{})
	g.WithRoute(east, 0, 1000, func(rc RouteCursor) {
		if g.mu.TryLock() {
			g.mu.Unlock()
			t.Fatal("WithRoute did not hold g.mu.RLock inside callback")
		}
		go func() {
			g.mu.Lock()
			g.mu.Unlock()
			close(writerDone)
		}()
		// Wait until the writer is queued on g.mu.Lock() (TryRLock returns false once a writer waits).
		for g.mu.TryRLock() {
			g.mu.RUnlock()
		}
		// Walk 20 consecutive 25 m stretches while the writer is queued.
		for p := 0.0; p < 500; p += pieceM {
			v, ok := rc.Over(p, p+pieceM, nil)
			if !ok {
				t.Fatalf("Over(%.0f, %.0f) returned !ok", p, p+pieceM)
			}
			near(t, v, 8)
		}
		select {
		case <-writerDone:
			t.Fatal("writer acquired lock before WithRoute returned")
		default:
		}
	})
	<-writerDone

	// Part 2: Cell-cache reuse across consecutive 25 m pieces in the same 100 m cell.
	// Single goroutine, so mutating g.cells after the first lookup is race-free and proves
	// subsequent pieces in [0, 100) hit the cached (lastKey, lastV, lastOK) instead of the map.
	g.WithRoute(east, 0, 1000, func(rc RouteCursor) {
		v1, ok1 := rc.Over(0, 25, nil)
		if !ok1 || !rc.hasLast {
			t.Fatalf("first piece: ok=%v hasLast=%v", ok1, rc.hasLast)
		}
		firstCell := rc.lastKey
		delete(g.cells, firstCell)

		for _, r := range [][2]float64{{25, 50}, {50, 75}, {75, 100}} {
			v, ok := rc.Over(r[0], r[1], nil)
			if !ok || v != v1 || rc.lastKey != firstCell {
				t.Fatalf("piece [%.0f, %.0f) dropped cell cache: got (%v, %v, key=%v), want (%v, true, key=%v)",
					r[0], r[1], v, ok, rc.lastKey, v1, firstCell)
			}
		}

		// Crossing into [100, 200) must miss the cache, update lastKey, and read from g.cells.
		vNext, okNext := rc.Over(100, 125, nil)
		if !okNext || rc.lastKey == firstCell {
			t.Fatalf("next cell [100, 125): ok=%v key=%v (same as first=%v)", okNext, rc.lastKey, rc.lastKey == firstCell)
		}
		near(t, vNext, 8)
	})
}
