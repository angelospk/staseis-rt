package reliability

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/stats"
)

var athens = func() *time.Location {
	l, err := time.LoadLocation(stats.TZ)
	if err != nil {
		panic(err)
	}
	return l
}()

func baseDay(date string) stats.Day {
	start, _, _ := stats.Bounds(date, athens)
	d := stats.Day{Version: stats.Version, Date: date, TZ: stats.TZ, Fixes: 24,
		FirstFix: start.Unix(), LastFix: start.Add(24*time.Hour - time.Second).Unix()}
	d.Hours = make([]stats.Hour, 24)
	for i := range d.Hours {
		d.Hours[i] = stats.Hour{H: i, Fixes: 1}
	}
	return d
}

func dailyRow(line string, planned, run, partial, missed, unmeasured int) stats.TripLine {
	return stats.TripLine{Line: line, ScheduleSource: stats.SourceDaily,
		TripCount:   stats.TripCount{Planned: planned, Run: run, Partial: partial, Missed: missed, Unmeasured: unmeasured},
		MissedTrips: []string{}}
}

func dailyDay(date, line string, planned, run, missed int) stats.Day {
	d := baseDay(date)
	row := dailyRow(line, planned, run, 0, missed, 0)
	d.Trips = &stats.Trips{GTFS: "g", ScheduleSource: stats.SourceDaily, MinCoverage: stats.MinCoverage,
		TripCount: row.TripCount, ByLine: []stats.TripLine{row}}
	return d
}

func lineOf(t *testing.T, f File, id string) Line {
	t.Helper()
	for _, l := range f.Lines {
		if l.Line == id {
			return l
		}
	}
	t.Fatalf("line %s not in %+v", id, f.Lines)
	return Line{}
}

func TestComputeExcludesInvalidDaysAndFlagsReasons(t *testing.T) {
	days := []stats.Day{
		baseDay("2026-12-08"), // no trips
		func() stats.Day { // network missed 26/100
			d := dailyDay("2026-12-16", "040", 20, 18, 2)
			d.Trips.TripCount = stats.TripCount{Planned: 100, Run: 70, Partial: 0, Missed: 26, Unmeasured: 4}
			return d
		}(),
		func() stats.Day { // network missed 31/100
			d := dailyDay("2026-12-25", "040", 20, 18, 2)
			d.Trips.TripCount = stats.TripCount{Planned: 100, Run: 60, Partial: 0, Missed: 31, Unmeasured: 9}
			return d
		}(),
		func() stats.Day { // gtfs_expired does not invalidate a daily day
			d := dailyDay("2026-12-17", "040", 20, 18, 2)
			d.Trips.GTFSExpired = true
			return d
		}(),
		dailyDay("2026-12-18", "040", 20, 19, 1),
		dailyDay("2026-12-19", "040", 20, 17, 3), // Saturday
		dailyDay("2026-12-20", "040", 20, 18, 2), // Sunday
		func() stats.Day { // no daily schedule
			d := dailyDay("2026-12-21", "040", 20, 18, 2)
			d.Trips.ScheduleSource = stats.SourceGTFS
			d.Trips.ByLine[0].ScheduleSource = stats.SourceGTFS
			return d
		}(),
		func() stats.Day { // partial fixes
			d := dailyDay("2026-12-22", "040", 20, 18, 2)
			d.Hours[12].Fixes = 0
			return d
		}(),
	}
	f := Compute(days, time.Unix(1798420000, 0))
	if f.Version != 1 || f.City != "athens" || f.Timezone != stats.TZ || f.MinMeasured != 20 ||
		f.GeneratedAt != 1798420000 {
		t.Fatalf("header = %+v", f)
	}
	if f.Window != (Window{From: "2026-12-08", To: "2026-12-25", ListedDays: 9, UsedDays: 4}) {
		t.Fatalf("window = %+v", f.Window)
	}
	byDate := map[string]Day{}
	for _, d := range f.Days {
		byDate[d.Date] = d
	}
	for _, c := range []struct {
		date    string
		dayType string
		valid   bool
		reasons []string
	}{
		{"2026-12-08", "weekday", false, []string{"no_trips"}},
		{"2026-12-16", "weekday", false, []string{"missed_over_25pct"}},
		{"2026-12-25", "weekday", false, []string{"missed_over_25pct"}},
		{"2026-12-17", "weekday", true, []string{}},
		{"2026-12-18", "weekday", true, []string{}},
		{"2026-12-19", "weekend", true, []string{}},
		{"2026-12-20", "weekend", true, []string{}},
		{"2026-12-21", "weekday", false, []string{"no_daily_schedule"}},
		{"2026-12-22", "weekday", false, []string{"partial_fixes"}},
	} {
		got, ok := byDate[c.date]
		if !ok || got.DayType != c.dayType || got.Valid != c.valid || !reflect.DeepEqual(got.Reasons, c.reasons) {
			t.Errorf("%s day = %+v (found %v), want type %s valid %v reasons %v", c.date, got, ok, c.dayType, c.valid, c.reasons)
		}
	}
	l := lineOf(t, f, "040")
	if l.Weekday == nil || *l.Weekday != (Part{Days: 2, Planned: 40, Measured: 40, Missed: 3}) {
		t.Errorf("040 weekday = %+v", l.Weekday)
	}
	if l.Weekend == nil || *l.Weekend != (Part{Days: 2, Planned: 40, Measured: 40, Missed: 5}) {
		t.Errorf("040 weekend = %+v", l.Weekend)
	}
	if l.Bands != nil {
		t.Errorf("old days without bands gave %+v", l.Bands)
	}
}

