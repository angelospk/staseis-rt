package citybus

import (
	"compress/gzip"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/buildinfo"
)

// The answers, in the atrt contract shapes (docs/CONTRACT.md: /v1 tiles, lines, stops; /v2), as
// the bridge gave them. /v2 ids are namespaced per city: her:1235, her:run:<trip>:<date>.

type obj = map[string]any

func (c *City) lid(code string) string { return c.Conf.ID + ":" + code }

func (c *City) unNs(id string) string { return strings.TrimPrefix(id, c.Conf.ID+":") }

func (c *City) lids(codes []string) []string {
	out := make([]string, len(codes))
	for i, s := range codes {
		out[i] = c.lid(s)
	}
	return out
}

func hhmm(s int) string { return fmt.Sprintf("%02d:%02d", s/3600, s/60%60) }

func shape5(sh []LL) [][2]float64 {
	out := make([][2]float64, len(sh))
	for i, p := range sh {
		out[i] = [2]float64{round5(p[0]), round5(p[1])}
	}
	return out
}

// llOrNil keeps JSON null for a nil path.
func llOrNil(p []LL) any {
	if p == nil {
		return nil
	}
	return p
}

func intsOrNil(p []int) any {
	if p == nil {
		return nil
	}
	return p
}

func (c *City) sourcesLocked() []obj {
	var newest any
	var n int64
	if c.live != nil {
		for _, b := range c.live.Boards {
			n = max(n, b.At)
		}
	}
	if n > 0 {
		newest = n
	}
	state := "warming_up"
	if c.model != nil && c.boarded {
		state = "ok"
	}
	return []obj{{"id": c.Conf.ID, "state": state, "updated_at": newest}}
}

func (c *City) v2LineLocked(code string) obj {
	l := c.model.LineByCode[code]
	return obj{"id": c.lid(l.Code), "mode": "bus", "label": l.Code, "name": l.Name, "name_en": nil, "color": l.Color,
		"text_color": l.TextColor, "source": c.Conf.ID}
}

func (c *City) v2StopLocked(code string) obj {
	s := c.model.Stops[code]
	return obj{"id": c.lid(s.Code), "name": s.Name, "name_en": nil, "lat": s.Lat, "lon": s.Lon, "modes": []string{"bus"},
		"lines": c.lids(s.Lines), "source": c.Conf.ID}
}

func motionObj(m Motion) obj {
	return obj{"path": llOrNil(m.Path), "path_beyond": llOrNil(m.PathBeyond), "path_stops": intsOrNil(m.PathStops), "speed": m.Speed}
}

func (c *City) v2Vehicle(p Placed) obj {
	mo := motionObj(motion(&p))
	mo["path_speeds"], mo["knots"] = nil, nil
	var run any
	guess := false
	if t, date, _ := c.runOfRoute(p.Route, p.S); t != nil {
		run = c.Conf.ID + ":run:" + t.ID + ":" + date
		guess = guessed(p.S)
	}
	return obj{"id": c.lid(p.S.ID), "line": c.lid(p.Route.Line), "run": run, "run_guess": guess, "mode": "bus", "headsign": p.Route.Name, "label": nil,
		"position": obj{"kind": p.Kind, "lat": p.Lat, "lon": p.Lon, "bearing": p.Bearing, "at": p.At},
		"delay_s":  nil, "next_stop": c.lid(p.Route.Stops[p.NextIdx]), "at_terminus": false, "direction": p.Route.Dir,
		"motion": mo, "source": c.Conf.ID}
}

func v1Vehicle(p Placed, full bool) obj {
	o := obj{"line": p.Route.Line, "id": p.S.ID, "lat": p.Lat, "lon": p.Lon, "bearing": p.Bearing, "position_at": p.At,
		"variant": p.Route.Code, "delay_s": nil, "speed": p.S.Speed}
	if full {
		for k, v := range motionObj(motion(&p)) {
			o[k] = v
		}
		o["path_speeds"] = nil
	}
	return o
}

