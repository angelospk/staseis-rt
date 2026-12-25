// Package motis plans trips with MOTIS 2, a self-hosted multimodal router (HTTP API /api/v6/plan),
// and maps its answer to the itineraries of /v2/plan (docs/CONTRACT.md §9). MOTIS reads our GTFS
// export: its trip_id is our Run id, its stop_id our Stop id, its route_id our Line id, each
// prefixed with the dataset tag.
package motis

import (
	"math"
	"sort"
	"strings"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/model"
	"github.com/angelospk/athens-transit-rt/internal/plan"
)

// DebugOutput is the subset of MOTIS's debugOutput used to detect unsnapped endpoints (staseis-rt#221).
type DebugOutput struct {
	StartOffsets *int `json:"n_start_offsets"`
	DestOffsets  *int `json:"n_dest_offsets"`
}

// Response is the subset of a v6 plan answer that Map reads.
type Response struct {
	From        Place       `json:"from"`
	To          Place       `json:"to"`
	Direct      []Itinerary `json:"direct"`
	Itineraries []Itinerary `json:"itineraries"`
	DebugOutput DebugOutput `json:"debugOutput"`
}

// unsnapped reports whether MOTIS matched zero walkable street offsets for the query's from and/or
// to endpoint. Under arriveBy=true, MOTIS searches backwards and swaps start/dest in debugOutput.
func (r *Response) unsnapped(arriveBy bool) (from, to bool) {
	if r == nil {
		return false, false
	}
	startZero := r.DebugOutput.StartOffsets != nil && *r.DebugOutput.StartOffsets == 0
	destZero := r.DebugOutput.DestOffsets != nil && *r.DebugOutput.DestOffsets == 0
	if arriveBy {
		return destZero, startZero
	}
	return startZero, destZero
}

// Itinerary is one MOTIS option. Times are RFC3339.
type Itinerary struct {
	Duration  int    `json:"duration"`
	StartTime string `json:"startTime"`
	EndTime   string `json:"endTime"`
	Transfers int    `json:"transfers"`
	Legs      []Leg  `json:"legs"`
}

// Leg is a walk (mode WALK) or a ride of any other mode.
type Leg struct {
	Mode              string     `json:"mode"`
	From              Place      `json:"from"`
	To                Place      `json:"to"`
	StartTime         string     `json:"startTime"`
	EndTime           string     `json:"endTime"`
	Distance          float64    `json:"distance"`
	Headsign          string     `json:"headsign"`
	TripID            string     `json:"tripId"`
	RouteID           string     `json:"routeId"`
	RouteType         int        `json:"routeType"`
	IntermediateStops []Place    `json:"intermediateStops"`
	LegGeometry       Polyline   `json:"legGeometry"`
	Steps             []StepJSON `json:"steps"`
}

// Place is a leg end: a stop (StopID set) or a query point.
type Place struct {
	Name   string  `json:"name"`
	StopID string  `json:"stopId"`
	Lat    float64 `json:"lat"`
	Lon    float64 `json:"lon"`
}

// Polyline is a Google-encoded polyline; Precision is the number of decimals (6 for MOTIS).
type Polyline struct {
	Points    string `json:"points"`
	Precision int    `json:"precision"`
	Length    int    `json:"length"`
}

// StepJSON is one street step of a walk.
type StepJSON struct {
	RelativeDirection string   `json:"relativeDirection"`
	StreetName        string   `json:"streetName"`
	Distance          float64  `json:"distance"`
	Polyline          Polyline `json:"polyline"`
}

// StripTag removes the dataset tag MOTIS puts before every id: "her_her:0114" is "her:0114". Tags
// never contain "_"; an id without one stays as it is.
func StripTag(id string) string {
	if _, rest, ok := strings.Cut(id, "_"); ok {
		return rest
	}
	return id
}

// RunOf is the Run id in a MOTIS trip id "<YYYYMMDD>_<HH:MM>_<tag>_<trip_id>"; "" when malformed.
func RunOf(tripID string) string {
	parts := strings.SplitN(tripID, "_", 4)
	if len(parts) != 4 {
		return ""
	}
	return parts[3]
}

