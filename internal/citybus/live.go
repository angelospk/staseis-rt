// Live state of one city: the buses seen on stop boards, where they are now, and stop arrivals.
// citybus.gr has no fleet call; each stop board (stops/live/{code}) lists the buses on their way to
// that stop with their position and minutes to the stop. We keep the newest sighting per bus.
// Port of citybus-bridge src/live.ts.

package citybus

import (
	"math"
	"sort"
	"sync/atomic"
	"time"
)

// MaxAge is how long a sighting is used: a bus not seen for 2 rotations (~60 s each) is gone,
// so no position is older than 2 min.
const MaxAge = 120

// sightings turns one board into sightings (pure). A bus off its route's shape (> 300 m) is skipped.
func sightings(m *Model, b Board) []Sighting {
	return sightingsAfter(m, b, nil)
}

// againstSlack is how far behind its last sighting a bus may be seen (GPS noise, m); newTripM is
// how near the start of its route a sighting behind is a new trip, not a bus going against it.
const (
	againstSlack = 30
	newTripM     = 300
)

// sightingsAfter is sightings, with the last sighting of each bus (prev, by id): on a street the
// route drives out and back, the pass that goes on from there wins over the pass its minutes fit
// best, and a bus with every pass behind it is going against its route (#147).
func sightingsAfter(m *Model, b Board, prev map[string]Sighting) []Sighting {
	out := []Sighting{}
	for _, r := range b.Rows {
		route := m.Routes[r.RouteCode]
		lat, lon := float64(r.Latitude), float64(r.Longitude)
		if route == nil || !finite(lat) || !finite(lon) {
			continue
		}
		// A route out and back on one street passes the point twice. Take the pass whose distance to
		// the board's stop fits its minutes best (at ~6 m/s); a pass with no visit of that stop ahead
		// is out.
		t := float64(r.DepartureMins)*60 + float64(r.DepartureSeconds)
		p := proj{M: 0, Off: math.Inf(1)}
		idx, fit := -1, math.Inf(1)
		// With a last sighting on this route, only passes from there on to as far as the bus can
		// have gone (15 m/s) count first.
		old, seen := prev[r.VehicleCode]
		seen = seen && old.Route == r.RouteCode && b.At >= old.Seen && b.At-old.Seen <= MaxAge
		lo, hi := math.Inf(-1), math.Inf(1)
		if seen {
			lo, hi = old.M-againstSlack, old.M+15*math.Max(float64(b.At-old.Seen), 10)+100
		}
		wp, widx, wfit := proj{}, -1, math.Inf(1)
		ahead := false
		for _, c := range candidates(route.Shape, route.Cum, LL{lat, lon}, 30) {
			if c.Off > 300 {
				continue
			}
			i := -1
			for k, s := range route.Stops {
				if s == b.Stop && route.StopM[k] >= c.M-30 {
					i = k
					break
				}
			}
			if i < 0 {
				continue
			}
			f := math.Abs(route.StopM[i] - c.M - t*6)
			if f < fit {
				fit, p, idx = f, c, i
			}
			ahead = ahead || c.M >= lo
			if c.M >= lo && c.M <= hi && f < wfit {
				wfit, wp, widx = f, c, i
			}
		}
		if idx < 0 {
			continue
		}
		if widx >= 0 {
			p, idx = wp, widx
		}
		// Against stays so until the bus goes on along the route from the furthest point back it
		// reached (backM): the same GPS point seen again (another board) is no progress, and small
		// steps add up.
		against := seen && p.M > newTripM && (!ahead || (old.Against && p.M < old.BackM+againstSlack))
		backM := 0.0
		if against {
			backM = p.M
			if old.Against {
				backM = math.Min(old.BackM, p.M)
			}
		}
		toM := route.StopM[idx]
		eta := b.At + int64(t)
		left := math.Max(0, toM-p.M)
		var speed *float64
		if t > 30 && left > 100 && !against {
			v := math.Min(15, math.Max(2, left/t))
			speed = &v
		}
		out = append(out, Sighting{ID: r.VehicleCode, Route: r.RouteCode, Lat: lat, Lon: lon, Seen: b.At,
			M: math.Min(p.M, toM), ToStop: b.Stop, ToM: toM, ETA: eta, Speed: speed, Against: against, BackM: backM})
	}
	return out
}

