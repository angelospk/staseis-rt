package citybus

import (
	"context"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/motis"
	"github.com/angelospk/athens-transit-rt/internal/plan"
)

// GET /{city}/v2/plan (docs/CONTRACT.md §9), planned by MOTIS only: the route exists when
// --motis-url is set. The city's own /v2 builders give the lines and stops of the legs.

const (
	planSlots   = 4    // plans running at once; another gets 429 busy
	planAreaPad = 0.02 // degrees around the stops of the city that a point may lie in
	planMaxAge  = 60
	planDownAge = 5
)

// planNoon is the noon of the service day (03:00 to 03:00 Athens time) that holds now.
func planNoon(now time.Time) time.Time {
	l := now.In(athensLoc)
	noon := time.Date(l.Year(), l.Month(), l.Day(), 12, 0, 0, 0, athensLoc)
	if start, _ := planBounds(noon); now.Before(start) {
		noon = noon.AddDate(0, 0, -1)
	}
	return noon
}

// planBounds are the first and the last instants (exclusive) of the service day of noon.
func planBounds(noon time.Time) (time.Time, time.Time) {
	start := time.Date(noon.Year(), noon.Month(), noon.Day(), 3, 0, 0, 0, athensLoc)
	next := noon.AddDate(0, 0, 1)
	return start, time.Date(next.Year(), next.Month(), next.Day(), 3, 0, 0, 0, athensLoc)
}

func parsePlanPoint(s string) (plan.LatLon, bool) {
	la, lo, ok := strings.Cut(s, ",")
	if !ok {
		return plan.LatLon{}, false
	}
	lat, err1 := strconv.ParseFloat(la, 64)
	lon, err2 := strconv.ParseFloat(lo, 64)
	if err1 != nil || err2 != nil || math.IsNaN(lat) || math.IsNaN(lon) || math.Abs(lat) > 90 || math.Abs(lon) > 180 {
		return plan.LatLon{}, false
	}
	return plan.LatLon{Lat: lat, Lon: lon}, true
}

func planError(w http.ResponseWriter, code string) {
	writeJSON(w, obj{"error": code}, http.StatusBadRequest, 5)
}

// inPlanArea: p is inside the bounding box of the city's stops, padded by planAreaPad.
func (c *City) inPlanArea(p plan.LatLon) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	south, north, west, east := math.Inf(1), math.Inf(-1), math.Inf(1), math.Inf(-1)
	for _, s := range c.model.Stops {
		south, north = math.Min(south, s.Lat), math.Max(north, s.Lat)
		west, east = math.Min(west, s.Lon), math.Max(east, s.Lon)
	}
	return p.Lat >= south-planAreaPad && p.Lat <= north+planAreaPad && p.Lon >= west-planAreaPad && p.Lon <= east+planAreaPad
}

func (c *City) v2Plan(w http.ResponseWriter, r *http.Request) {
	now := c.now()
	q := r.URL.Query()
	from, ok := parsePlanPoint(q.Get("from"))
	if !ok {
		planError(w, "bad_from")
		return
	}
	to, ok := parsePlanPoint(q.Get("to"))
	if !ok {
		planError(w, "bad_to")
		return
	}
	noon := planNoon(now)
	start, end := planBounds(noon)
	after := now.Unix()
	if s := q.Get("after"); s != "" {
		v, err := strconv.ParseInt(s, 10, 64)
		if err != nil || v >= end.Unix() || v < start.Unix() && v < now.Add(-time.Hour).Unix() {
			planError(w, "bad_after")
			return
		}
		after = v
	}
	n := 3
	if s := q.Get("n"); s != "" {
		v, err := strconv.Atoi(s)
		if err != nil || v < 1 || v > plan.MaxN {
			planError(w, "bad_n")
			return
		}
		n = v
	}
	last := q.Get("last") == "true" || q.Get("last") == "1"
	modes, ok := plan.ParseModes(q.Get("modes"))
	if !ok {
		planError(w, "bad_modes")
		return
	}
	if !c.ready() {
		// No model, no area yet: the §9 shape with no options, cached briefly.
		c.mu.Lock()
		src := c.sourcesLocked()
		c.mu.Unlock()
		writeJSON(w, obj{"service_day": noon.Format(time.DateOnly), "from": obj{"lat": from.Lat, "lon": from.Lon},
			"to": obj{"lat": to.Lat, "lon": to.Lon}, "after": after, "last": last, "planner": "motis",
			"itineraries": []plan.Itinerary{}, "walk_only": plan.Walk(from, to), "lines": obj{}, "stops": obj{},
			"sources": src}, http.StatusOK, planDownAge)
		return
	}
	if !c.inPlanArea(from) || !c.inPlanArea(to) {
		planError(w, "outside_area")
		return
	}
	select {
	case c.planSem <- struct{}{}:
		defer func() { <-c.planSem }()
	default:
		w.Header().Set("Retry-After", "2")
		writeJSON(w, obj{"error": "busy"}, http.StatusTooManyRequests, 0)
		return
	}
	timeout := c.motisTimeout
	if timeout <= 0 {
		timeout = motis.DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	its, err := c.motis.Itineraries(ctx, from, to, after, last, n, end, motis.Options{Modes: modes})
	cancel()
	if its == nil {
		its = []plan.Itinerary{}
	}
	lines, stops := obj{}, obj{}
	c.mu.Lock()
	src := c.sourcesLocked()
	maxAge := planMaxAge
	if c.model == nil || !c.boarded {
		maxAge = planDownAge
	}
	for _, it := range its {
		for _, l := range it.Legs {
			if l.Kind == plan.KindRide {
				if code := c.unNs(l.Line); c.model.LineByCode[code] != nil && l.Line == c.lid(code) {
					lines[l.Line] = c.v2LineLocked(code)
				}
			}
			for _, p := range []plan.Place{l.From, l.To} {
				if p.Stop == nil {
					continue
				}
				if code := c.unNs(*p.Stop); c.model.Stops[code] != nil && *p.Stop == c.lid(code) {
					stops[*p.Stop] = c.v2StopLocked(code)
				}
			}
		}
	}
	c.mu.Unlock()
	if err != nil {
		c.log.Warn("plan: motis down", "err", err.Error())
		src = append(src, obj{"id": "motis", "state": "down"})
		maxAge = planDownAge
	}
	writeJSON(w, obj{"service_day": noon.Format(time.DateOnly), "from": obj{"lat": from.Lat, "lon": from.Lon},
		"to": obj{"lat": to.Lat, "lon": to.Lon}, "after": after, "last": last, "planner": "motis", "itineraries": its,
		"walk_only": plan.Walk(from, to), "lines": lines, "stops": stops, "sources": src}, http.StatusOK, maxAge)
}