// runOfRoute: the trip of a sighting on this route (runOf; nil when it has no run or no
// trip of the route leaves then), the code's service date, and its label: "HH:MM FIRST → LAST",
// where the stops are the trip's first and last timed stops, or the route's ends without a trip.
func (c *City) runOfRoute(r *Route, s Sighting) (*Trip, string, string) {
	date, dep, ok := runOf(r, s)
	if !ok {
		return nil, "", ""
	}
	_, weekday, ok := dayBase(date)
	if !ok {
		return nil, "", ""
	}
	t := tripOf(r, weekday, dep)
	first, last := -1, -1
	if t != nil {
		for i, x := range t.Times {
			if x == NoTime {
				continue
			}
			if first < 0 {
				first = i
			}
			last = i
		}
	} else if r != nil && len(r.Stops) > 0 {
		first = 0
		last = len(r.Stops) - 1
	}
	name := func(i int) string {
		if r == nil || i < 0 || i >= len(r.Stops) {
			return ""
		}
		if s := c.model.Stops[r.Stops[i]]; s != nil {
			return s.Name
		}
		return ""
	}
	return t, date, hhmm(dep) + " " + name(first) + " → " + name(last)
}

func (c *City) status() obj {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.unix()
	lines := map[string]bool{}
	if c.live != nil {
		for _, p := range c.live.placed(now, "") {
			lines[p.Route.Line] = true
		}
	}
	version := ""
	if c.model != nil {
		version = c.model.StopsVersion
	}
	gap := c.up.pacer().gapNow()
	return obj{"ok": c.model != nil, "gtfs_version": version, "gtfs_expires": "", "updated_at": now, "lines_active": len(lines),
		"budget_rps": math.Round(float64(time.Second)/float64(gap)*100) / 100, "rev": buildinfo.Rev(), "contract_rev": buildinfo.ContractRev}
}

// healthReport: which lines sent a live bus in the last Days; it survives a restart in health.json.
func (c *City) healthReport() obj {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.unix()
	lines := []obj{}
	if c.model != nil {
		for _, l := range c.model.Lines {
			var last any
			if t, ok := c.health.LastLive[l.Code]; ok {
				last = t
			}
			lines = append(lines, obj{"line": l.Code, "last_live": last, "timetable_only": c.health.timetableOnly(l.Code, now)})
		}
	}
	return obj{"since": c.health.Since, "days": Days, "lines": lines}
}

// catalogCache holds pre-encoded static catalog responses for one (model, boarded) generation.
type catalogCache struct {
	gen         uint64
	warm        bool
	staticLines *encoded
	staticLine  map[string]*encoded
	v2Lines     *encoded
	v2Stops     *encoded
	v2Line      map[string]*encoded
}

const tileSnapshotTTL = 5 * time.Second

type tileKey struct{ z, x, y int }

// tileSnapshot holds pre-encoded z9 and z13 vehicle tiles built from a single liveCity.placed pass.
type tileSnapshot struct {
	built time.Time
	gen   uint64
	tiles map[tileKey]*encoded
	empty *encoded
}

func (c *City) staticLinesLocked() obj {
	lines := []obj{}
	for _, l := range c.model.Lines {
		lines = append(lines, obj{"id": l.Code, "name": l.Name, "name_en": "", "color": l.Color, "text_color": l.TextColor, "kind": "bus"})
	}
	return obj{"gtfs_version": c.model.StopsVersion, "lines": lines}
}

func (c *City) staticLines() obj {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.staticLinesLocked()
}

func (c *City) staticLineLocked(code string) obj {
	l := c.model.LineByCode[code]
	if l == nil {
		return nil
	}
	variants, stops := obj{}, obj{}
	for _, rc := range l.Routes {
		r := c.model.Routes[rc]
		variants[rc] = obj{"headsign": r.Name, "direction": r.Dir, "shape": shape5(r.Shape), "stops": r.Stops}
		for _, s := range r.Stops {
			st := c.model.Stops[s]
			stops[s] = obj{"name": st.Name, "lat": st.Lat, "lon": st.Lon}
		}
	}
	return obj{"id": l.Code, "variants": variants, "stops": stops}
}

func (c *City) staticLine(code string) obj {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.staticLineLocked(code)
}