func finite(f float64) bool {
	return !math.IsNaN(f) && !math.IsInf(f, 0)
}

// place returns where a bus is at time now: its sighting, moved on along the shape at its speed
// (never past the stop it was due at, never on before it was due to leave a terminus).
func place(mo *Model, s Sighting, now int64) *Placed {
	return placeFrom(mo, s, now, -1)
}

// backHold is how far behind the last shown point a new sighting is held there (m); a sighting
// further back is a real change and is shown as it is.
const backHold = 300

// placeFrom is place, but never behind floor (the metre last shown for this bus on this route;
// -1 for none) unless the bus is more than backHold behind it. The point is always on the shape:
// a raw GPS point next to it would make the bus jump sideways between gps and estimate.
func placeFrom(mo *Model, s Sighting, now int64, floor float64) *Placed {
	route := mo.Routes[s.Route]
	if route == nil {
		return nil
	}
	age := now - s.Seen
	if age > MaxAge {
		return nil
	}
	est := s.M
	if s.Speed != nil && age > 0 {
		est = math.Min(s.ToM, s.M+*s.Speed*float64(age))
	}
	// The map waits before each stop no board has seen the bus pass, at most stopWait (#145).
	// ETAs keep est.
	moved, wait := mapAt(route, s, float64(age))
	if floor > moved && floor-moved <= backHold {
		moved = floor
	}
	kind := "gps"
	if moved-s.M > 30 {
		kind = "estimate"
	}
	m := moved
	q := pointAt(route.Shape, route.Cum, m)
	lat, lon := q[0], q[1]
	nextIdx := -1
	for i, x := range route.StopM {
		if x > m+15 {
			nextIdx = i
			break
		}
	}
	if nextIdx < 0 {
		nextIdx = len(route.Stops) - 1
	}
	ahead := pointAt(route.Shape, route.Cum, math.Min(route.Cum[len(route.Cum)-1], m+40))
	var brg *float64
	if dist(LL{lat, lon}, ahead) > 5 && !s.Against { // against its route: the route's way is not its own
		v := bearing(LL{lat, lon}, ahead)
		brg = &v
	}
	at := now
	if kind == "gps" {
		at = s.Seen
	}
	return &Placed{S: s, Route: route, Lat: lat, Lon: lon, M: m, EstM: est, WaitM: wait, At: at, Kind: kind, Bearing: brg, NextIdx: nextIdx}
}

// stopWait is how long the map waits before a stop no board has seen the bus pass (s): about a
// stop's dwell. After it, the bus goes on at half its speed, so a board that still lists it at
// that stop pulls it back only a little.
const stopWait = 15

// mapAt is where the map shows a bus seen at s, age seconds later, and the point it drives to or
// waits at: on at its board speed to 20 m before the first stop it has not passed, stopWait there,
// then on at half speed to the next stop, and so on; never past the board's stop. A bus with no
// speed stays at its sighting.
func mapAt(r *Route, s Sighting, age float64) (m, wait float64) {
	end := math.Min(r.Cum[len(r.Cum)-1], s.ToM)
	m = s.M
	k := 0
	for k < len(r.StopM) && r.StopM[k] < m-30 {
		k++
	}
	next := func() float64 {
		if k >= len(r.StopM) {
			return end
		}
		return math.Min(end, math.Max(m, r.StopM[k]-20))
	}
	wait = next()
	if s.Speed == nil || age <= 0 {
		return m, wait
	}
	v, t := *s.Speed, age
	for {
		if d := wait - m; t*v < d {
			return m + t*v, wait
		} else {
			m, t = wait, t-d/v
		}
		if m >= end || t <= stopWait {
			return m, wait
		}
		t -= stopWait
		if v == *s.Speed {
			v /= 2
		}
		k++
		wait = next()
	}
}