// The line rows obey the same rules as web lineReliability(): the day must be valid, the row
// must come from oasa_daily, have no unmeasured trips and some run or partial trip.
func TestComputeLineRowRules(t *testing.T) {
	days := []stats.Day{
		dailyDay("2026-12-01", "A", 10, 9, 1), // weekday 10 measured
		dailyDay("2026-12-02", "A", 10, 9, 1), // weekday 20 measured total
		func() stats.Day { // unmeasured row is left out
			d := dailyDay("2026-12-03", "A", 10, 8, 1)
			d.Trips.ByLine[0].Unmeasured = 1
			d.Trips.TripCount = stats.TripCount{Planned: 10, Run: 8, Missed: 1, Unmeasured: 1}
			return d
		}(),
		func() stats.Day { // no run or partial trip: left out
			d := dailyDay("2026-12-04", "A", 10, 0, 0)
			d.Trips.TripCount = stats.TripCount{Planned: 100, Run: 95, Missed: 5}
			return d
		}(),
		func() stats.Day { // a gtfs row is left out, even on a mixed day
			d := dailyDay("2026-12-05", "B", 1, 1, 0) // Saturday
			row := dailyRow("A", 50, 50, 0, 0, 0)
			row.ScheduleSource = stats.SourceGTFS
			d.Trips.ByLine = append(d.Trips.ByLine, row)
			d.Trips.ScheduleSource = stats.SourceMixed
			d.Trips.TripCount = stats.TripCount{Planned: 51, Run: 51}
			return d
		}(),
		func() stats.Day { // Sunday: B has only 19 measured over the weekend -> null; C reaches 20
			d := baseDay("2026-12-06")
			b := dailyRow("B", 18, 17, 0, 1, 0)
			c := dailyRow("C", 20, 19, 0, 1, 0)
			d.Trips = &stats.Trips{GTFS: "g", ScheduleSource: stats.SourceDaily, MinCoverage: stats.MinCoverage,
				TripCount: stats.TripCount{Planned: 38, Run: 36, Missed: 2}, ByLine: []stats.TripLine{b, c}}
			return d
		}(),
	}
	f := Compute(days, time.Unix(0, 0))
	a := lineOf(t, f, "A")
	if a.Weekday == nil || *a.Weekday != (Part{Days: 2, Planned: 20, Measured: 20, Missed: 2}) {
		t.Errorf("A weekday = %+v", a.Weekday)
	}
	if a.Weekend != nil {
		t.Errorf("A weekend = %+v", a.Weekend)
	}
	b := lineOf(t, f, "B")
	if b.Weekday != nil || b.Weekend != nil {
		t.Errorf("B = %+v", b)
	}
	c := lineOf(t, f, "C")
	if c.Weekday != nil || c.Weekend == nil || *c.Weekend != (Part{Days: 1, Planned: 20, Measured: 20, Missed: 1}) {
		t.Errorf("C = %+v", c)
	}
}

func TestComputeBandsThreshold(t *testing.T) {
	var days []stats.Day
	for i, date := range []string{"2026-12-01", "2026-12-02", "2026-12-03", "2026-12-04", "2026-12-05"} {
		d := dailyDay(date, "X", 10, 9, 1)
		d.Trips.ByLine[0].Bands = []stats.BandCount{
			{Band: stats.BandEarly, Planned: 5, Run: 4, Missed: 1},
			{Band: stats.BandMidday, Planned: 5, Run: 5, Missed: 0},
		}
		if i == 4 {
			d.Trips.ByLine[0].Bands = nil // an old day adds no bands
		}
		days = append(days, d)
	}
	f := Compute(days, time.Unix(0, 0))
	l := lineOf(t, f, "X")
	if l.Bands == nil {
		t.Fatal("bands null with 20 measured in two bands")
	}
	if l.Bands.Early == nil || *l.Bands.Early != (Part{Days: 4, Planned: 20, Measured: 20, Missed: 4}) {
		t.Errorf("early = %+v", l.Bands.Early)
	}
	if l.Bands.Midday == nil || *l.Bands.Midday != (Part{Days: 4, Planned: 20, Measured: 20, Missed: 0}) {
		t.Errorf("midday = %+v", l.Bands.Midday)
	}
	if l.Bands.AMPeak != nil || l.Bands.PMPeak != nil || l.Bands.Evening != nil {
		t.Errorf("empty bands = %+v", l.Bands)
	}

	// Under 20 measured in every band: bands stays null.
	short := Compute(days[:3], time.Unix(0, 0))
	if got := lineOf(t, short, "X"); got.Bands != nil {
		t.Errorf("bands under threshold = %+v", got.Bands)
	}
}

func TestComputeWindowLatest28AndDeterministic(t *testing.T) {
	var days []stats.Day
	for i := 1; i <= 30; i++ {
		date := time.Date(2026, 11, i, 12, 0, 0, 0, time.UTC).Format("2006-01-02")
		days = append(days, dailyDay(date, "B", 1, 1, 0))
	}
	// Reverse input order: output must still be sorted and identical except generated_at.
	rev := make([]stats.Day, len(days))
	for i := range days {
		rev[len(days)-1-i] = days[i]
	}
	f1 := Compute(days, time.Unix(1798420000, 0))
	f2 := Compute(rev, time.Unix(1798420001, 0))
	if f1.GeneratedAt != 1798420000 || f2.GeneratedAt != 1798420001 {
		t.Fatalf("generated_at = %d %d", f1.GeneratedAt, f2.GeneratedAt)
	}
	if f1.Window != (Window{From: "2026-11-03", To: "2026-11-30", ListedDays: 28, UsedDays: 28}) {
		t.Fatalf("window = %+v", f1.Window)
	}
	f1.GeneratedAt, f2.GeneratedAt = 0, 0
	if !reflect.DeepEqual(f1, f2) {
		a, _ := json.Marshal(f1)
		b, _ := json.Marshal(f2)
		t.Fatalf("runs differ:\n%s\n%s", a, b)
	}
}

func TestComputeEmpty(t *testing.T) {
	f := Compute(nil, time.Unix(123, 0))
	if f.Version != 1 || f.City != "athens" || f.Window != (Window{}) ||
		f.Days == nil || len(f.Days) != 0 || f.Lines == nil || len(f.Lines) != 0 {
		b, _ := json.Marshal(f)
		t.Fatalf("empty = %s", b)
	}
}

func TestLoadDays(t *testing.T) {
	dir := t.TempDir()
	for _, date := range []string{"2026-12-02", "2026-12-01"} {
		b, _ := json.Marshal(dailyDay(date, "L", 20, 18, 2))
		if err := os.WriteFile(filepath.Join(dir, date+".json"), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(filepath.Join(dir, "index.json"), []byte(`{"days":[]}`), 0o644)
	days, err := LoadDays(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(days) != 2 || days[0].Date != "2026-12-01" || days[1].Date != "2026-12-02" {
		t.Fatalf("days = %+v", days)
	}
	os.WriteFile(filepath.Join(dir, "2026-12-03.json"), []byte("{bad"), 0o644)
	if _, err := LoadDays(dir); err == nil {
		t.Fatal("malformed day file accepted")
	}
	os.WriteFile(filepath.Join(dir, "2026-12-03.json"), []byte(`{"version":1,"date":"2026-12-04"}`), 0o644)
	if _, err := LoadDays(dir); err == nil {
		t.Fatal("date-mismatched day file accepted")
	}
	os.WriteFile(filepath.Join(dir, "2026-12-03.json"), []byte(`{"version":2,"date":"2026-12-03"}`), 0o644)
	if _, err := LoadDays(dir); err == nil {
		t.Fatal("version-mismatched day file accepted")
	}
	os.WriteFile(filepath.Join(dir, "2026-12-03.json"), []byte(`{"version":1,"date":"2026-12-03"}`), 0o644)
	if _, err := LoadDays(dir); err != nil {
		t.Fatalf("valid skeleton day rejected: %v", err)
	}
	if _, err := LoadDays(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("missing directory accepted")
	}
}

func TestComputeRejectsRowMissedOverMeasured(t *testing.T) {
	d := dailyDay("2026-12-01", "A", 20, 1, 25)
	d.Trips.ByLine[0].Partial = 5
	d.Trips.TripCount = stats.TripCount{Planned: 100, Run: 95, Missed: 2}
	d.Trips.ByLine[0].Missed = 25
	f := Compute([]stats.Day{d}, time.Unix(0, 0))
	if l := lineOf(t, f, "A"); l.Weekday != nil || l.Weekend != nil {
		t.Fatalf("malformed line row counted: %+v", l)
	}
}