// Decode reads a Google-encoded polyline with the given number of decimals (6 when 0) into
// [lat, lon] points; a truncated string gives the points read so far.
func (p Polyline) Decode() [][2]float64 {
	prec := p.Precision
	if prec <= 0 {
		prec = 6
	}
	scale := math.Pow10(prec)
	var out [][2]float64
	var lat, lon int64
	s := p.Points
	next := func(i int) (int64, int, bool) {
		var v int64
		var shift uint
		for ; i < len(s); i++ {
			c := int64(s[i]) - 63
			v |= (c & 0x1f) << shift
			shift += 5
			if c < 0x20 {
				if v&1 != 0 {
					v = ^(v >> 1)
				} else {
					v >>= 1
				}
				return v, i + 1, true
			}
		}
		return 0, i, false
	}
	for i := 0; i < len(s); {
		dlat, j, ok := next(i)
		if !ok {
			break
		}
		dlon, j, ok := next(j)
		if !ok {
			break
		}
		i = j
		lat += dlat
		lon += dlon
		out = append(out, [2]float64{float64(lat) / scale, float64(lon) / scale})
	}
	return out
}

func round5(v float64) float64 { return math.Round(v*1e5) / 1e5 }

// Options tunes Map.
type Options struct {
	// Access gives the seconds it takes to enter and to leave a metro station by its Stop id
	// (the walk to the platform), ok false when unknown. nil: no metro times.
	Access func(stopID string) (enterS, exitS int, ok bool)
	Modes  []string // the rider's modes (plan.Allows); empty: all
}

func placeOf(p Place) plan.Place {
	out := plan.Place{Lat: round5(p.Lat), Lon: round5(p.Lon)}
	if p.StopID != "" {
		s := StripTag(p.StopID)
		out.Stop = &s
	}
	return out
}

func modeOf(routeType int) string {
	switch routeType {
	case 11:
		return model.Trolley
	case 1:
		return model.Metro
	case 0:
		return model.Tram
	case 2:
		return model.Suburban
	}
	return model.Bus
}

func unixOf(s string) (int64, bool) {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return 0, false
	}
	return t.Unix(), true
}

func points5(pl Polyline) [][2]float64 {
	pts := pl.Decode()
	for i, p := range pts {
		pts[i] = [2]float64{round5(p[0]), round5(p[1])}
	}
	return pts
}

// walkShape is the street path of a walk with its first and last point on the leg's places.
func walkShape(pl Polyline, from, to plan.Place) [][2]float64 {
	a, b := [2]float64{from.Lat, from.Lon}, [2]float64{to.Lat, to.Lon}
	pts := points5(pl)
	if len(pts) < 2 {
		return [][2]float64{a, b}
	}
	pts[0], pts[len(pts)-1] = a, b
	return pts
}

func rideShape(pl Polyline, from, to plan.Place) [][2]float64 {
	pts := points5(pl)
	if len(pts) < 2 {
		return [][2]float64{{from.Lat, from.Lon}, {to.Lat, to.Lon}}
	}
	return pts
}

// zeroWalk is a walk of 0 m on one place at one instant.
func zeroWalk(at plan.Place, t int64) plan.Leg {
	return plan.Leg{Kind: plan.KindWalk, From: at, To: at, DepartAt: t, ArriveAt: t,
		Shape: [][2]float64{{at.Lat, at.Lon}, {at.Lat, at.Lon}}}
}

// Map turns the itineraries of a MOTIS answer into §9 itineraries (never nil). An itinerary
// with no ride, or with an unreadable time, is left out.
func Map(r *Response, o Options) []plan.Itinerary {
	out := []plan.Itinerary{}
	if r == nil {
		return out
	}
	for i := range r.Itineraries {
		if it, ok := mapItinerary(&r.Itineraries[i], o); ok {
			out = append(out, it)
		}
	}
	return out
}

