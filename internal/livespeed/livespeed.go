// Package livespeed keeps how fast buses of every line crossed each piece of road in the last
// minutes, so the speeds ahead of a bus (contract rev 6 `path_speeds`) follow today's traffic
// and not only the usual speed at this hour: a bus of another line that just crossed the same
// road counts. A road piece is a CellM square and a heading sector; a cell has a speed once at
// least MinVehicles buses crossed it within Window.
package livespeed

import (
	"math"
	"sort"
	"sync"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/geo"
	"github.com/angelospk/athens-transit-rt/internal/segspeed"
)

const (
	CellM       = 100.0            // cell side, metres
	Window      = 20 * time.Minute // passes older than this are not today's traffic any more
	MinVehicles = 2                // distinct buses a cell needs before its speed counts (speedAt counts to 2)
	LiveWeight  = 0.7              // share of the live speed when the usual one is known too
	sectors     = 8                // heading sectors (45°): the two sides of a road are apart
	pieceM      = 25.0             // a pass is cut into pieces this long, each to its cell
	minGapS     = 10               // fixes closer in time are GPS noise
	maxGapS     = 300              // fixes further apart may hide a layover or a detour
	maxSpeed    = 20.0             // m/s; faster is a GPS jump
	backM       = 30.0             // GPS noise backwards along the line: standing
)

type key struct {
	x, y int32
	dir  uint8
}

type sample struct {
	t       int64 // unix seconds, end of the pass
	vehicle string
	m, secs float64
}

// Grid is safe for concurrent use; a nil Grid knows no traffic (Blend, Prune, Cells).
type Grid struct {
	mu    sync.RWMutex
	cells map[key][]sample // in arrival order: vehicles are polled at different times
}

func New() *Grid { return &Grid{cells: map[key][]sample{}} }

func sector(dx, dy float64) uint8 {
	const tan225 = 0.41421356237309503 // tan(pi/8) = sqrt(2) - 1
	ax, ay := dx, dy
	if ax < 0 {
		ax = -ax
	}
	if ay < 0 {
		ay = -ay
	}
	if ay <= ax*tan225 {
		if dx < 0 {
			return 0
		}
		return 4
	}
	if ax <= ay*tan225 {
		if dy < 0 {
			return 2
		}
		return 6
	}
	if dx >= 0 {
		if dy >= 0 {
			return 5
		}
		return 3
	}
	if dy >= 0 {
		return 7
	}
	return 1
}

func cellOf(p [2]float64, dir uint8) key {
	return key{int32(math.Floor(p[0] / CellM)), int32(math.Floor(p[1] / CellM)), dir}
}

// polyCursor walks a Polyline in monotonically increasing distance order,
// binary-searching Cum once at construction and advancing linearly thereafter.
type polyCursor struct {
	line *geo.Polyline
	i    int
}

func newPolyCursor(line *geo.Polyline, start float64) polyCursor {
	i := 1
	if start > 0 {
		i = sort.SearchFloat64s(line.Cum, start)
		if i < 1 {
			i = 1
		}
	}
	return polyCursor{line: line, i: i}
}

// at returns the point at distance along (clamped to the line), matching geo.Polyline.At.
func (c *polyCursor) at(along float64) [2]float64 {
	if along <= 0 || len(c.line.XY) == 1 {
		return c.line.XY[0]
	}
	cum := c.line.Cum
	i := c.i
	for i > 1 && cum[i-1] >= along {
		i--
	}
	for i < len(cum) && cum[i] < along {
		i++
	}
	c.i = i
	if i >= len(cum) {
		return c.line.XY[len(c.line.XY)-1]
	}
	a, b := c.line.XY[i-1], c.line.XY[i]
	span := cum[i] - cum[i-1]
	if span == 0 {
		return b
	}
	t := (along - cum[i-1]) / span
	return [2]float64{a[0] + t*(b[0]-a[0]), a[1] + t*(b[1]-a[1])}
}

