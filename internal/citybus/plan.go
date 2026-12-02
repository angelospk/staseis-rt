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
// next weekday whose first call is before 03:00 (times past 24 h). Model times are seconds after
// midnight of the trip's own day (hours past 24 for a trip that runs past midnight); Input times
// are seconds from the reference of date, so a trip of the next day adds the length of date (24 h,
// 23 h or 25 h on a night the clocks change). Stops are the ones a trip calls at, "<ns>:<code>";
// a call with no time, or at a stop the model lacks, is left out of its trip.
func planInput(m *Model, ns, date string) (*plan.Input, PlanCounts, error) {
	var n PlanCounts
	if m == nil {
		return nil, n, errors.New("no static model yet")
	}
	base, weekday, ok := dayBase(date)
	if !ok {
		return nil, n, fmt.Errorf("bad date %q", date)
	}
	d, _ := time.ParseInLocation(time.DateOnly, date, athensLoc)
	next := d.AddDate(0, 0, 1).Format(time.DateOnly)
	nextBase, nextWeekday, _ := dayBase(next)
	lo := int32(time.Date(d.Year(), d.Month(), d.Day(), planFrom, 0, 0, 0, athensLoc).Unix() - base)
	hi := int32(time.Date(d.Year(), d.Month(), d.Day()+1, planFrom, 0, 0, 0, athensLoc).Unix() - base)

	in := &plan.Input{Day: date, Ref: time.Unix(base, 0).In(athensLoc)}
	stopIdx := map[string]int32{}
	stop := func(code string) (int32, bool) {
		if i, ok := stopIdx[code]; ok {
			return i, true
		}
		s := m.Stops[code]
		if s == nil {
			return 0, false
		}
		i := int32(len(in.Stops))
		in.Stops = append(in.Stops, plan.Stop{ID: ns + ":" + code, Lat: s.Lat, Lon: s.Lon})
		stopIdx[code] = i
		return i, true
	}
	days := []struct {
		date    string
		weekday int
		shift   int32 // seconds from the reference of date to midnight of the trip's day
	}{{date, weekday, 0}, {next, nextWeekday, int32(nextBase - base)}}

	for _, code := range sortedRouteCodes(m) {
		r := m.Routes[code]
		shape := int32(-2) // not made yet; -1 none
		for _, day := range days {
			for j := range r.Trips {
				t := &r.Trips[j]
				if t.Day != day.weekday {
					continue
				}
				first := -1
				for k, x := range t.Times {
					if x != NoTime {
						first = k
						break
					}
				}
				if first < 0 {
					continue // a trip with no time at all: no window to be in
				}
				if f := int32(t.Times[first]) + day.shift; f < lo || f >= hi {
					continue
				}
				pt := plan.Trip{Line: ns + ":" + r.Line, Mode: "bus", Headsign: r.Name, Pattern: ns + ":" + r.Code,
					Run: ns + ":run:" + t.ID + ":" + day.date, Shape: -1, Times: make([]plan.StopTime, 0, len(t.Times))}
				prev := int32(-1 << 30)
				good := true
				for k, x := range t.Times {
					if x == NoTime || k >= len(r.Stops) {
						continue
					}
					si, ok := stop(r.Stops[k])
					if !ok {
						continue
					}
					at := int32(x) + day.shift
					if at < prev {
						good = false
						break
					}
					prev = at
					pt.Times = append(pt.Times, plan.StopTime{Stop: si, Arr: at, Dep: at})
				}
				if !good || len(pt.Times) < 2 {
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
				pt.Shape = shape
				in.Trips = append(in.Trips, pt)
				n.Events += len(pt.Times)
			}
		}
	}
	// plan.Build sorts the trips; a skipped trip may have added a stop that no other trip calls at.
	n.Stops, n.Trips = len(in.Stops), len(in.Trips)
	return in, n, nil
}