func mapItinerary(m *Itinerary, o Options) (plan.Itinerary, bool) {
	var legs []plan.Leg
	for i := range m.Legs {
		l := &m.Legs[i]
		dep, ok1 := unixOf(l.StartTime)
		arr, ok2 := unixOf(l.EndTime)
		if !ok1 || !ok2 {
			return plan.Itinerary{}, false
		}
		from, to := placeOf(l.From), placeOf(l.To)
		last := len(legs) - 1
		if l.Mode == "WALK" {
			w := plan.Leg{Kind: plan.KindWalk, From: from, To: to, DepartAt: dep, ArriveAt: arr,
				DistanceM: int(math.Round(l.Distance)), Shape: walkShape(l.LegGeometry, from, to)}
			for _, s := range l.Steps {
				st := plan.Step{Turn: strings.ToLower(s.RelativeDirection), Street: s.StreetName,
					DistanceM: int(math.Round(s.Distance))}
				if pts := points5(s.Polyline); len(pts) > 0 {
					st.Lat, st.Lon = pts[0][0], pts[0][1]
				}
				w.Steps = append(w.Steps, st)
			}
			if last >= 0 && legs[last].Kind == plan.KindWalk { // two walks in a row: one walk
				p := &legs[last]
				p.To, p.ArriveAt, p.DistanceM = to, arr, p.DistanceM+w.DistanceM
				p.Shape = append(p.Shape, w.Shape...)
				p.Steps = append(p.Steps, w.Steps...)
				continue
			}
			legs = append(legs, w)
			continue
		}
		if last < 0 {
			legs = append(legs, zeroWalk(from, dep))
		} else if legs[last].Kind == plan.KindRide {
			legs = append(legs, zeroWalk(legs[last].To, legs[last].ArriveAt))
		}
		legs = append(legs, plan.Leg{Kind: plan.KindRide, From: from, To: to, DepartAt: dep, ArriveAt: arr,
			Line: StripTag(l.RouteID), Mode: modeOf(l.RouteType), Headsign: l.Headsign, Run: RunOf(l.TripID),
			Hops: len(l.IntermediateStops) + 1, Shape: rideShape(l.LegGeometry, from, to)})
	}
	rides := 0
	for _, l := range legs {
		if l.Kind == plan.KindRide {
			rides++
		}
	}
	if rides == 0 {
		return plan.Itinerary{}, false
	}
	if l := legs[len(legs)-1]; l.Kind == plan.KindRide {
		legs = append(legs, zeroWalk(l.To, l.ArriveAt))
	}
	it := plan.Itinerary{Transfers: rides - 1, Modes: []string{}, Legs: legs}
	var firstRide, lastRide *plan.Leg
	for i := range legs {
		l := &legs[i]
		switch l.Kind {
		case plan.KindWalk:
			it.WalkM += l.DistanceM
		default:
			if firstRide == nil {
				firstRide = l
			}
			lastRide = l
			seen := false
			for _, md := range it.Modes {
				seen = seen || md == l.Mode
			}
			if !seen {
				it.Modes = append(it.Modes, l.Mode)
			}
		}
	}
	if o.Access != nil {
		if firstRide.Mode == model.Metro && firstRide.From.Stop != nil {
			if enter, _, ok := o.Access(*firstRide.From.Stop); ok {
				legs[0].DepartAt -= int64(enter)
			}
		}
		if lastRide.Mode == model.Metro && lastRide.To.Stop != nil {
			if _, exit, ok := o.Access(*lastRide.To.Stop); ok {
				legs[len(legs)-1].ArriveAt += int64(exit)
			}
		}
	}
	it.DepartAt, it.ArriveAt = legs[0].DepartAt, legs[len(legs)-1].ArriveAt
	it.DurationS = it.ArriveAt - it.DepartAt
	return it, true
}

// Select applies §9's rules to mapped itineraries: none leaves before after; an option is left
// out when another leaves at the same time or later, arrives at the same time or earlier and has
// no more transfers (of exact duplicates one stays); the n that leave first (last=true: last) are
// picked, ties by earlier arrival, then fewer transfers; the answer is sorted by DepartAt,
// ArriveAt, Transfers. Never nil.
func Select(its []plan.Itinerary, after int64, last bool, n int) []plan.Itinerary {
	var in []plan.Itinerary
	for _, it := range its {
		if it.DepartAt >= after {
			in = append(in, it)
		}
	}
	keep := in[:0:0]
	for i, a := range in {
		dominated := false
		for j, b := range in {
			if i == j || b.DepartAt < a.DepartAt || b.ArriveAt > a.ArriveAt || b.Transfers > a.Transfers {
				continue
			}
			same := b.DepartAt == a.DepartAt && b.ArriveAt == a.ArriveAt && b.Transfers == a.Transfers
			if !same || j < i {
				dominated = true
				break
			}
		}
		if !dominated {
			keep = append(keep, a)
		}
	}
	if !last {
		return plan.RankAndGroup(keep, n)
	}
	sort.SliceStable(keep, func(i, j int) bool {
		a, b := keep[i], keep[j]
		if a.DepartAt != b.DepartAt {
			return (a.DepartAt < b.DepartAt) != last
		}
		if a.ArriveAt != b.ArriveAt {
			return a.ArriveAt < b.ArriveAt
		}
		return a.Transfers < b.Transfers
	})
	if n >= 0 && len(keep) > n {
		keep = keep[:n]
	}
	sort.SliceStable(keep, func(i, j int) bool {
		a, b := keep[i], keep[j]
		if a.DepartAt != b.DepartAt {
			return a.DepartAt < b.DepartAt
		}
		if a.ArriveAt != b.ArriveAt {
			return a.ArriveAt < b.ArriveAt
		}
		return a.Transfers < b.Transfers
	})
	if keep == nil {
		keep = []plan.Itinerary{}
	}
	return keep
}