func (c *City) v2LinesLocked() obj {
	lines := []obj{}
	for _, l := range c.model.Lines {
		lines = append(lines, c.v2LineLocked(l.Code))
	}
	return obj{"lines": lines, "sources": c.sourcesLocked()}
}

func (c *City) v2Lines() obj {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.v2LinesLocked()
}

func (c *City) v2StopsLocked() obj {
	codes := make([]string, 0, len(c.model.Stops))
	for k := range c.model.Stops {
		codes = append(codes, k)
	}
	sort.Strings(codes)
	stops := make([]any, 0, len(codes))
	for _, k := range codes {
		s := c.model.Stops[k]
		stops = append(stops, []any{c.lid(s.Code), s.Name, s.Lat, s.Lon, []string{"bus"}, c.lids(s.Lines)})
	}
	return obj{"sources": c.sourcesLocked(), "stops": stops}
}

func (c *City) v2Stops() obj {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.v2StopsLocked()
}

func (c *City) v2LineDetailLocked(code string) obj {
	l := c.model.LineByCode[code]
	if l == nil {
		return nil
	}
	stops := obj{}
	patterns := []obj{}
	for _, rc := range l.Routes {
		r := c.model.Routes[rc]
		for _, s := range r.Stops {
			stops[c.lid(s)] = c.v2StopLocked(s)
		}
		patterns = append(patterns, obj{"id": c.lid(r.Code), "headsign": r.Name, "direction": r.Dir, "stops": c.lids(r.Stops),
			"shape": shape5(r.Shape)})
	}
	return obj{"line": c.v2LineLocked(code), "patterns": patterns, "stops": stops, "sources": c.sourcesLocked()}
}

func (c *City) v2LineDetail(id string) obj {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.v2LineDetailLocked(c.unNs(id))
}

func (c *City) ensureCatalogCacheLocked(gen uint64, warm bool) *catalogCache {
	if c.cat == nil || c.cat.gen != gen {
		c.cat = &catalogCache{
			gen:        gen,
			warm:       warm,
			staticLine: map[string]*encoded{},
			v2Line:     map[string]*encoded{},
		}
	}
	return c.cat
}

func (c *City) staticLinesEncoded() (*encoded, error) {
	gen := c.catalogGen.Load()
	c.catMu.RLock()
	if c.cat != nil && c.cat.gen == gen && c.cat.staticLines != nil {
		e := c.cat.staticLines
		c.catMu.RUnlock()
		return e, nil
	}
	c.catMu.RUnlock()

	c.mu.Lock()
	gen = c.catalogGen.Load()
	warm := c.model != nil && c.boarded
	body := c.staticLinesLocked()
	c.mu.Unlock()

	enc, err := encodeCatalog(body)
	if err != nil {
		return nil, err
	}
	c.catMu.Lock()
	if c.catalogGen.Load() == gen {
		c.ensureCatalogCacheLocked(gen, warm).staticLines = enc
	}
	c.catMu.Unlock()
	return enc, nil
}

func (c *City) staticLineEncoded(code string) (*encoded, error) {
	gen := c.catalogGen.Load()
	c.catMu.RLock()
	if c.cat != nil && c.cat.gen == gen {
		if e := c.cat.staticLine[code]; e != nil {
			c.catMu.RUnlock()
			return e, nil
		}
	}
	c.catMu.RUnlock()

	c.mu.Lock()
	gen = c.catalogGen.Load()
	warm := c.model != nil && c.boarded
	body := c.staticLineLocked(code)
	c.mu.Unlock()
	if body == nil {
		return nil, nil
	}

	enc, err := encodeCatalog(body)
	if err != nil {
		return nil, err
	}
	c.catMu.Lock()
	if c.catalogGen.Load() == gen {
		c.ensureCatalogCacheLocked(gen, warm).staticLine[code] = enc
	}
	c.catMu.Unlock()
	return enc, nil
}

