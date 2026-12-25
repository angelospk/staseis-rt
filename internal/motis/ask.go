package motis

import (
	"context"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/model"
	"github.com/angelospk/athens-transit-rt/internal/plan"
)

// DefaultTimeout is how long a plan waits for MOTIS before the caller falls back.
const DefaultTimeout = 2500 * time.Millisecond

// noMetro: the transit modes of MOTIS but SUBWAY (its TRANSIT and RAIL both hold SUBWAY); it
// leaves out AIRPLANE, ODM and RIDE_SHARING too, which no feed of ours has.
const noMetro = "TRAM,BUS,COACH,FERRY,HIGHSPEED_RAIL,LONG_DISTANCE,NIGHT_RAIL,REGIONAL_RAIL,SUBURBAN,FUNICULAR,AERIAL_LIFT,OTHER"

// motisModes: MOTIS' transit modes of each of the rider's modes.
var motisModes = []struct{ mode, motis string }{
	{model.Bus, "BUS,COACH"},
	{model.Metro, "SUBWAY"},
	{model.Tram, "TRAM"},
	{model.Suburban, "SUBURBAN,REGIONAL_RAIL,HIGHSPEED_RAIL,LONG_DISTANCE,NIGHT_RAIL"},
}

// transitModes is MOTIS' comma list for the rider's modes, "" for all of them.
func transitModes(modes []string) string {
	var out []string
	for _, m := range motisModes {
		if len(modes) > 0 && slices.Contains(modes, m.mode) {
			out = append(out, m.motis)
		}
	}
	return strings.Join(out, ",")
}

func allowed(it plan.Itinerary, modes []string) bool {
	for _, l := range it.Legs {
		if l.Kind == plan.KindRide && !plan.Allows(modes, l.Mode) {
			return false
		}
	}
	return true
}

// altGrace: how long a ready first answer waits for the second query (staseis-rt#217). MOTIS
// answers both in ~50 ms on a1; a second query that hangs must not hold a plan to the deadline.
const altGrace = 300 * time.Millisecond

// lastArrival: how long after the end of the service day a last=true option may arrive. Short,
// so options of the next day (they leave after the end and are dropped) do not fill the count.
const lastArrival = 30 * time.Minute

// snapRetryM is the cardinal nudge distance used when MOTIS cannot snap an endpoint to a walkable
// street (debugOutput n_start_offsets=0 or n_dest_offsets=0, staseis-rt#221).
const snapRetryM = 90.0

var snapNudges = [4][2]float64{
	{snapRetryM, 0},
	{0, snapRetryM},
	{-snapRetryM, 0},
	{0, -snapRetryM},
}

func nudge(p plan.LatLon, northM, eastM float64) plan.LatLon {
	const mPerDegLat = 111_320.0
	cosLat := math.Cos(p.Lat * math.Pi / 180)
	if cosLat < 0.1 {
		cosLat = 0.1
	}
	return plan.LatLon{
		Lat: p.Lat + northM/mPerDegLat,
		Lon: p.Lon + eastM/(mPerDegLat*cosLat),
	}
}

// planWithSnapRetry calls c.Plan(ctx, q); if MOTIS returns 0 itineraries because from and/or to
// failed to snap to a walkable street (n_start_offsets=0 or n_dest_offsets=0), it retries with up
// to four 90 m cardinal nudges on the unsnapped endpoint(s) until both snap (staseis-rt#221).
func (c *Client) planWithSnapRetry(ctx context.Context, q Query) (*Response, error) {
	r, err := c.Plan(ctx, q)
	if err != nil || len(r.Itineraries) > 0 {
		return r, err
	}
	needFrom, needTo := r.unsnapped(q.ArriveBy)
	if !needFrom && !needTo {
		return r, nil
	}
	curFrom, curTo := q.From, q.To
	for _, d := range snapNudges {
		if ctx.Err() != nil {
			break
		}
		q2 := q
		if needFrom {
			q2.From = nudge(q.From, d[0], d[1])
		} else {
			q2.From = curFrom
		}
		if needTo {
			q2.To = nudge(q.To, d[0], d[1])
		} else {
			q2.To = curTo
		}
		r2, err2 := c.Plan(ctx, q2)
		if err2 != nil {
			continue
		}
		mFrom, mTo := r2.unsnapped(q.ArriveBy)
		if needFrom && !mFrom {
			curFrom = q2.From
			needFrom = false
		}
		if needTo && !mTo {
			curTo = q2.To
			needTo = false
		}
		if len(r2.Itineraries) > 0 || (!needFrom && !needTo) {
			return r2, nil
		}
	}
	return r, nil
}