// nextStopCap is how far the map may move a bus seen at m: 20 m before the first stop it has not
// passed, or the end of the shape after the last stop. A stop up to 30 m behind m is not passed
// yet: its board can still list the bus (as in sightings).
func nextStopCap(r *Route, m float64) float64 {
	for _, x := range r.StopM {
		if x >= m-30 {
			return math.Max(m, x-20)
		}
	}
	return r.Cum[len(r.Cum)-1]
}

// motion is the path ahead for the client's mover: up to 1.5 km, then on to the third stop.
func motion(p *Placed) Motion {
	r := p.Route
	end := math.Min(r.Cum[len(r.Cum)-1], p.S.ToM) // never past the stop the bus was due at
	// nor past where the map waits for it (#145): a client driving on would be pulled back.
	end = math.Min(end, p.WaitM)
	if end-p.M < 5 || p.S.Against { // a bus against its route has no path on it (#147)
		return Motion{}
	}
	pathEnd := math.Min(end, p.M+1500)
	third := end
	if i := min(len(r.Stops)-1, p.NextIdx+2); i >= 0 && i < len(r.StopM) {
		third = r.StopM[i]
	}
	beyondEnd := math.Max(pathEnd, math.Min(end, third))
	path := slice(r.Shape, r.Cum, p.M, pathEnd)
	var beyond []LL
	if beyondEnd > pathEnd {
		beyond = slice(r.Shape, r.Cum, pathEnd, beyondEnd)
	}
	var stopsM []int
	for _, x := range r.StopM {
		if x > p.M && x <= beyondEnd {
			stopsM = append(stopsM, int(math.Round(x-p.M)))
		}
	}
	out := Motion{PathBeyond: beyond, Speed: p.S.Speed}
	if len(path) >= 2 {
		out.Path = path
	}
	if len(stopsM) > 0 {
		out.PathStops = stopsM
	}
	return out
}

type liveCity struct {
	model       *Model
	Buses       map[string]Sighting
	Boards      map[string]Board
	shown       map[string]shownAt // bus id -> where placed last showed it
	placedCalls atomic.Int64
}

// shownAt is the last point placed gave for a bus: its route and metre.
type shownAt struct {
	route string
	m     float64
	at    int64 // unix s it was shown
	seen  int64 // the Seen of the sighting it was shown from
}

func newLiveCity(m *Model) *liveCity {
	return &liveCity{model: m, Buses: map[string]Sighting{}, Boards: map[string]Board{}, shown: map[string]shownAt{}}
}

// standStill: sightings of a bus less than this far (m) apart, for standSecs or more (boards come
// every ~10 s, so over several sightings), mean the bus stands (a stop, a light, a terminus): it is not moved on at the
// board's speed, which would show it ahead and then pull it back at the next sighting.
const (
	standStill = 15
	standSecs  = 20
)

func (l *liveCity) add(b Board) []Sighting {
	l.Boards[b.Stop] = b
	found := sightingsAfter(l.model, b, l.Buses)
	// The coded buses of this board hold their runs before any device bus of it is matched, so the
	// order of its rows does not matter.
	board := map[string]Sighting{}
	for _, s := range found {
		if _, _, coded := runCode(s.ID); coded {
			board[s.ID] = s
		}
	}
	for i := range found {
		if _, _, coded := runCode(found[i].ID); !coded {
			found[i].RunDate, found[i].RunDep = l.devRun(found[i], board)
		}
		s := found[i]
		old, ok := l.Buses[s.ID]
		// Newer wins; at the same time, the board of the nearer stop (its minutes are surer).
		if !ok || s.Seen > old.Seen || (s.Seen == old.Seen && s.ToM-s.M < old.ToM-old.M) {
			s.Since, s.SinceM = s.Seen, s.M
			if ok && s.Route == old.Route {
				since, sinceM := old.Since, old.SinceM
				if since == 0 {
					since, sinceM = old.Seen, old.M
				}
				if math.Abs(s.M-sinceM) < standStill {
					s.Since, s.SinceM = since, sinceM
				}
			}
			if s.Seen-s.Since >= standSecs {
				s.Speed = nil
			}
			l.Buses[s.ID] = s
		}
	}
	return found
}

