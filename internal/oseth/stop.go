package oseth

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/gtfs"
)

// StopTrip carries only identifiers and a monitored ETA. Even a trip with a
// vehicle can have monitored=false and delay=0 (#96); delay is never evidence.
type StopTrip struct {
	TripID, RouteID, ShapeID, VehicleID string
	Minutes                             int
}

// StopTrips requests the GTFS stop id, NOT the code OASTH uses for this stop.
// The returned minutes are relative to the date sent, not when the reply arrived.
func (c *Client) StopTrips(ctx context.Context, stopID string, at time.Time) ([]StopTrip, error) {
	return paced(ctx, c, func() ([]StopTrip, error) {
		q := url.Values{"language": {"el"}, "date": {at.In(gtfs.Athens).Format("02/01/2006 15:04:05")}}
		u := c.BaseURL + "/stop/" + url.PathEscape(stopID) + "/timetable?" + q.Encode()
		data, err := c.data(ctx, "stop", stopID, u)
		if err != nil {
			return nil, err
		}
		var d struct {
			ID    flex
			Trips []json.RawMessage
		}
		if err := json.Unmarshal(data, &d); err != nil || d.Trips == nil || d.ID != "" && string(d.ID) != stopID {
			return nil, fmt.Errorf("stop %s: invalid timetable", stopID)
		}
		var out []StopTrip
		for _, raw := range d.Trips {
			var t struct {
				ID, ShapeID      flex
				Route, Vehicle   struct{ ID flex }
				Monitored        bool
				ArrivalInMinutes flex
			}
			if err := json.Unmarshal(raw, &t); err != nil || !t.Monitored || t.ID == "" || t.Route.ID == "" || t.ShapeID == "" {
				continue
			}
			veh := NormID(string(t.Vehicle.ID))
			minutes, err := strconv.Atoi(string(t.ArrivalInMinutes))
			if veh == "" || veh == "0" || err != nil || minutes < 0 {
				continue
			}
			out = append(out, StopTrip{string(t.ID), string(t.Route.ID), string(t.ShapeID), veh, minutes})
		}
		return out, nil
	})
}