// Itineraries asks MOTIS for the n options of §9 that leave at or after `after` (last=true: the n
// that leave latest before dayEnd; MOTIS is asked for arrivals until lastArrival after dayEnd,
// so a trip that leaves late and arrives after the day's end still counts) and maps them. MOTIS
// gets max(5, 2n) options so Select has room to drop the dominated ones. The context sets the
// timeout.
//
// With metro enter/exit times (o.Access), MOTIS ranks and prunes its options without them, so an
// option that a metro option beats on paper only would be missing (staseis-rt#217). A second
// query without the metro runs next to the first; Select then works on the options of both with
// the times added. The second query failing is no error, nor answering more than altGrace after
// a first answer that already has options.
func (c *Client) Itineraries(ctx context.Context, from, to plan.LatLon, after int64, last bool, n int,
	dayEnd time.Time, o Options) ([]plan.Itinerary, error) {
	// Routed transfers skip the change time of a stop, so with metro times (Athens) a change from
	// the metro to a bus would take 2 min plus the walk, whatever the station (staseis-rt#216).
	q := Query{From: from, To: to, Time: time.Unix(after, 0), N: max(10, 3*n), RoutedTransfers: o.Access == nil,
		Modes: transitModes(o.Modes)}
	if last {
		// More options: those of the next day (leaving after dayEnd, dropped below) may come first.
		q.Time, q.ArriveBy, q.N = dayEnd.Add(lastArrival), true, max(10, 4*n)
	}
	// §9: last=true leaves before the end of the service day; last=false looks at most
	// plan.Window past after.
	hi := after + plan.Window
	if last {
		hi = dayEnd.Unix() - 1
	}
	pick := func(r *Response) []plan.Itinerary {
		its := Map(r, o)
		kept := its[:0]
		for _, it := range its {
			if it.DepartAt <= hi && allowed(it, o.Modes) {
				kept = append(kept, it)
			}
		}
		return Select(kept, after, last, n)
	}
	// The second query is for what a metro option may hide: none without the metro, or with it alone.
	others := slices.DeleteFunc(slices.Clone(o.Modes), func(m string) bool { return m == model.Metro })
	noSecond := len(o.Modes) > 0 && (!plan.Allows(o.Modes, model.Metro) || len(others) == 0)
	if o.Access == nil || noSecond {
		r, err := c.planWithSnapRetry(ctx, q)
		if err != nil {
			return nil, err
		}
		return pick(r), nil
	}
	var alt *Response
	done := make(chan struct{})
	actx, cancel := context.WithCancel(ctx)
	defer cancel()
	aq := q
	aq.Modes = noMetro
	if len(others) > 0 {
		aq.Modes = transitModes(others)
	}
	go func() {
		defer close(done)
		alt, _ = c.planWithSnapRetry(actx, aq)
	}()
	r, err := c.planWithSnapRetry(ctx, q)
	if err != nil {
		cancel() // no answer without the first query: do not wait for the second
		<-done
		return nil, err
	}
	if len(pick(r)) == 0 {
		<-done // nothing to give yet: the second query may still bring options, up to the deadline
	} else {
		select {
		case <-done:
		case <-time.After(altGrace):
			cancel()
			<-done
		}
	}
	if alt != nil {
		both := *r
		both.Itineraries = append(append([]Itinerary{}, r.Itineraries...), alt.Itineraries...)
		r = &both
	}
	return pick(r), nil
}