func (c *City) v2LinesEncoded() (*encoded, bool, error) {
	gen := c.catalogGen.Load()
	c.catMu.RLock()
	if c.cat != nil && c.cat.gen == gen && c.cat.v2Lines != nil {
		e, warm := c.cat.v2Lines, c.cat.warm
		c.catMu.RUnlock()
		return e, warm, nil
	}
	c.catMu.RUnlock()

	c.mu.Lock()
	gen = c.catalogGen.Load()
	warm := c.model != nil && c.boarded
	body := c.v2LinesLocked()
	c.mu.Unlock()

	enc, err := encodeCatalog(body)
	if err != nil {
		return nil, false, err
	}
	c.catMu.Lock()
	if c.catalogGen.Load() == gen {
		c.ensureCatalogCacheLocked(gen, warm).v2Lines = enc
	}
	c.catMu.Unlock()
	return enc, warm, nil
}

func (c *City) v2StopsEncoded() (*encoded, bool, error) {
	gen := c.catalogGen.Load()
	c.catMu.RLock()
	if c.cat != nil && c.cat.gen == gen && c.cat.v2Stops != nil {
		e, warm := c.cat.v2Stops, c.cat.warm
		c.catMu.RUnlock()
		return e, warm, nil
	}
	c.catMu.RUnlock()

	c.mu.Lock()
	gen = c.catalogGen.Load()
	warm := c.model != nil && c.boarded
	body := c.v2StopsLocked()
	c.mu.Unlock()

	enc, err := encodeCatalog(body)
	if err != nil {
		return nil, false, err
	}
	c.catMu.Lock()
	if c.catalogGen.Load() == gen {
		c.ensureCatalogCacheLocked(gen, warm).v2Stops = enc
	}
	c.catMu.Unlock()
	return enc, warm, nil
}

func (c *City) v2LineDetailEncoded(id string) (*encoded, bool, error) {
	code := c.unNs(id)
	gen := c.catalogGen.Load()
	c.catMu.RLock()
	if c.cat != nil && c.cat.gen == gen {
		if e := c.cat.v2Line[code]; e != nil {
			warm := c.cat.warm
			c.catMu.RUnlock()
			return e, warm, nil
		}
	}
	c.catMu.RUnlock()

	c.mu.Lock()
	gen = c.catalogGen.Load()
	warm := c.model != nil && c.boarded
	body := c.v2LineDetailLocked(code)
	c.mu.Unlock()
	if body == nil {
		return nil, false, nil
	}

	enc, err := encodeCatalog(body)
	if err != nil {
		return nil, false, err
	}
	c.catMu.Lock()
	if c.catalogGen.Load() == gen {
		c.ensureCatalogCacheLocked(gen, warm).v2Line[code] = enc
	}
	c.catMu.Unlock()
	return enc, warm, nil
}

func (c *City) serveStaticLines(w http.ResponseWriter, r *http.Request) {
	e, err := c.staticLinesEncoded()
	if err != nil {
		writeErr(w, "internal", http.StatusInternalServerError)
		return
	}
	serveEncoded(w, r, e, 3600, true)
}

func (c *City) serveStaticLine(w http.ResponseWriter, r *http.Request, code string) {
	e, err := c.staticLineEncoded(code)
	if err != nil {
		writeErr(w, "internal", http.StatusInternalServerError)
		return
	}
	if e == nil {
		writeErr(w, "unknown_line", http.StatusNotFound)
		return
	}
	serveEncoded(w, r, e, 3600, true)
}

func (c *City) serveV2Lines(w http.ResponseWriter, r *http.Request) {
	e, warm, err := c.v2LinesEncoded()
	if err != nil {
		writeErr(w, "internal", http.StatusInternalServerError)
		return
	}
	maxAge := 5
	if warm {
		maxAge = 3600
	}
	serveEncoded(w, r, e, maxAge, warm)
}

func (c *City) serveV2Stops(w http.ResponseWriter, r *http.Request) {
	e, warm, err := c.v2StopsEncoded()
	if err != nil {
		writeErr(w, "internal", http.StatusInternalServerError)
		return
	}
	maxAge := 5
	if warm {
		maxAge = 3600
	}
	serveEncoded(w, r, e, maxAge, warm)
}

func (c *City) serveV2LineDetail(w http.ResponseWriter, r *http.Request, id string) {
	e, warm, err := c.v2LineDetailEncoded(id)
	if err != nil {
		writeErr(w, "internal", http.StatusInternalServerError)
		return
	}
	if e == nil {
		writeErr(w, "unknown_line", http.StatusNotFound)
		return
	}
	maxAge := 5
	if warm {
		maxAge = 3600
	}
	serveEncoded(w, r, e, maxAge, warm)
}

