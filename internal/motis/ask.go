package motis

import (
	"context"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/plan"
)

// DefaultTimeout is how long a plan waits for MOTIS before the caller falls back.
const DefaultTimeout = 2500 * time.Millisecond

// lastArrival: how long after the end of the service day a last=true option may arrive.
const lastArrival = 2 * time.Hour

// Itineraries asks MOTIS for the n options of §9 that leave at or after `after` (last=true: the n
// that leave latest before dayEnd; MOTIS is asked for arrivals until lastArrival after dayEnd,
// so a trip that leaves late and arrives after the day's end still counts) and maps them. MOTIS
// gets max(5, 2n) options so Select has room to drop the dominated ones. The context sets the
// timeout.
func (c *Client) Itineraries(ctx context.Context, from, to plan.LatLon, after int64, last bool, n int,
	dayEnd time.Time, o Options) ([]plan.Itinerary, error) {
	q := Query{From: from, To: to, Time: time.Unix(after, 0), N: max(5, 2*n)}
	if last {
		q.Time, q.ArriveBy = dayEnd.Add(lastArrival), true
	}
	r, err := c.Plan(ctx, q)
	if err != nil {
		return nil, err
	}
	its := Map(r, o)
	if last {
		kept := its[:0]
		for _, it := range its {
			if it.DepartAt < dayEnd.Unix() {
				kept = append(kept, it)
			}
		}
		its = kept
	}
	return Select(its, after, last, n), nil
}
