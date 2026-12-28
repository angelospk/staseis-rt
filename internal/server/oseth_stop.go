package server

import (
	"context"
	"slices"
	"sort"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/gtfs"
	"github.com/angelospk/athens-transit-rt/internal/model"
	"github.com/angelospk/athens-transit-rt/internal/oseth"
	"github.com/angelospk/athens-transit-rt/internal/telematics"
)

// A stop board read asks for one refresh, never a recurring subscription. Keep
// the cache on the world: ids can be reused when the GTFS slice changes.
type osethStop struct {
	requested time.Time       // oldest outstanding read
	last      time.Time       // last attempt, including failures
	at        time.Time       // date sent for the last good answer
	rows      []model.Arrival // immutable; own clock independent of OASTH
}

func (a *App) watchOSETHStop(w *world, id string, now time.Time) []model.Arrival {
	a.osethMu.Lock()
	defer a.osethMu.Unlock()
	if w.osethStops == nil {
		w.osethStops = make(map[string]*osethStop)
	}
	s := w.osethStops[id]
	if s == nil {
		s = &osethStop{}
		w.osethStops[id] = s
	}
	if now.Sub(s.last) >= stopArrivalsTTL && now.Sub(s.requested) >= stopArrivalsTTL {
		s.requested = now
	}
	if age := now.Sub(s.at); age < 0 || age > osethFresh {
		return nil
	}
	return s.rows
}

// One worker (osethRun). Expire demand before a backed-up pacer can turn
// abandoned boards into a sweep. A slow stop must not block line polls for long.
func (a *App) osethPollStop(ctx context.Context) bool {
	w := a.world()
	if w == nil || ctx.Err() != nil || a.oseth.Pacer.Stopped() {
		return false
	}
	now := a.now()
	a.osethMu.Lock()
	var id string
	var next *osethStop
	for k, s := range w.osethStops {
		if now.Sub(s.requested) >= stopArrivalsTTL {
			if now.Sub(s.last) > osethFresh {
				delete(w.osethStops, k)
			}
			continue
		}
		if next == nil || s.requested.Before(next.requested) || s.requested.Equal(next.requested) && k < id {
			id, next = k, s
		}
	}
	if next == nil {
		a.osethMu.Unlock()
		return false
	}
	timeout := min(a.oseth.Pacer.Interval()+telematics.SlowAnswer, stopArrivalsTTL-now.Sub(next.requested))
	next.requested, next.last = time.Time{}, now
	a.osethMu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	trips, err := a.oseth.StopTrips(ctx, id, now)
	if err == nil {
		rows := a.osethStopRows(w.feed, id, now, trips)
		a.osethMu.Lock()
		next.rows, next.at = rows, now
		a.osethMu.Unlock()
	}
	return true
}

// Require the actual GTFS trip, direction, boarding stop and service day.
// Never guess a run from a line label, an ETA or a borrowed weekday of an
// expired feed. A time past 24:00 can belong to yesterday's service.
func (a *App) osethStopRows(f *gtfs.Feed, id string, at time.Time, trips []oseth.StopTrip) []model.Arrival {
	stop := f.StopIndex(id)
	if stop < 0 || len(trips) == 0 {
		return nil
	}
	var rows []model.Arrival
	first, last := f.FeedStart(), f.FeedEnd()
	for _, p := range trips {
		ti := f.TripIndex(p.TripID)
		if ti < 0 || p.Minutes < 0 || p.Minutes > int(v2Horizon/time.Minute) {
			continue
		}
		t := f.Trip(ti)
		if f.ShapeID(t) != p.ShapeID || f.Routes[t.Route].ID != p.RouteID {
			continue
		}
		stops := f.Patterns[t.Pattern].Stops[:f.NumStops(t)-1] // exclude the terminal
		j := slices.Index(stops, stop)
		if j < 0 || slices.Contains(stops[j+1:], stop) {
			continue
		}
		eta := at.Add(time.Duration(p.Minutes) * time.Minute)
		for offset := -1; offset <= 1; offset++ {
			date := gtfs.Midnight(at).AddDate(0, 0, offset)
			if date.Before(first) || !last.IsZero() && date.After(last) {
				continue
			}
			day := gtfs.ServiceDay(date)
			scheduled := day.Add(time.Duration(f.StopTime(t, j).Arr) * time.Second)
			if eta.Sub(scheduled).Abs() > v2Horizon || !f.ServiceActive(t.Service, day) {
				continue
			}
			prefix := a.busPrefix()
			rows = append(rows, model.Arrival{
				Line: prefix + f.Line(t), Stop: prefix + id, Headsign: f.Headsign(t),
				Run: model.Ptr(model.RunID(a.busNS(), t.ID, day, gtfs.Athens)), ScheduledAt: model.Ptr(scheduled.Unix()),
				At: eta.Unix(), Vehicle: model.Ptr(prefix + p.VehicleID), VehicleLabel: model.Ptr(p.VehicleID),
				Source: model.SourceLive, Status: model.StatusOf(true, nil),
			})
			break
		}
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].At < rows[j].At })
	return rows
}

// A matched bus or an OASTH prediction always wins, even with a different
// ETA. OASTH does not name a trip; an exact vehicle match lets us retire
// that trip's timetable row without changing the primary prediction.
func mergeOSETHArrivals(rows, more []model.Arrival, now time.Time) []model.Arrival {
	if len(more) == 0 {
		return rows
	}
	key := func(r model.Arrival) [2]string { return [2]string{r.Line, oseth.NormID(*r.VehicleLabel)} }
	runs := map[string]bool{}
	buses := map[[2]string]bool{} // value: already associated with a run?
	rows = slices.DeleteFunc(rows, func(r model.Arrival) bool {
		if r.Source != model.SourceLive {
			return false
		}
		if r.VehicleLabel != nil && *r.VehicleLabel != "" {
			k := key(r)
			if _, seen := buses[k]; seen {
				return true // first (backend) row wins
			}
			buses[k] = r.Run != nil
		}
		if r.Run != nil {
			runs[*r.Run] = true
		}
		return false
	})
	// Resolve primary matches first: even an earlier, conflicting OSETH
	// prediction of that trip must not create another live row.
	for _, r := range more {
		k, run := key(r), *r.Run
		if matched, seen := buses[k]; seen && !matched && !runs[run] {
			runs[run], buses[k] = true, true
		}
	}
	for _, r := range more {
		k, run := key(r), *r.Run
		if _, seen := buses[k]; seen || runs[run] {
			continue
		}
		runs[run], buses[k] = true, true
		r.At = max(r.At, now.Unix())
		rows = append(rows, r)
	}
	return slices.DeleteFunc(rows, func(r model.Arrival) bool {
		return r.Source == model.SourceTable && r.Run != nil && runs[*r.Run]
	})
}
