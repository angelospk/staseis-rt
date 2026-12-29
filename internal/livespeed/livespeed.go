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
	a := math.Atan2(dy, dx) // -π..π
	return uint8(int(math.Floor((a+math.Pi)/(2*math.Pi)*sectors+0.5)) % sectors)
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
	if c.i > 1 && cum[c.i-1] >= along {
		for c.i > 1 && cum[c.i-1] >= along {
			c.i--
		}
	}
	for c.i < len(cum) && cum[c.i] < along {
		c.i++
	}
	if c.i >= len(cum) {
		return c.line.XY[len(c.line.XY)-1]
	}
	a, b := c.line.XY[c.i-1], c.line.XY[c.i]
	span := cum[c.i] - cum[c.i-1]
	if span == 0 {
		return b
	}
	t := (along - cum[c.i-1]) / span
	return [2]float64{a[0] + t*(b[0]-a[0]), a[1] + t*(b[1]-a[1])}
}

// cell returns the grid cell key at distance mid and its heading sector from [mid-5, mid+5].
func (c *polyCursor) cell(mid float64) key {
	a := c.at(mid - 5)
	p := c.at(mid)
	b := c.at(mid + 5)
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
	cur := newPolyCursor(line, s-5)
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
		if b, ok := g.stepSpeed(&cur, start, math.Min(start+segspeed.StepM, length), v, now); ok {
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
	cur := newPolyCursor(line, from-5)
	return g.stepSpeed(&cur, from, to, typical, now)
}

// stepSpeed is the speed over [from, to] of line, time-weighted over its pieces: a piece with a
// live speed at LiveWeight of it and the rest of typical (live alone without typical), a piece
// without at typical. ok is false when no piece has a live speed. Without typical the pieces
// with no live speed are left out: nothing is known there.
// Caller must hold g.mu (at least for reading).
func (g *Grid) stepSpeed(cur *polyCursor, from, to float64, typical *float64, now int64) (float64, bool) {
	m, secs, live := 0.0, 0.0, false
	var lastKey key
	var lastV float64
	var lastOK, hasLast bool
	for a := from; a < to; a += pieceM {
		b := math.Min(a+pieceM, to)
		mid := (a + b) / 2
		k := cur.cell(mid)
		var v float64
		var ok bool
		if hasLast && k == lastKey {
			v, ok = lastV, lastOK
		} else {
			v, ok = g.speedAtLocked(k, now)
			lastKey, lastV, lastOK, hasLast = k, v, ok, true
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
		secs += (b - a) / math.Max(v, segspeed.MinBinSpeed)
	}
	if !live || secs == 0 {
		return 0, false
	}
	return m / secs, true
}