// devRun: the run of a device-id bus (#155). The timetable names it (timeRun), leaving out the
// runs the other buses of its route are on (seen within MaxAge, or coded buses of the same board);
// else the bus keeps the run of its last sighting while it goes on along the same route (a late
// bus keeps its run), unless another bus now holds it. "" for none.
func (l *liveCity) devRun(s Sighting, board map[string]Sighting) (string, int) {
	r := l.model.Routes[s.Route]
	held := map[string]bool{}
	hold := func(o Sighting) {
		if o.ID == s.ID || o.Route != s.Route || o.Seen < s.Seen-MaxAge || o.Seen > s.Seen+MaxAge {
			return
		}
		if date, dep, ok := runOf(r, o); ok {
			held[runKey(date, o.Route, dep)] = true
		}
	}
	for _, o := range l.Buses {
		hold(o)
	}
	for _, o := range board {
		hold(o)
	}
	if date, dep, ok := timeRun(r, s, held); ok {
		return date, dep
	}
	old, ok := l.Buses[s.ID]
	if ok && old.RunDate != "" && old.Route == s.Route && !s.Against && s.Seen >= old.Seen &&
		s.Seen-old.Seen <= MaxAge && s.M >= old.M-againstSlack && !held[runKey(old.RunDate, old.Route, old.RunDep)] {
		return old.RunDate, old.RunDep
	}
	return "", 0
}

func (l *liveCity) prune(now int64) {
	for id, s := range l.Buses {
		if now-s.Seen > MaxAge {
			delete(l.Buses, id)
		}
	}
	for id := range l.shown {
		if _, ok := l.Buses[id]; !ok {
			delete(l.shown, id)
		}
	}
	for k, b := range l.Boards {
		if now-b.At > MaxAge {
			delete(l.Boards, k)
		}
	}
}

func (l *liveCity) placed(now int64, line string) []Placed {
	l.placedCalls.Add(1)
	out := []Placed{}
	for id, s := range l.Buses {
		floor := -1.0
		// A bus is held at the last point shown, standing or moving, so it never goes back (#145).
		// Never past the stop the newest board says it is still due at.
		if last, ok := l.shown[id]; ok && last.route == s.Route && !s.Against {
			floor = last.m
			// The client drove the dot on from there at the bus's speed: so does the hold, up to
			// where the map waits, or a new board with the same GPS point would put it back. Only
			// for a new sighting: with the same one, mapAt already moves the bus on (#145).
			if r := l.model.Routes[s.Route]; r != nil && s.Speed != nil && s.Seen != last.seen && now > last.at {
				floor = math.Max(last.m, math.Min(last.m+*s.Speed*float64(now-last.at), nextStopCap(r, last.m)))
			}
			floor = math.Min(floor, s.ToM-20)
		}
		p := placeFrom(l.model, s, now, floor)
		if p == nil {
			continue
		}
		l.shown[id] = shownAt{route: s.Route, m: p.M, at: now, seen: s.Seen}
		if line == "" || p.Route.Line == line {
			out = append(out, *p)
		}
	}
	return out
}

var athensLoc = loadAthens()

func loadAthens() *time.Location {
	loc, err := time.LoadLocation("Europe/Athens")
	if err != nil {
		panic(err)
	}
	return loc
}

// athensClock is the seconds after midnight, the weekday (0 = Sunday, as citybus.gr) and the date,
// in Athens.
func athensClock(unix int64) Clock {
	t := time.Unix(unix, 0).In(athensLoc)
	sec := int64(t.Hour()*3600 + t.Minute()*60 + t.Second())
	return Clock{Date: t.Format("2006-01-02"), Day: int(t.Weekday()), Sec: sec, Midnight: unix - sec}
}

// serviceDay is one Athens service day: its weekday (0 = Sunday), its date and the unix s of its midnight.
type serviceDay struct {
	day  int
	base int64
	date string
}

// serviceDays: yesterday (its runs past midnight have times over 24:00), today and tomorrow.
func serviceDays(clock Clock) [3]serviceDay {
	var out [3]serviceDay
	for i, off := range []int{-1, 0, 1} {
		// DST days are 23 or 25 h, so take the midnight of that day from noon, not from ±86400.
		base := athensClock(clock.Midnight + int64(off)*86400 + 43200).Midnight
		out[i] = serviceDay{day: ((clock.Day+off)%7 + 7) % 7, base: base, date: athensClock(base + 43200).Date}
	}
	return out
}

const (
	// estimateHorizon: no arrival is estimated later than this (s).
	estimateHorizon = 3600
	// urbanSpeed is the speed (m/s) of a bus that has none of its own; sightings fits with the same.
	urbanSpeed = 6.0
	// maxSpeed is the cap of a sighting's speed (m/s): no bus reaches a stop sooner than at this.
	maxSpeed = 15.0
)

// rideSecs is the timetable's seconds from stop index a to stop index b (a <= b) of the route, on
// the trip whose time at stop index ref (a or b: where the bus's time is known) is nearest to at:
// the trip that fits the bus best. ok is false when no trip of these days has both times, or when
// the times cannot be a ride over dist metres (they run backwards, or are faster than 20 m/s with
// a minute to spare: the timetable is in minutes).
func rideSecs(r *Route, a, b, ref int, at int64, days [3]serviceDay, dist float64) (int64, bool) {
	best, ride := int64(math.MaxInt64), int64(-1)
	for _, d := range days {
		for _, t := range r.Trips {
			if t.Day != d.day || t.Times[a] == NoTime || t.Times[b] == NoTime {
				continue
			}
			off := d.base + int64(t.Times[ref]) - at
			if off < 0 {
				off = -off
			}
			if off < best {
				best, ride = off, int64(t.Times[b]-t.Times[a])
			}
		}
	}
	if ride < 0 || dist > float64(ride+60)*20 {
		return 0, false
	}
	return ride, true
}

// estimateAt is when a placed bus is due at stop index k of its route (ahead of it). The anchor is
// the stop the bus was last seen due at (S.ToStop at S.ETA, citybus.gr's own minutes). A stop after
// the anchor is due at S.ETA plus the timetable's ride from the anchor, else plus distance over
// speed. A stop before the anchor counts back from S.ETA on the timetable, never sooner than the
// bus can drive there and never after the anchor; else it shares the time left by distance.
func estimateAt(p *Placed, k int, now int64, days [3]serviceDay) int64 {
	r, s := p.Route, p.S
	x := r.StopM[k]
	a := -1
	for i, c := range r.Stops {
		if c == s.ToStop && math.Abs(r.StopM[i]-s.ToM) < 1 {
			a = i
			break
		}
	}
	if x >= s.ToM {
		v := urbanSpeed
		if s.Speed != nil {
			v = *s.Speed
		}
		ride := int64(math.Round((x - s.ToM) / v))
		if a >= 0 && k >= a {
			if t, ok := rideSecs(r, a, k, a, s.ETA, days, x-s.ToM); ok {
				ride = t
			}
		}
		return max(now, s.ETA+ride)
	}
	due := max(now, s.ETA) // the bus is not at the anchor yet
	soonest := now + int64(math.Round((x-p.EstM)/maxSpeed))
	at := now + int64(math.Round(float64(due-now)*(x-p.EstM)/(s.ToM-p.EstM)))
	if a >= 0 && k <= a {
		if t, ok := rideSecs(r, k, a, a, s.ETA, days, s.ToM-x); ok {
			at = s.ETA - t
		}
	}
	return min(due, max(soonest, at))
}

// estimates lists the placed buses due at a stop: every visit of the stop that is ahead of a bus
// on its route (a loop may call twice), never where the trip ends, up to estimateHorizon ahead.
func estimates(stop string, placed []Placed, now int64) []Arrival {
	days := serviceDays(athensClock(now))
	out := []Arrival{}
	for i := range placed {
		p := &placed[i]
		if p.S.Against { // the stops of its route are not ahead of it (#147)
			continue
		}
		r := p.Route
		for k, c := range r.Stops {
			if c != stop || k >= len(r.Stops)-1 || r.StopM[k] <= p.EstM+15 {
				continue
			}
			at := estimateAt(p, k, now, days)
			if at-now > estimateHorizon {
				continue
			}
			out = append(out, Arrival{Line: r.Line, Route: r.Code, Headsign: r.Name, At: at, Live: true, Estimate: true,
				Vehicle: p.S.ID, Lat: p.Lat, Lon: p.Lon, Seen: p.At})
		}
	}
	// placed comes from a map: a fixed order for equal times.
	sort.Slice(out, func(i, j int) bool {
		if out[i].At != out[j].At {
			return out[i].At < out[j].At
		}
		return out[i].Vehicle < out[j].Vehicle
	})
	return out
}