type tileOverviewVehicle struct {
	Line       string   `json:"line"`
	ID         string   `json:"id"`
	Lat        float64  `json:"lat"`
	Lon        float64  `json:"lon"`
	Bearing    *float64 `json:"bearing"`
	PositionAt int64    `json:"position_at"`
	Variant    string   `json:"variant"`
	DelayS     *int     `json:"delay_s"`
	Speed      *float64 `json:"speed"`
}

type tileDetailVehicle struct {
	Line       string   `json:"line"`
	ID         string   `json:"id"`
	Lat        float64  `json:"lat"`
	Lon        float64  `json:"lon"`
	Bearing    *float64 `json:"bearing"`
	PositionAt int64    `json:"position_at"`
	Variant    string   `json:"variant"`
	DelayS     *int     `json:"delay_s"`
	Speed      *float64 `json:"speed"`
	Path       []LL     `json:"path"`
	PathBeyond []LL     `json:"path_beyond"`
	PathStops  []int    `json:"path_stops"`
	PathSpeeds *int     `json:"path_speeds"`
}

type tileResp[T any] struct {
	UpdatedAt    int64 `json:"updated_at"`
	NextUpdateAt int64 `json:"next_update_at"`
	Vehicles     []T   `json:"vehicles"`
}

// tileSnapshot returns the current lazy per-city tile snapshot, rebuilding it at most once per
// tileSnapshotTTL (or after a City.install model reload). Concurrent tile requests serialize on
// tileMu during a rebuild and then share the pre-encoded z9/z13 tiles.
func (c *City) tileSnapshot() (*tileSnapshot, error) {
	c.tileMu.Lock()
	defer c.tileMu.Unlock()
	now := c.now()
	gen := c.modelGen.Load()
	if s := c.tileSnap; s != nil && s.gen == gen && now.Sub(s.built) < tileSnapshotTTL && !now.Before(s.built) {
		return s, nil
	}

	nowUnix := now.Unix()
	c.mu.Lock()
	gen = c.modelGen.Load()
	var placed []Placed
	if c.live != nil {
		placed = c.live.placed(nowUnix, "")
	}
	c.mu.Unlock()

	sort.Slice(placed, func(i, j int) bool {
		if placed[i].Route.Line != placed[j].Route.Line {
			return placed[i].Route.Line < placed[j].Route.Line
		}
		return placed[i].S.ID < placed[j].S.ID
	})

	detail := make(map[tileKey][]tileDetailVehicle)
	overview := make(map[tileKey][]tileOverviewVehicle)
	for i := range placed {
		p := &placed[i]
		m := motion(p)
		tx, ty := tileOf(p.Lat, p.Lon, 13)
		k13 := tileKey{z: 13, x: tx, y: ty}
		detail[k13] = append(detail[k13], tileDetailVehicle{
			Line: p.Route.Line, ID: p.S.ID, Lat: p.Lat, Lon: p.Lon, Bearing: p.Bearing,
			PositionAt: p.At, Variant: p.Route.Code, Speed: m.Speed,
			Path: m.Path, PathBeyond: m.PathBeyond, PathStops: m.PathStops,
		})

		ox, oy := tileOf(p.Lat, p.Lon, 9)
		k9 := tileKey{z: 9, x: ox, y: oy}
		overview[k9] = append(overview[k9], tileOverviewVehicle{
			Line: p.Route.Line, ID: p.S.ID, Lat: p.Lat, Lon: p.Lon, Bearing: p.Bearing,
			PositionAt: p.At, Variant: p.Route.Code, Speed: p.S.Speed,
		})
	}

	zw := gzipPool.Get().(*gzip.Writer)
	defer gzipPool.Put(zw)

	nextUpdate := nowUnix + 10
	tiles := make(map[tileKey]*encoded, len(detail)+len(overview))
	var err error
	for k, vs := range detail {
		tiles[k], err = encode(zw, tileResp[tileDetailVehicle]{UpdatedAt: nowUnix, NextUpdateAt: nextUpdate, Vehicles: vs})
		if err != nil {
			return nil, err
		}
	}
	for k, vs := range overview {
		tiles[k], err = encode(zw, tileResp[tileOverviewVehicle]{UpdatedAt: nowUnix, NextUpdateAt: nextUpdate, Vehicles: vs})
		if err != nil {
			return nil, err
		}
	}
	empty, err := encode(zw, tileResp[tileOverviewVehicle]{UpdatedAt: nowUnix, NextUpdateAt: nextUpdate, Vehicles: []tileOverviewVehicle{}})
	if err != nil {
		return nil, err
	}

	s := &tileSnapshot{built: now, gen: gen, tiles: tiles, empty: empty}
	if c.modelGen.Load() == gen {
		c.tileSnap = s
	}
	return s, nil
}

