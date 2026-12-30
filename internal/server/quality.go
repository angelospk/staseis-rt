package server

import (
	"container/list"
	"math"
	"sort"
	"sync"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/geo"
	"github.com/angelospk/athens-transit-rt/internal/gtfs"
	"github.com/angelospk/athens-transit-rt/internal/match"
	"github.com/angelospk/athens-transit-rt/internal/model"
	"github.com/angelospk/athens-transit-rt/internal/quality"
	"github.com/angelospk/athens-transit-rt/internal/segspeed"
	"github.com/angelospk/athens-transit-rt/internal/staticsite"
	"github.com/angelospk/athens-transit-rt/internal/usual"
)

// Live quality (contract rev 23, docs/QUALITY.md "Live levels"): every matched fix of a poll
// feeds a.live, which finds the stop passes; a vehicle gets its level at the poll, a segment
// when a client reads the line's vehicles. Nothing here asks OASA for more.

// usualCache holds the usual rows of the stops looked up in one local hour: a stop's usual
// headway does not change within the hour. rows is a bounded LRU (most recently used at the
// front) so a busy live-quality hour does not grow memory without limit. c.mu is never held
// across st.Query.
type usualCache struct {
	mu         sync.Mutex
	store      *usual.Store
	hour       string
	days       int
	maxEntries int // optional test cap; <= 0 means defaultUsualRowsCap
	rows       map[string]*list.Element
	order      *list.List
}

const defaultUsualRowsCap = 512

type usualRowsEntry struct {
	stop string
	rows []usual.Row
}

func (c *usualCache) limit() int {
	if c.maxEntries > 0 {
		return c.maxEntries
	}
	return defaultUsualRowsCap
}

func (c *usualCache) reset(st *usual.Store, hour string, days int) {
	c.store, c.hour, c.days = st, hour, days
	c.rows = map[string]*list.Element{}
	c.order = list.New()
}

// usualHeadway is the usual service of a line and headsign at a stop now. Unknown (Known false)
// without a store or with fewer than usual.MinDays training days of today's day type.
func (a *App) usualHeadway(stop, line, headsign string, now time.Time) quality.Usual {
	st := a.usual.Load()
	if st == nil {
		return quality.Usual{}
	}
	c := &a.usualRows
	hour := now.In(gtfs.Athens).Format("2006-01-02T15")
	c.mu.Lock()
	if c.store != st || c.hour != hour {
		c.reset(st, hour, st.TrainingDays(now))
	}
	if c.days < usual.MinDays {
		c.mu.Unlock()
		return quality.Usual{}
	}
	var rows []usual.Row
	ok := false
	if el, hit := c.rows[stop]; hit {
		c.order.MoveToFront(el)
		rows = el.Value.(*usualRowsEntry).rows
		ok = true
	}
	c.mu.Unlock()
	if !ok {
		if a.usualQuery != nil {
			rows = a.usualQuery(st, stop, now)
		} else {
			rows = st.Query(stop, now)
		}
		c.mu.Lock()
		if c.store == st && c.hour == hour {
			if c.rows == nil {
				c.rows = map[string]*list.Element{}
			}
			if c.order == nil {
				c.order = list.New()
			}
			if el, hit := c.rows[stop]; hit {
				el.Value.(*usualRowsEntry).rows = rows
				c.order.MoveToFront(el)
			} else {
				c.rows[stop] = c.order.PushFront(&usualRowsEntry{stop: stop, rows: rows})
			}
			for c.order.Len() > c.limit() {
				back := c.order.Back()
				if back == nil {
					break
				}
				c.order.Remove(back)
				delete(c.rows, back.Value.(*usualRowsEntry).stop)
			}
		}
		c.mu.Unlock()
	}
	for _, r := range rows {
		if r.Line == line && r.Headsign == headsign && r.HeadwayMin != nil {
			return quality.Usual{Known: true, HeadwayS: *r.HeadwayMin * 60}
		}
	}
	return quality.Usual{Known: true}
}

// liveStops is every stop of a trip's pattern with its place along the trip's shape (cached per
// shape and pattern; call with a.matchMu held).
func (w *world) liveStops(t *gtfs.Trip, g *geo.Geometry) []quality.Stop {
	k := [2]int32{t.Shape, t.Pattern}
	if s, ok := w.qstops[k]; ok {
		return s
	}
	pat := w.feed.Patterns[t.Pattern].Stops
	out := make([]quality.Stop, 0, len(pat))
	for i, s := range pat {
		if i < len(g.StopAlong) {
			out = append(out, quality.Stop{ID: w.feed.Stops[s].ID, Along: g.StopAlong[i]})
		}
	}
	if w.qstops == nil {
		w.qstops = map[[2]int32][]quality.Stop{}
	}
	w.qstops[k] = out
	return out
}

// qualityObs holds the tracker state snapshotted under a.matchMu for one vehicle so its usual
// headway lookup and level rating can run after a.matchMu is released.
type qualityObs struct {
	idx      int
	refStop  string
	line     string
	headsign string
	gap      *quality.Gap
}

