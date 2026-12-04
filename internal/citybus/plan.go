// The trip planner's input of a citybus.gr city (staseis-rt#198, slice C1): the weekly timetable
// of the model as one service day for plan.Build. Nothing here is served yet.

package citybus

import (
	"errors"
	"fmt"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/plan"
)

// planFrom is the hour a service day of the planner starts, as planBounds of the server has it:
// the window of D is the trips whose first call is in [D 03:00, D+1 03:00).
const planFrom = 3

// PlanCounts are the sizes of one Input: Skipped counts the trips of the window that were left
// out (fewer than two timed calls, or times that go back).
type PlanCounts struct {
	Stops, Trips, Events, Skipped int
}

// PlanInput is the planner's Input of the Athens service day date ("2026-12-02") from the city's
// timetable. It errors for a date that is none, or before the first model is loaded.
func (c *City) PlanInput(date string) (*plan.Input, PlanCounts, error) {
	c.mu.Lock()
	m := c.model // a reload swaps the pointer and never changes a Model
	c.mu.Unlock()
	return planInput(m, c.Conf.ID, date)
}

// planInput: the trips of the weekday of date whose first call is from 03:00, and those of the
// next weekday whose first call is before 03:00 (times past 24 h). Model times are the wall clock
// on the stop's sign, seconds after midnight of the trip's own day (hours past 24 for a trip that
// runs past midnight, as runDeparture reads them); Input times are seconds from the reference of
// date. So a time is resolved on its Athens civil date first (01:00 on the night the clocks go
// back is 25 h after Saturday's reference), then the reference is taken off. Stops are the ones a
// kept trip calls at, "<ns>:<code>"; a call with no time, or at a stop the model lacks, is left
// out of its trip.
func planInput(m *Model, ns, date string) (*plan.Input, PlanCounts, error) {
	var n PlanCounts
	if m == nil {
		return nil, n, errors.New("no static model yet")
	}
	base, _, ok := dayBase(date)
	if !ok {
		return nil, n, fmt.Errorf("bad date %q", date)
	}
	d, _ := time.ParseInLocation(time.DateOnly, date, athensLoc)
	lo := wall(d, planFrom*3600, base)
	hi := wall(d.AddDate(0, 0, 1), planFrom*3600, base)

	in := &plan.Input{Day: date, Ref: time.Unix(base, 0).In(athensLoc)}
	stopIdx := map[string]int32{}
	stop := func(code string) int32 {
		if i, ok := stopIdx[code]; ok {
			return i
		}
		s := m.Stops[code]
		i := int32(len(in.Stops))
		in.Stops = append(in.Stops, plan.Stop{ID: ns + ":" + code, Lat: s.Lat, Lon: s.Lon})
		stopIdx[code] = i
		return i
	}
	type call struct {
		code string
		at   int32
	}
	var calls []call // scratch of one trip
	for _, code := range sortedRouteCodes(m) {
		r := m.Routes[code]
		shape := int32(-2) // not made yet; -1 none
		for dd := 0; dd <= 1; dd++ {
			day := d.AddDate(0, 0, dd)
			dayDate := day.Format(time.DateOnly)
			weekday := int(day.Weekday())
			for j := range r.Trips {
				t := &r.Trips[j]
				if t.Day != weekday {
					continue
				}
				calls = calls[:0]
				back := false
				timed, outside := false, false
				for k, x := range t.Times {
					if x == NoTime {
						continue
					}
					at := wall(day, x, base)
					if !timed { // the first timed call, at a known stop or not, places the trip
						timed = true
						if at < lo || at >= hi {
							outside = true
							break
						}
					}
					if k >= len(r.Stops) || m.Stops[r.Stops[k]] == nil {
						continue
					}
					if len(calls) > 0 && at < calls[len(calls)-1].at {
						back = true
						break
					}
					calls = append(calls, call{r.Stops[k], at})
				}
				if !timed || outside {
					continue // no time at all, or outside the window: not this day's trip
				}
				if back || len(calls) < 2 {
					n.Skipped++
					continue
				}
				if shape == -2 {
					shape = -1
					if len(r.Shape) >= 2 {
						pts := make([][2]float64, len(r.Shape))
						for i, p := range r.Shape {
							pts[i] = p
						}
						shape = int32(len(in.Shapes))
						in.Shapes = append(in.Shapes, pts)
					}
				}
				pt := plan.Trip{Line: ns + ":" + r.Line, Mode: "bus", Headsign: r.Name, Pattern: ns + ":" + r.Code,
					Run: ns + ":run:" + t.ID + ":" + dayDate, Shape: shape, Times: make([]plan.StopTime, len(calls))}
				for i, c := range calls {
					pt.Times[i] = plan.StopTime{Stop: stop(c.code), Arr: c.at, Dep: c.at}
				}
				in.Trips = append(in.Trips, pt)
				n.Events += len(calls)
			}
		}
	}
	n.Stops, n.Trips = len(in.Stops), len(in.Trips)
	return in, n, nil
}

// wall is the wall-clock time x (seconds after midnight of the civil date day, may pass 24 h) as
// seconds from base (unix s).
func wall(day time.Time, x int, base int64) int32 {
	return int32(time.Date(day.Year(), day.Month(), day.Day(), 0, 0, x, 0, athensLoc).Unix() - base)
}