func (c *City) serveTile(w http.ResponseWriter, r *http.Request, z, x, y int) {
	s, err := c.tileSnapshot()
	if err != nil {
		writeErr(w, "internal", http.StatusInternalServerError)
		return
	}
	e := s.tiles[tileKey{z: z, x: x, y: y}]
	if e == nil {
		e = s.empty
	}
	serveEncoded(w, r, e, 5, true)
}

func (c *City) v2LineVehicles(id string) obj {
	c.mu.Lock()
	defer c.mu.Unlock()
	code := c.unNs(id)
	if c.model.LineByCode[code] == nil {
		return nil
	}
	now := c.unix()
	c.watchLocked(code)
	vs := []obj{}
	for _, p := range c.live.placed(now, code) {
		vs = append(vs, c.v2Vehicle(p))
	}
	return obj{"line": c.lid(code), "updated_at": now, "next_update_at": now + 10, "vehicles": vs, "sources": c.sourcesLocked()}
}

func (c *City) v1Line(code string) obj {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.model.LineByCode[code] == nil {
		return nil
	}
	now := c.unix()
	c.watchLocked(code)
	vs := []obj{}
	for _, p := range c.live.placed(now, code) {
		o := v1Vehicle(p, true)
		var tripID, label any
		guess := false
		if t, _, l := c.runOfRoute(p.Route, p.S); t != nil {
			tripID, label, guess = t.ID, l, guessed(p.S)
		} else if l != "" {
			label = l
		}
		o["route_code"], o["trip_id"], o["trip_label"], o["next_stop_id"] = p.Route.Code, tripID, label, p.Route.Stops[p.NextIdx]
		o["trip_guess"] = guess
		vs = append(vs, o)
	}
	return obj{"line": code, "updated_at": now, "next_update_at": now + 10, "vehicles": vs}
}

func (c *City) tile(z, x, y int) obj {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.unix()
	vs := []obj{}
	if c.live != nil {
		for _, p := range c.live.placed(now, "") {
			if tx, ty := tileOf(p.Lat, p.Lon, z); tx == x && ty == y {
				vs = append(vs, v1Vehicle(p, z >= 13))
			}
		}
	}
	return obj{"updated_at": now, "next_update_at": now + 10, "vehicles": vs}
}

func (c *City) hasStop(code string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.model.Stops[code] != nil
}

// arrivalsLocked: the stop's arrivals; with no board to show, the tracked buses are estimated.
func (c *City) arrivalsLocked(code string, b *Board, now int64) []Arrival {
	var placed []Placed
	if b == nil && c.live != nil {
		placed = c.live.placed(now, "")
	}
	return stopArrivals(c.model, code, b, placed, now)
}

func (c *City) v1StopBoard(code string) obj {
	if !c.hasStop(code) {
		return nil
	}
	b, refreshing := c.freshBoard(code)
	c.mu.Lock()
	defer c.mu.Unlock()
	s, now := c.model.Stops[code], c.unix()
	if s == nil { // a daily reload took the stop out while the board was read
		return nil
	}
	arr := []obj{}
	for _, a := range c.arrivalsLocked(code, b, now) {
		src := "schedule"
		if a.Live {
			src = "live"
		}
		var trip any
		if a.Trip != "" {
			trip = a.Trip
		}
		arr = append(arr, obj{"line": a.Line, "headsign": a.Headsign, "variant": a.Route, "vehicle": a.Vehicle, "eta_s": a.At - now,
			"at": a.At, "delay_s": 0, "position_at": a.Seen, "source": src, "estimate": a.Estimate, "trip_id": trip, "scheduled": a.Scheduled,
			"stops_away": nil, "distance_m": nil})
	}
	return obj{"stop": obj{"id": code, "name": s.Name, "lat": s.Lat, "lon": s.Lon}, "lines": s.Lines, "usual": []any{},
		"updated_at": now, "refreshing": refreshing, "arrivals": arr}
}