// cell returns the grid cell key at distance mid and its heading sector from [mid-5, mid+5].
func (c *polyCursor) cell(mid float64) key {
	lo, hi := mid-5, mid+5
	if lo > 0 && len(c.line.XY) > 1 {
		cum := c.line.Cum
		i := c.i
		for i > 1 && cum[i-1] >= lo {
			i--
		}
		for i < len(cum) && cum[i] < lo {
			i++
		}
		c.i = i
		if i < len(cum) && hi <= cum[i] {
			a, b := c.line.XY[i-1], c.line.XY[i]
			dx, dy := b[0]-a[0], b[1]-a[1]
			t := (mid - cum[i-1]) / (cum[i] - cum[i-1])
			p := [2]float64{a[0] + t*dx, a[1] + t*dy}
			return cellOf(p, sector(dx, dy))
		}
	}
	a := c.at(lo)
	p := c.at(mid)
	b := c.at(hi)
	return cellOf(p, sector(b[0]-a[0], b[1]-a[1]))
}

// Pass records that a vehicle went from s0 (time t0) to s1 (time t1) along line, at an even
// speed in between. A standing vehicle counts too: a jam is traffic. Implausible passes (a GPS
// jump, a long gap, backwards) are ignored.
func (g *Grid) Pass(vehicle string, line *geo.Polyline, s0, s1 float64, t0, t1 int64) {
	dt := float64(t1 - t0)
	ds := s1 - s0
	if g == nil || dt < minGapS || dt > maxGapS || ds < -backM || ds > maxSpeed*dt || line == nil || len(line.XY) < 2 {
		return
	}
	ds = math.Max(ds, 0)
	add := map[key][2]float64{}
	if ds < pieceM {
		mid := (s0 + s0 + ds) / 2
		cur := newPolyCursor(line, mid-5)
		k := cur.cell(mid)
		add[k] = [2]float64{ds, dt}
	} else {
		n := math.Ceil(ds / pieceM)
		step := ds / n
		cur := newPolyCursor(line, s0+step/2-5)
		for i := 0.0; i < n; i++ {
			a := s0 + i*step
			mid := a + step/2
			k := cur.cell(mid)
			v := add[k]
			add[k] = [2]float64{v[0] + step, v[1] + dt*step/ds}
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	old := t1 - int64(Window.Seconds())
	for k, v := range add {
		kept := g.cells[k][:0]
		for _, x := range g.cells[k] {
			if x.t >= old {
				kept = append(kept, x)
			}
		}
		g.cells[k] = append(kept, sample{t1, vehicle, v[0], v[1]})
	}
}

// Speed returns the speed (metres over seconds of every pass) of the road at p in the heading
// sector of h (radians, 0 = east), over the passes within Window of now, when at least
// MinVehicles distinct vehicles made them.
func (g *Grid) Speed(p [2]float64, h float64, now int64) (float64, bool) {
	return g.speedAt(cellOf(p, sector(math.Cos(h), math.Sin(h))), now)
}

func (g *Grid) speedAt(k key, now int64) (float64, bool) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.speedAtLocked(k, now)
}

func (g *Grid) speedAtLocked(k key, now int64) (float64, bool) {
	old := now - int64(Window.Seconds())
	m, secs := 0.0, 0.0
	first, two := "", false // MinVehicles is 2: one other vehicle is enough to know
	for _, s := range g.cells[k] {
		if s.t < old || s.t > now {
			continue
		}
		m += s.m
		secs += s.secs
		if first == "" {
			first = s.vehicle
		} else if s.vehicle != first {
			two = true
		}
	}
	if !two || secs <= 0 {
		return 0, false
	}
	return m / secs, true
}

// Prune drops passes older than Window and the cells left empty.
func (g *Grid) Prune(now int64) {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	old := now - int64(Window.Seconds())
	for k, ss := range g.cells {
		kept := ss[:0:0]
		for _, x := range ss {
			if x.t >= old { // passes reach a cell out of time order
				kept = append(kept, x)
			}
		}
		if len(kept) == 0 {
			delete(g.cells, k)
		} else {
			g.cells[k] = kept
		}
	}
}

// Cells is the number of cells with passes.
func (g *Grid) Cells() int {
	if g == nil {
		return 0
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	return len(g.cells)
}

// RouteCursor evaluates live road speeds along one polyline under a single read lock,
// reusing both the polyline cursor and the last-cell speed cache across consecutive calls.
// It is only valid inside the callback passed to Grid.WithRoute.
type RouteCursor struct {
	g       *Grid
	cur     polyCursor
	now     int64
	lastKey key
	lastV   float64
	lastOK  bool
	hasLast bool
}

// WithRoute acquires g.mu.RLock once, initializes a RouteCursor at from-5 along line, and
// invokes fn. When g is nil, line is nil, or line has fewer than 2 points, fn is called with
// a zero cursor without locking.
func (g *Grid) WithRoute(line *geo.Polyline, from float64, now int64, fn func(RouteCursor)) {
	if g == nil || line == nil || len(line.XY) < 2 {
		fn(RouteCursor{})
		return
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	fn(RouteCursor{
		g:   g,
		cur: newPolyCursor(line, from-5),
		now: now,
	})
}

// Over returns the speed over [from, to] along the cursor's polyline with today's traffic,
// matching Grid.Over while reusing the cursor's read lock, polyline position, and cell cache.
func (c *RouteCursor) Over(from, to float64, typical *float64) (float64, bool) {
	if c == nil || c.g == nil || to <= from {
		return 0, false
	}
	return c.stepSpeed(from, to, typical)
}

// Blend returns the steps ahead (segspeed.Steps: m/s per StepM from s along line, nil unknown)
// with today's traffic: the road of a step with a live speed counts at LiveWeight of it and the
// rest of the usual speed, the road without at the usual speed (stepSpeed). typical is not
// changed. nil when no step has a speed, as Steps.
func (g *Grid) Blend(typical []*float64, line *geo.Polyline, s float64, now int64) []*float64 {
	if g == nil || line == nil || len(line.XY) < 2 {
		return typical
	}
	length := line.Length()
	if s >= length {
		return nil
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	rc := RouteCursor{g: g, cur: newPolyCursor(line, s-5), now: now}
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
		if b, ok := rc.stepSpeed(start, math.Min(start+segspeed.StepM, length), v); ok {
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

// Over returns the speed over [from, to] of line with today's traffic: each piece with a live
// speed at LiveWeight of it and the rest of typical (live alone when typical is nil), a piece
// without at typical. ok is false when no piece has a live speed, or the grid is nil.
func (g *Grid) Over(line *geo.Polyline, from, to float64, typical *float64, now int64) (float64, bool) {
	if g == nil || line == nil || len(line.XY) < 2 || to <= from {
		return 0, false
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	rc := RouteCursor{g: g, cur: newPolyCursor(line, from-5), now: now}
	return rc.stepSpeed(from, to, typical)
}

// stepSpeed is the speed over [from, to] of line, time-weighted over its pieces: a piece with a
// live speed at LiveWeight of it and the rest of typical (live alone without typical), a piece
// without at typical. ok is false when no piece has a live speed. Without typical the pieces
// with no live speed are left out: nothing is known there.
// Caller must hold c.g.mu (at least for reading).
func (c *RouteCursor) stepSpeed(from, to float64, typical *float64) (float64, bool) {
	m, secs, live := 0.0, 0.0, false
	for a := from; a < to; a += pieceM {
		b := min(a+pieceM, to)
		mid := (a + b) / 2
		k := c.cur.cell(mid)
		var v float64
		var ok bool
		if c.hasLast && k == c.lastKey {
			v, ok = c.lastV, c.lastOK
		} else {
			v, ok = c.g.speedAtLocked(k, c.now)
			c.lastKey, c.lastV, c.lastOK, c.hasLast = k, v, ok, true
		}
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
		secs += (b - a) / max(v, segspeed.MinBinSpeed)
	}
	if !live || secs == 0 {
		return 0, false
	}
	return m / secs, true
}
