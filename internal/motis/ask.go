package motis

import (
	"context"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/plan"
)

// DefaultTimeout is how long a plan waits for MOTIS before the caller falls back.
const DefaultTimeout = 2500 * time.Millisecond

// Itineraries asks MOTIS for the n options of §9 that leave at or after `after` (last=true: the n
// that leave latest, with dayEnd as the latest arrival asked for) and maps them. MOTIS gets
// max(5, 2n) options so Select has room to drop the dominated ones. The context sets the timeout.
func (c *Client) Itineraries(ctx context.Context, from, to plan.LatLon, after int64, last bool, n int,
	dayEnd time.Time, o Options) ([]plan.Itinerary, error) {
	q := Query{From: from, To: to, Time: time.Unix(after, 0), N: max(5, 2*n)}
	if last {
		q.Time, q.ArriveBy = dayEnd, true
	}
	r, err := c.Plan(ctx, q)
	if err != nil {
		return nil, err
	}
	return Select(Map(r, o), after, last, n), nil
}