func (c *City) v2StopBoard(id string) obj {
	code := c.unNs(id)
	if !c.hasStop(code) {
		return nil
	}
	b, refreshing := c.freshBoard(code)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.model.Stops[code] == nil { // a daily reload took the stop out while the board was read
		return nil
	}
	now := c.unix()
	date := athensClock(now).Date
	lines := []obj{}
	for _, l := range c.model.Stops[code].Lines {
		lines = append(lines, c.v2LineLocked(l))
	}
	arr := []obj{}
	for _, a := range c.arrivalsLocked(code, b, now) {
		src, status := "timetable", "scheduled"
		if a.Live {
			src, status = "live", "running"
		}
		var run, vehicle any
		if a.Trip != "" {
			d := a.Date
			if d == "" {
				d = date
			}
			run = c.Conf.ID + ":run:" + a.Trip + ":" + d
		}
		if a.Vehicle != "" {
			vehicle = c.lid(a.Vehicle)
		}
		arr = append(arr, obj{"line": c.lid(a.Line), "stop": c.lid(code), "headsign": a.Headsign, "at": a.At, "scheduled_at": a.Scheduled,
			"delay_s": nil, "source": src, "estimate": a.Estimate, "run": run, "vehicle": vehicle, "vehicle_label": nil, "platform": nil, "status": status})
	}
	return obj{"stop": c.v2StopLocked(code), "lines": lines, "usual": []any{}, "updated_at": now, "refreshing": refreshing,
		"sources": c.sourcesLocked(), "arrivals": arr}
}

var runRe = regexp.MustCompile(`^([a-z]+):run:([^:]+):(\d{4})-(\d{2})-(\d{2})$`)

func (c *City) v2Run(id string) obj {
	m := runRe.FindStringSubmatch(id)
	if m == nil || m[1] != c.Conf.ID {
		return nil
	}
	day, err := time.ParseInLocation("2006-01-02", m[3]+"-"+m[4]+"-"+m[5], athensLoc)
	if err != nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.unix()
	// The service day of the run: yesterday, today or tomorrow (its times may pass 24:00).
	clock := athensClock(day.Add(12 * time.Hour).Unix())
	if d := clock.Midnight - athensClock(now).Midnight; d > 90000 || d < -90000 {
		return nil
	}
	codes := make([]string, 0, len(c.model.Routes))
	for k := range c.model.Routes {
		codes = append(codes, k)
	}
	sort.Strings(codes)
	for _, rc := range codes {
		r := c.model.Routes[rc]
		for _, t := range r.Trips {
			if t.ID != m[2] || t.Day != clock.Day {
				continue
			}
			stops := []obj{}
			for i, s := range r.Stops {
				if t.Times[i] == NoTime {
					continue
				}
				at := clock.Midnight + int64(t.Times[i])
				stops = append(stops, obj{"stop": c.lid(s), "scheduled_at": at, "at": at, "delay_s": nil, "source": "timetable",
					"platform": nil, "passed": at < now-60})
			}
			// running: a bus was counted on this run, it is the run's trip, and it is fresh.
			var vehicle any
			status := "scheduled"
			first := firstTime(t)
			if rep := tripOf(r, clock.Day, first); rep != nil && rep.ID == t.ID {
				if rs := c.runs.seen(clock.Date, r.Code, first); rs != nil && now-rs.Last <= MaxAge {
					vehicle, status = c.lid(rs.Veh), "running"
				}
			}
			return obj{"run": obj{"id": id, "line": c.lid(r.Line), "headsign": r.Name, "pattern": c.lid(r.Code), "vehicle": vehicle,
				"vehicle_label": nil, "status": status, "stops": stops}, "sources": c.sourcesLocked()}
		}
	}
	return nil
}

