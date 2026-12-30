package server

import (
	"slices"
	"strings"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/gtfs"
	"github.com/angelospk/athens-transit-rt/internal/model"
	"github.com/angelospk/athens-transit-rt/internal/plan"
	"github.com/angelospk/athens-transit-rt/internal/telematics"
)

// Read only local tracker and daily schedule state. The public stop handler
// would also start upstream polls for every stop in a plan.
func (a *App) planLive(its []plan.Itinerary, after int64, now time.Time) ([]plan.Itinerary, bool) {
	w := a.world()
	if w == nil || a.busNS() != oasaNS || after > now.Add(v2Horizon).Unix() {
		return its, false
	}
	boards := map[[2]string][]StopArrival{}
	today := serviceMidnight(now)
	daily := func(line string) (telematics.DailySchedule, bool) { return a.dailyCached(line, today) }
	lookup := func(l plan.Leg) (int64, bool) {
		if l.Kind != plan.KindRide || l.From.Stop == nil || l.DepartAt > now.Add(v2Horizon).Unix() {
			return 0, false
		}
		line, ok := strings.CutPrefix(l.Line, oasaPrefix)
		stop, local := strings.CutPrefix(*l.From.Stop, oasaPrefix)
		if !ok || !local {
			return 0, false
		}
		key := [2]string{stop, line}
		rows, found := boards[key]
		if !found {
			idx := w.feed.StopIndex(stop)
			if idx < 0 {
				return 0, false
			}
			rows = a.stopRows(w, idx, []string{line}, now, v2Horizon, daily)
			boards[key] = rows
		}
		return planLiveTime(l, rows)
	}
	return liveOptions(its, max(now.Unix(), after), lookup)
}

// Daily schedules add @HHMM to a GTFS trip id. A trip can stand for
// several departures, so require the stop schedule too (MOTIS rounds
// to minutes). Reject ambiguous vehicles.
func planLiveTime(l plan.Leg, rows []StopArrival) (int64, bool) {
	native, noon, ok := model.ParseRunID(oasaNS, l.Run, gtfs.Athens)
	if !ok {
		return 0, false
	}
	if i := strings.LastIndexByte(native, '@'); i >= 0 {
		if _, ok := dailyMinutes(native[i+1:]); ok {
			native = native[:i]
		}
	}
	day := gtfs.ServiceDay(noon)
	var at int64
	for _, r := range rows {
		if r.Source != "live" || r.TripID == nil || *r.TripID != native || !r.day.Equal(day) ||
			oasaPrefix+r.Line != l.Line || r.Headsign != l.Headsign || r.Scheduled == nil {
			continue
		}
		if d := r.scheduledDep - l.DepartAt; d <= -60 || d >= 60 {
			continue
		}
		if at != 0 {
			return 0, false
		}
		at = r.liveDep
	}
	return at, at != 0
}

// Apply the entire chain before judging transfers. Two delayed buses may
// still connect. Keep the planner's rider ranking among surviving options.
func liveOptions(its []plan.Itinerary, after int64, lookup func(plan.Leg) (int64, bool)) ([]plan.Itinerary, bool) {
	out := make([]plan.Itinerary, 0, len(its))
	changed := false
	for _, it := range its {
		legs := it.Legs
		matched := false
		for j := 1; j+1 < len(legs); j += 2 {
			at, ok := lookup(legs[j])
			if !ok {
				continue
			}
			if !matched {
				// Copy once on the first match. The shadow planner retains the timetable.
				legs = slices.Clone(legs)
				matched = true
			}
			changed = true
			d := at - legs[j].DepartAt
			first := j
			if j == 1 {
				first = 0
			}
			for k := first; k <= j+1; k++ {
				legs[k].DepartAt += d
				legs[k].ArriveAt += d
			}
			legs[j].Live = true
		}
		if !matched {
			out = append(out, it)
			continue
		}
		if legs[0].DepartAt < after {
			continue
		}
		valid := true
		for j := 3; j < len(legs); j += 2 {
			// MOTIS can put change time inside the walk itself.
			gap := it.Legs[j].DepartAt - it.Legs[j-1].ArriveAt
			if legs[j].DepartAt-legs[j-1].ArriveAt < min(60, max(0, gap)) {
				valid = false
				break
			}
		}
		if !valid {
			continue
		}
		it.Legs = legs
		it.DepartAt = legs[0].DepartAt
		it.ArriveAt = legs[len(legs)-1].ArriveAt
		it.DurationS = it.ArriveAt - it.DepartAt
		out = append(out, it)
	}
	if !changed {
		return its, false
	}
	return plan.NonDominated(out), true
}
