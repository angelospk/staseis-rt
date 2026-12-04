package motis

import (
	"context"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/plan"
)

// DefaultTimeout is how long a plan waits for MOTIS before the caller falls back.
const DefaultTimeout = 2500 * time.Millisecond

// lastArrival: how long after the end of the service day a last=true option may arrive. Short,
// so options of the next day (they leave after the end and are dropped) do not fill the count.
const lastArrival = 30 * time.Minute

// Itineraries asks MOTIS for the n options of §9 that leave at or after `after` (last=true: the n
// that leave latest before dayEnd; MOTIS is asked for arrivals until lastArrival after dayEnd,
// so a trip that leaves late and arrives after the day's end still counts) and maps them. MOTIS
// gets max(5, 2n) options so Select has room to drop the dominated ones. The context sets the
// timeout.
func (c *Client) Itineraries(ctx context.Context, from, to plan.LatLon, after int64, last bool, n int,
	dayEnd time.Time, o Options) ([]plan.Itinerary, error) {
	// Routed transfers skip the change time of a stop, so with metro times (Athens) a change from
	// the metro to a bus would take 2 min plus the walk, whatever the station (staseis-rt#216).
	q := Query{From: from, To: to, Time: time.Unix(after, 0), N: max(5, 2*n), RoutedTransfers: o.Access == nil}
	if last {
		// More options: those of the next day (leaving after dayEnd, dropped below) may come first.
		q.Time, q.ArriveBy, q.N = dayEnd.Add(lastArrival), true, max(10, 4*n)
	}
	r, err := c.Plan(ctx, q)
	if err != nil {
		return nil, err
	}
	// §9: last=true leaves before the end of the service day; last=false looks at most
	// plan.Window past after.
	hi := after + plan.Window
	if last {
		hi = dayEnd.Unix() - 1
	}
	its := Map(r, o)
	kept := its[:0]
	for _, it := range its {
		if it.DepartAt <= hi {
			kept = append(kept, it)
		}
	}
	return Select(kept, after, last, n), nil
}