// observeQuality feeds the matched fixes of a poll to the tracker and snapshots each vehicle's
// tracker state. Call with a.matchMu held.
func (a *App) observeQuality(w *world, results []match.Result, vehicles []Vehicle) []qualityObs {
	fed := make([]bool, len(results))
	for i := range results {
		r := &results[i]
		if !r.Matched() || r.Waiting || vehicles[i].AlongM == nil {
			continue
		}
		t := w.feed.Trip(r.Trip)
		g := w.matcher.Geometry(t)
		if t.Shape < 0 || g == nil || !g.FromShape {
			continue
		}
		a.live.Observe(quality.Fix{Vehicle: r.VehicleID, Trip: t.ID, Line: w.feed.Line(t), Headsign: w.feed.Headsign(t),
			Shape: w.feed.Shapes[t.Shape].ID, Stops: w.liveStops(t, g),
			S: r.Along, T: r.Time.Unix()})
		fed[i] = true
	}
	var obs []qualityObs
	for i := range results {
		if !fed[i] {
			continue
		}
		t := w.feed.Trip(results[i].Trip)
		st, ok := a.live.State(results[i].VehicleID, t.ID)
		if !ok || st.RefStop == "" {
			continue
		}
		obs = append(obs, qualityObs{
			idx:      i,
			refStop:  st.RefStop,
			line:     w.feed.Line(t),
			headsign: w.feed.Headsign(t),
			gap:      st.Gap,
		})
	}
	return obs
}

// rateQuality rates each observed vehicle against usual headways and schedule delay. Runs
// outside a.matchMu so usual.Store queries never stall vehicle matching.
func (a *App) rateQuality(obs []qualityObs, n int, vehicles []Vehicle) []quality.VehicleLevel {
	out := make([]quality.VehicleLevel, n)
	for i := range out {
		out[i] = quality.VehicleLevel{Level: quality.Unknown}
	}
	if len(obs) == 0 {
		return out
	}
	now := a.now()
	for _, o := range obs {
		out[o.idx] = quality.Vehicle(a.usualHeadway(o.refStop, o.line, o.headsign, now), o.gap, vehicles[o.idx].DelayS)
	}
	return out
}

// level is the live level of result i, nil when the line data has none.
func (d *lineData) level(i int) *quality.VehicleLevel {
	if i < len(d.quality) {
		return &d.quality[i]
	}
	return nil
}

// qualityV2 is a vehicle level in the /v2 shape, stop ids namespaced.
func qualityV2(prefix string, q quality.VehicleLevel) *model.VehicleQuality {
	out := &model.VehicleQuality{Level: string(q.Level), Bunched: q.Bunched, Early: q.Early}
	if q.Basis != "" {
		out.Basis = model.Ptr(q.Basis)
	}
	if q.Basis == quality.BasisHeadway {
		out.UsualHeadwayS = model.Ptr(q.UsualHeadwayS)
		if q.Stop != "" {
			out.GapS, out.Stop = model.Ptr(q.GapS), model.Ptr(prefix+q.Stop)
		}
	}
	return out
}

// patternStops is the stop ids of each Pattern of a line, by shape id: what /v2/lines/{id}
// advertises (staticsite.LineFileOf), cached per line on this feed.
func (w *world) patternStops(line string) map[string][]string {
	w.patMu.Lock()
	defer w.patMu.Unlock()
	if ps, ok := w.patStops[line]; ok {
		return ps
	}
	ps := map[string][]string{}
	for shape, v := range staticsite.LineFileOf(w.feed, line).Variants {
		ps[shape] = v.Stops
	}
	if w.patStops == nil {
		w.patStops = map[string]map[string][]string{}
	}
	w.patStops[line] = ps
	return ps
}

// lineSegments is the live level of every segment of the line's Patterns crossed within
// quality.Window before now, by Pattern and in stop order.
func (a *App) lineSegments(w *world, line string, now time.Time) []model.Segment {
	pats := w.patternStops(line)
	ids := make([]string, 0, len(pats))
	for id := range pats {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	tab := a.segs.Load()
	if !w.versions.Matches(tab.Feed()) {
		tab = nil
	}
	slot := segspeed.Slot(now, gtfs.Athens)
	out := []model.Segment{}
	prefix := a.busPrefix()
	for _, id := range ids {
		for _, o := range a.live.Segments(id, pats[id], now.Unix()) {
			seg := model.Segment{Pattern: prefix + id, From: prefix + o.From, To: prefix + o.To,
				Level: string(quality.Unknown), Speed: round1(o.MedianMS), N: o.N}
			if u, ok := tab.Between(id, o.FromAlong, o.ToAlong, slot); ok && u > 0 {
				ratio := o.MedianMS / u
				seg.Ratio, seg.UsualSpeed = model.Ptr(math.Round(ratio*100)/100), model.Ptr(round1(u))
				if o.N >= quality.MinTraversals {
					seg.Level = string(quality.SegmentLevel(ratio))
				}
			}
			out = append(out, seg)
		}
	}
	return out
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }
