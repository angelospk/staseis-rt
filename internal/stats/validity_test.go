package stats

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

func completeDay(date string) Day {
	start, _, _ := Bounds(date, athens)
	d := Day{Version: Version, Date: date, TZ: TZ, Fixes: 24,
		FirstFix: start.Unix(), LastFix: start.Add(24*time.Hour - time.Second).Unix()}
	d.Hours = make([]Hour, 24)
	for i := range d.Hours {
		d.Hours[i] = Hour{H: i, Fixes: 1}
	}
	return d
}

func dayTrips(source string, expired bool, planned, run, partial, missed, unmeasured int, lineSource string) *Trips {
	return &Trips{GTFS: "g", GTFSExpired: expired, ScheduleSource: source, MinCoverage: MinCoverage,
		TripCount: TripCount{Planned: planned, Run: run, Partial: partial, Missed: missed, Unmeasured: unmeasured},
		ByLine: []TripLine{{Line: "L", ScheduleSource: lineSource,
			TripCount: TripCount{Planned: planned, Run: run, Partial: partial, Missed: missed, Unmeasured: unmeasured}}}}
}

func TestDayValidityReasons(t *testing.T) {
	for _, c := range []struct {
		name    string
		day     Day
		valid   bool
		reasons []string
	}{
		{"valid daily day", func() Day {
			d := completeDay("2026-12-17")
			d.Trips = dayTrips(SourceDaily, false, 20, 18, 0, 2, 0, SourceDaily)
			return d
		}(), true, []string{}},
		{"gtfs_expired is allowed", func() Day {
			d := completeDay("2026-12-17")
			d.Trips = dayTrips(SourceDaily, true, 20, 18, 0, 2, 0, SourceDaily)
			return d
		}(), true, []string{}},
		{"25 percent missed is allowed", func() Day {
			d := completeDay("2026-12-17")
			d.Trips = dayTrips(SourceDaily, false, 20, 15, 0, 5, 0, SourceDaily)
			return d
		}(), true, []string{}},
		{"no trips", func() Day {
			return completeDay("2026-12-08")
		}(), false, []string{ReasonNoTrips}},
		{"empty trips object", func() Day {
			d := completeDay("2026-12-08")
			d.Trips = &Trips{GTFS: "g", GTFSExpired: false, ScheduleSource: SourceGTFS}
			return d
		}(), false, []string{ReasonNoTrips}},
		{"all trips unmeasured", func() Day {
			d := completeDay("2026-12-08")
			d.Trips = dayTrips(SourceDaily, false, 20, 0, 0, 0, 20, SourceDaily)
			return d
		}(), false, []string{ReasonNoTrips}},
		{"partial fixes: missing hours at day ends", func() Day {
			d := completeDay("2026-12-28")
			d.FirstFix = local(2026, 12, 28, 10, 0, 0).Unix()
			d.Trips = dayTrips(SourceDaily, false, 20, 18, 0, 2, 0, SourceDaily)
			return d
		}(), false, []string{ReasonPartialFixes}},
		{"partial fixes: outage hour after 05:00", func() Day {
			d := completeDay("2026-12-28")
			d.Hours[12].Fixes = 0
			d.Trips = dayTrips(SourceDaily, false, 20, 18, 0, 2, 0, SourceDaily)
			return d
		}(), false, []string{ReasonPartialFixes}},
		{"no fixes at all", func() Day {
			d := completeDay("2026-12-28")
			d.Fixes, d.FirstFix, d.LastFix = 0, 0, 0
			for i := range d.Hours {
				d.Hours[i].Fixes = 0
			}
			d.Trips = dayTrips(SourceDaily, false, 20, 18, 0, 2, 0, SourceDaily)
			return d
		}(), false, []string{ReasonPartialFixes}},
		{"over 25 percent missed", func() Day {
			d := completeDay("2026-12-16")
			d.Trips = dayTrips(SourceDaily, false, 20, 14, 0, 6, 0, SourceDaily)
			return d
		}(), false, []string{ReasonMissedOver25Pct}},
		{"unmeasured trips are out of the missed denominator", func() Day {
			d := completeDay("2026-12-16")
			d.Trips = dayTrips(SourceDaily, false, 100, 10, 0, 13, 50, SourceDaily)
			return d
		}(), false, []string{ReasonMissedOver25Pct}},
		{"no daily schedule", func() Day {
			d := completeDay("2026-12-16")
			d.Trips = dayTrips(SourceGTFS, false, 20, 18, 0, 2, 0, SourceGTFS)
			return d
		}(), false, []string{ReasonNoDailySchedule}},
		{"mixed schedule counts as a daily schedule", func() Day {
			d := completeDay("2026-12-17")
			d.Trips = &Trips{GTFS: "g", ScheduleSource: SourceMixed,
				TripCount: TripCount{Planned: 20, Run: 18, Missed: 2},
				ByLine: []TripLine{
					{Line: "D", ScheduleSource: SourceDaily, TripCount: TripCount{Planned: 10, Run: 9, Missed: 1}},
					{Line: "G", ScheduleSource: SourceGTFS, TripCount: TripCount{Planned: 10, Run: 9, Missed: 1}},
				}}
			return d
		}(), true, []string{}},
		{"several reasons in contract order", func() Day {
			d := completeDay("2026-12-16")
			d.Hours[8].Fixes = 0
			d.Trips = dayTrips(SourceGTFS, false, 20, 10, 0, 10, 0, SourceGTFS)
			return d
		}(), false, []string{ReasonPartialFixes, ReasonMissedOver25Pct, ReasonNoDailySchedule}},
	} {
		t.Run(c.name, func(t *testing.T) {
			valid, reasons := DayValidity(&c.day, false)
			if valid != c.valid || !reflect.DeepEqual(reasons, c.reasons) {
				t.Fatalf("DayValidity = %v, %v; want %v, %v", valid, reasons, c.valid, c.reasons)
			}
		})
	}
}

// citybus.gr cities use the shorter gaps rule: no service before 05:00 and a short day span.
func TestDayValidityCitybusGaps(t *testing.T) {
	d := completeDay("2026-12-17")
	d.FirstFix = local(2026, 12, 17, 10, 0, 0).Unix()
	d.LastFix = local(2026, 12, 17, 20, 0, 0).Unix() // 10 h: whole for citybus
	d.Trips = dayTrips(SourceDaily, false, 20, 18, 0, 2, 0, SourceDaily)
	if valid, reasons := DayValidity(&d, false); valid || len(reasons) != 1 || reasons[0] != ReasonPartialFixes {
		t.Fatalf("Athens gaps: %v %v", valid, reasons)
	}
	// Citybus: hours outside 10:00-20:00 are outside the board's day, not a gap.
	valid, reasons := DayValidity(&d, true)
	if !valid || len(reasons) != 0 {
		t.Fatalf("citybus gaps: %v %v", valid, reasons)
	}
	d.Hours[15].Fixes = 0
	if valid, reasons := DayValidity(&d, true); valid || len(reasons) != 1 || reasons[0] != ReasonPartialFixes {
		t.Fatalf("citybus outage: %v %v", valid, reasons)
	}
	d.Hours[15].Fixes = 1
	d.LastFix--
	if valid, reasons := DayValidity(&d, true); valid || len(reasons) != 1 || reasons[0] != ReasonPartialFixes {
		t.Fatalf("citybus short: %v %v", valid, reasons)
	}
}

func TestTripsTimeBands(t *testing.T) {
	dir := t.TempDir()
	at := func(h, m int) time.Time { return local(2026, 10, 6, h, m, 0) }
	writeRows(t, dir, at(12, 0), trow(at(12, 0), "L", "", -1, "g"))
	times := []struct {
		h, m int
		band string
	}{
		{0, 0, BandEarly}, {6, 59, BandEarly}, {7, 0, BandAMPeak}, {9, 59, BandAMPeak},
		{10, 0, BandMidday}, {15, 59, BandMidday}, {16, 0, BandPMPeak}, {19, 59, BandPMPeak},
		{20, 0, BandEvening}, {23, 59, BandEvening},
	}
	plan := &Plan{GTFS: "g", Trips: []PlanTrip{}}
	for i, x := range times {
		s := at(x.h, x.m)
		plan.Trips = append(plan.Trips, PlanTrip{ID: "L" + string(rune('A'+i)), Line: "L",
			Start: s.Unix(), End: s.Add(10 * time.Minute).Unix(), ToM: 4000})
	}
	starts := []int64{at(6, 59).Unix(), at(7, 0).Unix(), at(10, 0).Unix(), at(16, 0).Unix(), at(20, 0).Unix()}
	plan.UseDaily([]DailyDir{{Line: "D", Dir: 0, Starts: starts, Trips: map[string]Span{"DT": {0, 4000}}}})

	d, err := Compute("2026-10-06", athens, inputs(t, dir, "2026-10-06"), time.Unix(0, 0), plan)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]BandCount{
		"L": {
			{BandEarly, 2, 0, 0, 2, 0}, {BandAMPeak, 2, 0, 0, 2, 0},
			{BandMidday, 2, 0, 0, 2, 0}, {BandPMPeak, 2, 0, 0, 2, 0}, {BandEvening, 2, 0, 0, 2, 0},
		},
		"D": {
			{BandEarly, 1, 0, 0, 1, 0}, {BandAMPeak, 1, 0, 0, 1, 0},
			{BandMidday, 1, 0, 0, 1, 0}, {BandPMPeak, 1, 0, 0, 1, 0}, {BandEvening, 1, 0, 0, 1, 0},
		},
	}
	for _, l := range d.Trips.ByLine {
		if !reflect.DeepEqual(l.Bands, want[l.Line]) {
			t.Errorf("%s bands = %+v, want %+v", l.Line, l.Bands, want[l.Line])
		}
		var p, r, part, m, u int
		for _, b := range l.Bands {
			p += b.Planned
			r += b.Run
			part += b.Partial
			m += b.Missed
			u += b.Unmeasured
		}
		if p != l.Planned || r != l.Run || part != l.Partial || m != l.Missed || u != l.Unmeasured {
			t.Errorf("%s bands do not sum to line: bands %d/%d/%d/%d/%d line %+v",
				l.Line, p, r, part, m, u, l.TripCount)
		}
	}
	if d.Version != Version {
		t.Fatalf("version = %d", d.Version)
	}
	if d.Validity == nil || d.Validity.Valid {
		t.Fatalf("validity = %+v", d.Validity)
	}
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"bands":[{"band":"early"`) ||
		!strings.Contains(string(b), `"validity":{"valid":false,"reasons":["partial_fixes","missed_over_25pct"]}`) {
		t.Fatalf("day JSON: %s", b)
	}
}

func TestComputeSetsValidity(t *testing.T) {
	dir, plan := tripsDay(t)
	d, err := Compute("2026-10-06", athens, inputs(t, dir, "2026-10-06"), time.Unix(0, 0), plan)
	if err != nil {
		t.Fatal(err)
	}
	if d.Validity == nil || d.Validity.Valid ||
		!reflect.DeepEqual(d.Validity.Reasons, []string{ReasonPartialFixes, ReasonMissedOver25Pct, ReasonNoDailySchedule}) {
		t.Fatalf("validity = %+v", d.Validity)
	}
}

// Day files written before validity and bands still parse and keep their zero values.
func TestOldDayWithoutValidityAndBands(t *testing.T) {
	var d Day
	if err := json.Unmarshal([]byte(`{"version":1,"date":"2026-10-06","trips":{"gtfs":"g","gtfs_expired":true,"schedule_source":"gtfs","min_coverage":0.5,"planned":1,"run":1,"partial":0,"missed":0,"unmeasured":0,"short_turn":0,"vanished":0,"by_line":[{"line":"L","schedule_source":"gtfs","planned":1,"run":1,"partial":0,"missed":0,"unmeasured":0,"short_turn":0,"vanished":0,"missed_trips":null}]}}`), &d); err != nil {
		t.Fatal(err)
	}
	if d.Validity != nil || d.Trips == nil || len(d.Trips.ByLine) != 1 || d.Trips.ByLine[0].Bands != nil {
		t.Fatalf("old day = %+v", d)
	}
}
