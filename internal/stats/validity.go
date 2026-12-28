package stats

import "time"

// Reasons a day's statistics are not usable for line reliability.
const (
	ReasonNoTrips         = "no_trips"
	ReasonPartialFixes    = "partial_fixes"
	ReasonMissedOver25Pct = "missed_over_25pct"
	ReasonNoDailySchedule = "no_daily_schedule"
)

// Validity is the optional day-file block telling whether the day's trip counts can be used for
// reliability. Days written before this field shipped have no block; clients compute it themselves.
type Validity struct {
	Valid   bool     `json:"valid"`
	Reasons []string `json:"reasons"`
}

// DayValidity reports whether d can be used for line reliability and, when not, why. citybus uses
// the shorter gaps rule of the citybus.gr cities (web gaps(d, true)); false is the Athens rule
// (web gaps(d) and the app's stats.dart).
func DayValidity(d *Day, citybus bool) (bool, []string) {
	reasons := []string{}
	if partialFixes(d, citybus) {
		reasons = append(reasons, ReasonPartialFixes)
	}
	if d.Trips == nil {
		reasons = append(reasons, ReasonNoTrips)
	} else if measured := d.Trips.Planned - d.Trips.Unmeasured; d.Trips.Planned == 0 || measured <= 0 {
		// No trips planned, or none measurable: nothing to count for reliability.
		reasons = append(reasons, ReasonNoTrips)
	} else {
		if 4*d.Trips.Missed > measured {
			reasons = append(reasons, ReasonMissedOver25Pct)
		}
		if !hasDailySchedule(d.Trips) {
			reasons = append(reasons, ReasonNoDailySchedule)
		}
	}
	return len(reasons) == 0, reasons
}

// hasDailySchedule says whether any line of the day was planned from OASA's daily schedule.
func hasDailySchedule(t *Trips) bool {
	if t.ScheduleSource == SourceDaily || t.ScheduleSource == SourceMixed {
		return true
	}
	for _, l := range t.ByLine {
		if l.ScheduleSource == SourceDaily {
			return true
		}
	}
	return false
}

// partialFixes ports web gaps() (src/lib/stats.ts): hours before the first fix, after the last, or
// (Athens) from 05:00 with no fixes. A citybus day is short below 10 h or has a no-fix hour strictly
// between its first and last fixes after 05:00.
func partialFixes(d *Day, citybus bool) bool {
	if d.Fixes == 0 {
		return true
	}
	loc, err := time.LoadLocation(d.TZ)
	if d.TZ == "" || err != nil {
		loc, _ = time.LoadLocation(TZ)
	}
	first := time.Unix(d.FirstFix, 0).In(loc).Hour()
	last := time.Unix(d.LastFix, 0).In(loc).Hour()
	if citybus {
		short := d.LastFix-d.FirstFix < 10*3600
		for _, h := range d.Hours {
			if short && (h.H < first || h.H > last) ||
				h.H >= 5 && h.H > first && h.H < last && h.Fixes == 0 {
				return true
			}
		}
		return false
	}
	for _, h := range d.Hours {
		if h.H < first || h.H > last || h.H >= 5 && h.Fixes == 0 {
			return true
		}
	}
	return false
}