func (c *City) schedule(code string) (obj, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	l := c.model.LineByCode[code]
	if l == nil {
		return nil, 0
	}
	now := c.unix()
	clock := athensClock(now)
	// The cache: a minute, less while a run is live (its mark ends MaxAge after the last sighting)
	// and never past midnight (the next day is another timetable).
	maxAge := 60
	if left := int(86400 - clock.Sec); left < maxAge {
		maxAge = max(0, left)
	}
	dirs := []obj{}
	for _, d := range []int{0, 1} {
		var routes []*Route
		for _, rc := range l.Routes {
			if r := c.model.Routes[rc]; r.Dir == d {
				routes = append(routes, r)
			}
		}
		if len(routes) == 0 {
			continue
		}
		type dep struct {
			s    int
			trip string
			code string
		}
		var deps []dep
		count := map[string]int{}
		for _, r := range routes {
			count[r.Name]++
			for _, t := range r.Trips {
				if t.Day != clock.Day {
					continue
				}
				for _, x := range t.Times {
					if x != NoTime {
						deps = append(deps, dep{x, t.ID, r.Code})
						break
					}
				}
			}
		}
		sort.SliceStable(deps, func(i, j int) bool { return deps[i].s < deps[j].s })
		out := []obj{}
		for _, x := range deps {
			o := obj{"t": hhmm(x.s), "trip": x.trip}
			// seen: a bus was counted on this run, and this trip is the one the run names (two
			// trips at one time: only the first gets the mark).
			r := c.model.Routes[x.code]
			if run := c.runs.seen(clock.Date, x.code, x.s); run != nil && r != nil {
				if t := tripOf(r, clock.Day, x.s); t != nil && t.ID == x.trip {
					o["seen"] = true
					if now-run.Last <= MaxAge {
						o["live"] = true
						maxAge = min(maxAge, int(max(MaxAge-(now-run.Last), 0)))
					}
				}
			}
			out = append(out, o)
		}
		// The headsign of the most routes (the first one on a tie).
		headsign, best := "", 0
		for _, r := range routes {
			if count[r.Name] > best {
				headsign, best = r.Name, count[r.Name]
			}
		}
		dirs = append(dirs, obj{"direction": d, "headsign": headsign, "departures": out})
	}
	return obj{"line": code, "date": clock.Date, "expired": false, "source": "citybus", "directions": dirs}, maxAge
}

func (c *City) debug() obj {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.unix()
	o := obj{"city": c.Conf, "built_at": nil, "lines": 0, "stops": 0, "routes": 0, "probes": len(c.probes),
		"gap_ms": c.up.pacer().gapNow().Milliseconds(), "last_cycle": c.lastCycle, "queued": c.up.pacer().queued()}
	checks := 0
	for _, p := range c.checkProbes {
		checks += len(p)
	}
	o["check_probes"] = checks
	skipped := []string{}
	for l := range c.skipped {
		skipped = append(skipped, l)
	}
	sort.Strings(skipped)
	o["skipped_lines"] = skipped
	watched := []string{}
	for l := range c.watched {
		watched = append(watched, l)
	}
	sort.Strings(watched)
	o["watched"] = watched
	if c.model != nil {
		o["built_at"], o["lines"], o["stops"], o["routes"] = c.model.BuiltAt, len(c.model.Lines), len(c.model.Stops), len(c.model.Routes)
	}
	var placed []Placed
	if c.live != nil {
		placed = c.live.placed(now, "")
	}
	gps, est := 0, 0
	var oldest any
	var old int64 = -1
	for _, p := range placed {
		if p.Kind == "gps" {
			gps++
		} else {
			est++
		}
		old = max(old, now-p.S.Seen)
	}
	if old >= 0 {
		oldest = old
	}
	o["buses"], o["gps"], o["estimate"], o["oldest_s"] = len(placed), gps, est, oldest
	if cl, ok := c.up.(*client); ok {
		o["upstream"] = cl.statsNow()
	}
	return o
}