// stopArrivals lists a stop's arrivals: the board's buses with a position (live), then the timetable runs not yet
// covered by a live bus (each live bus takes the scheduled run nearest its time, within 15 min).
// With no board, the live rows are estimates from the placed buses (see estimates); a board, even
// an empty one, wins over them. Up to 2 h ahead, at most 4 per line|headsign and 30 in all.
func stopArrivals(m *Model, stop string, board *Board, placed []Placed, now int64) []Arrival {
	days := serviceDays(athensClock(now))
	out := []Arrival{}
	live := map[string][]int64{}
	if board == nil {
		for _, a := range estimates(stop, placed, now) {
			out = append(out, a)
			live[a.Route] = append(live[a.Route], a.At)
		}
	}
	if board != nil {
		for _, r := range board.Rows {
			route := m.Routes[r.RouteCode]
			if route == nil || (r.Latitude == 0 && r.Longitude == 0) {
				continue // 0,0: no GPS, a row citybus.gr made from its timetable; the timetable run below stands
			}
			at := board.At + int64(float64(r.DepartureMins)*60+float64(r.DepartureSeconds))
			if at < now {
				continue // an old board: that bus has passed
			}
			out = append(out, Arrival{Line: route.Line, Route: route.Code, Headsign: route.Name,
				At: max(at, now), Live: true, Vehicle: r.VehicleCode,
				Lat: float64(r.Latitude), Lon: float64(r.Longitude), Seen: board.At})
			live[route.Code] = append(live[route.Code], at)
		}
	}
	type sched struct {
		at   int64
		trip string
		date string
	}
	var stopVisits []StopVisit
	if m.StopVisits != nil {
		stopVisits = m.StopVisits[stop]
	} else {
		for _, code := range sortedRouteCodes(m) {
			route := m.Routes[code]
			// Every visit of the stop (a loop may call twice), never where a trip ends.
			visits := []int{}
			for i, c := range route.Stops {
				if c == stop && i < len(route.Stops)-1 {
					visits = append(visits, i)
				}
			}
			if len(visits) > 0 {
				stopVisits = append(stopVisits, StopVisit{Route: route, Indices: visits})
			}
		}
	}
	for _, sv := range stopVisits {
		route := sv.Route
		visits := sv.Indices
		list := []sched{}
		// Yesterday's runs past midnight (times over 24:00), today's, and tomorrow's first ones.
		for _, d := range days {
			for _, t := range route.Trips {
				if t.Day != d.day {
					continue
				}
				for _, idx := range visits {
					if t.Times[idx] == NoTime {
						continue
					}
					at := d.base + int64(t.Times[idx])
					if at >= now-60 && at <= now+7200 {
						list = append(list, sched{at: at, trip: t.ID, date: d.date})
					}
				}
			}
		}
		for _, lat := range live[route.Code] {
			bi, bd := -1, int64(901)
			for i, s := range list {
				d := s.at - lat
				if d < 0 {
					d = -d
				}
				if d < bd {
					bd, bi = d, i
				}
			}
			if bi >= 0 {
				list = append(list[:bi], list[bi+1:]...)
			}
		}
		for _, s := range list {
			if s.at < now {
				continue
			}
			at := s.at
			out = append(out, Arrival{Line: route.Line, Route: route.Code, Headsign: route.Name,
				At: at, Scheduled: &at, Trip: s.trip, Date: s.date})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At < out[j].At })
	const perKey = 4
	per := map[string]int{}
	kept := []Arrival{}
	for _, a := range out {
		k := a.Line + "|" + a.Headsign
		per[k]++
		if per[k] <= perKey {
			kept = append(kept, a)
		}
	}
	if len(kept) > 30 {
		kept = kept[:30]
	}
	return kept
}
