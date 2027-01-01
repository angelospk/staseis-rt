package gtfs

import (
	"bytes"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"
)

func load(t *testing.T) *Feed {
	t.Helper()
	f, err := LoadZip(writeZip(t, sampleFiles()), LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestLoadZipBasics(t *testing.T) {
	f := load(t)
	if len(f.Trips) != 3 {
		t.Fatalf("trips = %d, want 3 (single-stop trip dropped)", len(f.Trips))
	}
	if got := f.Stops[f.StopIndex("A")].Name; got != "ΠΕΙΡΑΙΑΣ" {
		t.Fatalf("BOM header not handled: stop A name %q", got)
	}
	// stop_code is the code on the stop sign («ΚΣ» in OASA notices), not the stop_id.
	if got := f.Stops[f.StopIndex("B")].Code; got != "040054" {
		t.Fatalf("stop B code %q", got)
	}
	if got := f.StopsByCode("040054"); !reflect.DeepEqual(got, []int32{f.StopIndex("B")}) {
		t.Fatalf("StopsByCode(040054) = %v", got)
	}
	if got := f.StopsByCode("01"); !reflect.DeepEqual(got, []int32{f.StopIndex("A"), f.StopIndex("C")}) {
		t.Fatalf("a code shared by two stops: %v", got)
	}
	if f.StopsByCode("B") != nil || f.StopsByCode("") != nil {
		t.Fatal("a stop_id or an empty code is no stop code")
	}
	t1 := f.Trip(f.TripIndex("t1"))
	if f.Headsign(t1) != "ΣΥΝΤΑΓΜΑ" {
		t.Fatalf("headsign %q not trimmed", f.Headsign(t1))
	}
	var ids []string
	for i := 0; i < f.NumStops(t1); i++ {
		st := f.StopTime(t1, i)
		ids = append(ids, f.Stops[st.Stop].ID)
	}
	if ids[0] != "A" || ids[1] != "B" || ids[2] != "C" {
		t.Fatalf("stop order %v, want A B C", ids)
	}
	if st := f.StopTime(t1, 0); st.Arr != 36000 || st.Dep != 36060 || st.Seq != 1 {
		t.Fatalf("first stop time %+v", st)
	}
	if f.Start(t1) != 36060 || f.End(t1) != 36600 {
		t.Fatalf("start/end %d %d", f.Start(t1), f.End(t1))
	}
	n1 := f.Trip(f.TripIndex("n1"))
	if f.Start(n1) != 24*3600+20*60 {
		t.Fatalf("24:20:00 parsed as %d", f.Start(n1))
	}
	// Shape points sorted by sequence.
	s := f.Shapes[f.ShapeIndex("S1")]
	if s.Points[0][0] != 37.94 || s.Points[2][0] != 37.96 {
		t.Fatalf("shape order %v", s.Points)
	}
	r := f.Routes[t1.Route]
	if r.ShortName != "040" || r.Type != 3 || r.Color != "153CE0" {
		t.Fatalf("route %+v", r)
	}
}

func TestPatternAndProfileDedup(t *testing.T) {
	f := load(t)
	t1, t2 := f.Trip(f.TripIndex("t1")), f.Trip(f.TripIndex("t2"))
	if t1.Pattern != t2.Pattern {
		t.Fatal("same stops should share a pattern")
	}
	if t1.Profile != t2.Profile {
		t.Fatal("same relative times should share a profile")
	}
	if len(f.Patterns) != 2 {
		t.Fatalf("patterns = %d, want 2", len(f.Patterns))
	}
}

func TestServiceActive(t *testing.T) {
	f := load(t)
	svc := f.Trip(f.TripIndex("t1")).Service
	day := func(s string) time.Time {
		d, _ := time.ParseInLocation("2006-01-02", s, Athens)
		return d
	}
	cases := map[string]bool{
		"2026-10-05": true,  // Monday
		"2026-10-06": false, // Tuesday
		"2026-07-13": false, // Monday removed by exception
		"2026-07-15": true,  // Wednesday added by exception
		"2026-10-12": true,  // Monday after end_date: an expired feed still runs by weekday
		"2026-10-13": false, // Tuesday after end_date
		"2026-06-29": true,  // Monday before start_date
	}
	for d, want := range cases {
		if got := f.ServiceActive(svc, day(d)); got != want {
			t.Errorf("%s: active=%v want %v", d, got, want)
		}
	}
	if got := f.FeedEnd().Format("2006-01-02"); got != "2026-10-06" {
		t.Errorf("feed end %s", got)
	}
}

// OSETH (Thessaloniki) publishes feeds with an empty calendar.txt: every service is a list of
// dates in calendar_dates.txt. When such a feed expires, the same weekday inside it must still
// say which lines run (as for a feed with a calendar), or no bus is polled until the next feed.
func TestServiceActiveCalendarLess(t *testing.T) {
	files := sampleFiles()
	files["calendar.txt"] = "service_id,monday,tuesday,wednesday,thursday,friday,saturday,sunday,start_date,end_date\n"
	files["calendar_dates.txt"] = "service_id,date,exception_type\n" +
		"day_1,20261005,1\n" + // Monday
		"day_1,20261012,1\n" + // Monday
		"day_1,20261014,1\n" + // Wednesday
		"day_1,20261013,2\n" // Tuesday removed (no effect: not added)
	f, err := LoadZip(writeZip(t, files), LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	svc := f.Trip(f.TripIndex("t1")).Service
	day := func(s string) time.Time {
		d, _ := time.ParseInLocation("2006-01-02", s, Athens)
		return d
	}
	cases := map[string]bool{
		"2026-10-05": true,  // Monday listed
		"2026-10-06": false, // Tuesday inside the feed, not listed
		"2026-10-14": true,  // Wednesday listed
		"2026-10-19": true,  // Monday after the feed: the Monday of 12 Oct stands in
		"2026-10-26": true,  // Monday two weeks after
		"2026-10-20": false, // Tuesday after the feed: 13 Oct has no service
		"2026-10-21": true,  // Wednesday after the feed: 14 Oct
		"2026-09-28": true,  // Monday before the feed: 5 Oct
	}
	for d, want := range cases {
		if got := f.ServiceActive(svc, day(d)); got != want {
			t.Errorf("%s: active=%v want %v", d, got, want)
		}
	}
	if got := f.FeedStart().Format("2006-01-02"); got != "2026-10-05" {
		t.Errorf("feed start %s, want the first listed date", got)
	}
	if got := f.FeedEnd().Format("2006-01-02"); got != "2026-10-14" {
		t.Errorf("feed end %s, want the last listed date", got)
	}
	if !f.Expired(day("2026-10-19").Add(12 * time.Hour)) {
		t.Error("19 Oct is after the feed: Expired must be true")
	}
}

func TestCandidateTrips(t *testing.T) {
	f := load(t)
	// Tuesday 00:30: n1 belongs to Monday's service day and runs 24:20-24:40.
	now := time.Date(2026, 10, 6, 0, 30, 0, 0, Athens)
	var got []string
	for _, c := range f.CandidateTrips("2", now, 15*60, 60*60) {
		got = append(got, f.Trip(c.Trip).ID+"@"+c.Day.Format("0102"))
	}
	if len(got) != 1 || got[0] != "n1@1005" {
		t.Fatalf("candidates %v, want [n1@1005]", got)
	}
	// Monday 10:30: t1 (10:01-10:10, +60 min after) and t2 (11:01, -15 min before? no: 10:46).
	now = time.Date(2026, 10, 5, 10, 30, 0, 0, Athens)
	got = nil
	for _, c := range f.CandidateTrips("040", now, 15*60, 60*60) {
		got = append(got, f.Trip(c.Trip).ID)
	}
	if len(got) != 1 || got[0] != "t1" {
		t.Fatalf("candidates %v, want [t1]", got)
	}
}

func TestLinesFilter(t *testing.T) {
	f, err := LoadZip(writeZip(t, sampleFiles()), LoadOptions{Lines: map[string]bool{"2": true}})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Trips) != 1 || f.Trip(0).ID != "n1" {
		t.Fatalf("filtered trips %d", len(f.Trips))
	}
}

// GTFS stop times count from "noon minus 12 h" of the service day, so on DST change days a
// 10:00:00 trip still runs at 10:00 on the wall clock (as upstream's wall-clock arithmetic does).
func TestServiceDayAcrossDST(t *testing.T) {
	f, err := LoadZip(writeZip(t, map[string]string{
		"stops.txt":  "stop_id,stop_name,stop_lat,stop_lon\nA,A,37.94,23.64\nB,B,37.95,23.65\n",
		"routes.txt": "route_id,route_short_name,route_long_name,route_type\nR,D,A - B,3\n",
		"trips.txt":  "route_id,service_id,trip_id\nR,sun,d1\nR,sun,n1\n",
		"stop_times.txt": "trip_id,arrival_time,departure_time,stop_id,stop_sequence\n" +
			"d1,10:00:00,10:00:00,A,1\nd1,10:10:00,10:10:00,B,2\n" +
			"n1,23:50:00,23:50:00,A,1\nn1,24:20:00,24:20:00,B,2\n",
		"calendar.txt": "service_id,monday,tuesday,wednesday,thursday,friday,saturday,sunday,start_date,end_date\n" +
			"sun,0,0,0,0,0,0,1,20260101,20271231\n",
	}), LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		now      time.Time
		trip     string
		date     string
		secsWant int
	}{
		{time.Date(2026, 10, 25, 10, 5, 0, 0, Athens), "d1", "20261025", 10*3600 + 300}, // EEST -> EET
		{time.Date(2027, 3, 28, 10, 5, 0, 0, Athens), "d1", "20270328", 10*3600 + 300},  // EET -> EEST
		{time.Date(2026, 10, 26, 0, 10, 0, 0, Athens), "n1", "20261025", 24*3600 + 600}, // after midnight
		{time.Date(2027, 3, 29, 0, 10, 0, 0, Athens), "n1", "20270328", 24*3600 + 600},
	} {
		cands := f.CandidateTrips("D", tc.now, 15*60, 0)
		if len(cands) != 1 || f.Trip(cands[0].Trip).ID != tc.trip {
			t.Fatalf("%v: %d candidates", tc.now, len(cands))
		}
		c := cands[0]
		if got := ServiceDate(c.Day); got != tc.date {
			t.Errorf("%v: service date %s, want %s", tc.now, got, tc.date)
		}
		if secs := int(tc.now.Sub(c.Day) / time.Second); secs != tc.secsWant {
			t.Errorf("%v: %d s into the service day, want %d", tc.now, secs, tc.secsWant)
		}
	}
}

// ShapesAround ignores the service day: a weekly variant the GTFS puts on the wrong weekday
// still counts at its time of day (#20). t1 (shape S1) runs Mondays 10:00-10:10.
func TestShapesAround(t *testing.T) {
	f := load(t)
	s1 := int32(-1)
	for i := range f.Shapes {
		if f.Shapes[i].ID == "S1" {
			s1 = int32(i)
		}
	}
	for _, c := range []struct {
		line string
		now  time.Time
		want bool
	}{
		{"040", time.Date(2026, 10, 7, 10, 30, 0, 0, Athens), true}, // Wednesday, t1's time of day
		{"040", time.Date(2026, 10, 7, 14, 0, 0, 0, Athens), false}, // Wednesday, long after t1
		{"040", time.Date(2026, 10, 7, 9, 30, 0, 0, Athens), false}, // before t1's padded start
		{"2", time.Date(2026, 10, 8, 0, 30, 0, 0, Athens), true},    // Thursday 00:30: n1 runs 24:20-24:40
		{"2", time.Date(2026, 10, 7, 22, 0, 0, 0, Athens), false},   // Wednesday 22:00
	} {
		if got := f.ShapesAround(c.line, c.now, 15*60, 60*60)[s1]; got != c.want {
			t.Errorf("%s at %s: %v, want %v", c.line, c.now.Format("Mon 15:04"), got, c.want)
		}
	}
}

func TestFeedBoundsCachingAndEdgeCases(t *testing.T) {
	t.Run("calendar-based", func(t *testing.T) {
		f := load(t)
		for i := 0; i < 3; i++ {
			if got := f.FeedStart().Format("2006-01-02"); got != "2026-07-06" {
				t.Fatalf("call %d: FeedStart = %s, want 2026-07-06", i, got)
			}
			if got := f.FeedEnd().Format("2006-01-02"); got != "2026-10-06" {
				t.Fatalf("call %d: FeedEnd = %s, want 2026-10-06", i, got)
			}
		}
		expired := time.Date(2026, 10, 12, 10, 0, 0, 0, Athens)
		if got := f.PlanningTime(expired).Format("2006-01-02"); got != "2026-10-05" {
			t.Fatalf("PlanningTime(%s) = %s, want 2026-10-05", expired.Format("2006-01-02"), got)
		}
	})

	t.Run("empty-literal", func(t *testing.T) {
		f := &Feed{}
		if !f.FeedStart().IsZero() || !f.FeedEnd().IsZero() {
			t.Fatalf("empty feed bounds = (%v, %v), want zero", f.FeedStart(), f.FeedEnd())
		}
		now := time.Date(2026, 10, 5, 10, 0, 0, 0, Athens)
		if got := f.PlanningTime(now); !got.Equal(now) {
			t.Fatalf("PlanningTime on empty feed = %v, want %v", got, now)
		}
	})

	t.Run("removal-only-exceptions", func(t *testing.T) {
		f := &Feed{
			Services:   []Service{{ID: "s1"}},
			Exceptions: map[int64]int8{int64(0)<<32 | 20261005: 2, int64(0)<<32 | 20261012: 2},
		}
		if !f.FeedStart().IsZero() || !f.FeedEnd().IsZero() {
			t.Fatalf("removal-only feed bounds = (%v, %v), want zero", f.FeedStart(), f.FeedEnd())
		}
	})

	t.Run("mixed-calendar-and-zero-date-service", func(t *testing.T) {
		f := &Feed{
			Services: []Service{
				{ID: "cal", Days: [7]bool{true}, Start: 20260706, End: 20261006},
				{ID: "exc_only"},
			},
			Exceptions: map[int64]int8{int64(1)<<32 | 20260801: 1},
		}
		// Exact existing behavior: zero Start on a subsequent service drives FeedStart to zero
		// because the feed is not calendarLess, while FeedEnd takes the calendar end_date.
		if !f.FeedStart().IsZero() {
			t.Fatalf("mixed feed FeedStart = %v, want zero", f.FeedStart())
		}
		if got := f.FeedEnd().Format("2006-01-02"); got != "2026-10-06" {
			t.Fatalf("mixed feed FeedEnd = %s, want 2026-10-06", got)
		}
		// Reverse order: zero-date service first, calendar service second.
		fRev := &Feed{
			Services: []Service{
				{ID: "exc_only"},
				{ID: "cal", Days: [7]bool{true}, Start: 20260706, End: 20261006},
			},
			Exceptions: map[int64]int8{int64(0)<<32 | 20260801: 1},
		}
		if got := fRev.FeedStart().Format("2006-01-02"); got != "2026-07-06" {
			t.Fatalf("mixed reversed FeedStart = %s, want 2026-07-06", got)
		}
		if got := fRev.FeedEnd().Format("2006-01-02"); got != "2026-10-06" {
			t.Fatalf("mixed reversed FeedEnd = %s, want 2026-10-06", got)
		}
	})

	t.Run("calendar-less-literal", func(t *testing.T) {
		f := &Feed{
			Services: []Service{{ID: "s1"}},
			Exceptions: map[int64]int8{
				int64(0)<<32 | 20261005: 1, // Monday
				int64(0)<<32 | 20261012: 1, // Monday
				int64(0)<<32 | 20261014: 1, // Wednesday
			},
		}
		if got := f.FeedStart().Format("2006-01-02"); got != "2026-10-05" {
			t.Fatalf("literal FeedStart = %s, want 2026-10-05", got)
		}
		if got := f.FeedEnd().Format("2006-01-02"); got != "2026-10-14" {
			t.Fatalf("literal FeedEnd = %s, want 2026-10-14", got)
		}
		// Expired Monday maps back into the feed.
		if !f.ServiceActive(0, ServiceDay(time.Date(2026, 10, 19, 12, 0, 0, 0, Athens))) {
			t.Fatal("expected service active on expired Monday")
		}
		if f.ServiceActive(0, ServiceDay(time.Date(2026, 10, 20, 12, 0, 0, 0, Athens))) {
			t.Fatal("expected service inactive on expired Tuesday")
		}
	})
}

func TestCandidateTripsShiftedPerDayMemoization(t *testing.T) {
	files := map[string]string{
		"stops.txt":  "stop_id,stop_name,stop_lat,stop_lon\nA,A,37.94,23.64\nB,B,37.95,23.65\n",
		"routes.txt": "route_id,route_short_name,route_long_name,route_type\nR,040,A - B,3\n",
		"trips.txt": "route_id,service_id,trip_id\n" +
			"R,mon,m_night\n" +
			"R,tue,t_early1\n" +
			"R,tue,t_early2\n" +
			"R,mon,m_early\n",
		"stop_times.txt": "trip_id,arrival_time,departure_time,stop_id,stop_sequence\n" +
			"m_night,24:20:00,24:20:00,A,1\nm_night,24:40:00,24:40:00,B,2\n" +
			"t_early1,00:25:00,00:25:00,A,1\nt_early1,00:45:00,00:45:00,B,2\n" +
			"t_early2,00:15:00,00:15:00,A,1\nt_early2,00:40:00,00:40:00,B,2\n" +
			"m_early,00:20:00,00:20:00,A,1\nm_early,00:40:00,00:40:00,B,2\n",
		"calendar.txt": "service_id,monday,tuesday,wednesday,thursday,friday,saturday,sunday,start_date,end_date\n" +
			"mon,1,0,0,0,0,0,0,20261001,20261031\n" +
			"tue,0,1,0,0,0,0,0,20261001,20261031\n",
	}
	f, err := LoadZip(writeZip(t, files), LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// Tuesday 00:30: today is Tuesday (t_early1, t_early2 active; m_early inactive),
	// yesterday is Monday (m_night active). Must not share memoized service state across days
	// and must keep file order within each day (t_early1 before t_early2 even though t_early2 starts earlier).
	now := time.Date(2026, 10, 6, 0, 30, 0, 0, Athens)
	var got []string
	for _, c := range f.CandidateTripsShifted("040", now, 15*60, 15*60, 0) {
		got = append(got, f.Trip(c.Trip).ID+"@"+ServiceDate(c.Day))
	}
	want := []string{"t_early1@20261006", "t_early2@20261006", "m_night@20261005"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("shift=0 candidates = %v, want %v", got, want)
	}

	// With shift=-1 on Tuesday 00:30: today uses Monday's calendar (m_early active, tue inactive),
	// yesterday uses Sunday's calendar (nothing active).
	got = nil
	for _, c := range f.CandidateTripsShifted("040", now, 15*60, 15*60, -1) {
		got = append(got, f.Trip(c.Trip).ID+"@"+ServiceDate(c.Day))
	}
	want = []string{"m_early@20261006"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("shift=-1 candidates = %v, want %v", got, want)
	}
}

func TestFeedBoundsConcurrentReads(t *testing.T) {
	// Exercise lazy bounds initialization under concurrent readers on an un-indexed literal feed.
	literal := &Feed{
		Services: []Service{{ID: "s0"}, {ID: "s1"}},
		Exceptions: map[int64]int8{
			int64(0)<<32 | 20261005: 1,
			int64(1)<<32 | 20261012: 1,
			int64(1)<<32 | 20261014: 1,
		},
	}
	loaded := load(t)
	now := time.Date(2026, 10, 19, 10, 30, 0, 0, Athens)
	day := ServiceDay(now)

	var wg sync.WaitGroup
	errs := make(chan error, 32)
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				if s := literal.FeedStart().Format("2006-01-02"); s != "2026-10-05" {
					errs <- fmt.Errorf("literal FeedStart = %s", s)
					return
				}
				if e := literal.FeedEnd().Format("2006-01-02"); e != "2026-10-14" {
					errs <- fmt.Errorf("literal FeedEnd = %s", e)
					return
				}
				if !literal.ServiceActive(1, day) {
					errs <- fmt.Errorf("literal ServiceActive(1, %v) = false", day)
					return
				}
				if got := loaded.CandidateTripsShifted("040", now, 15*60, 60*60, 0); len(got) != 1 {
					errs <- fmt.Errorf("loaded candidates = %d, want 1", len(got))
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

func TestSnapshotRoundTripBounds(t *testing.T) {
	files := sampleFiles()
	files["calendar.txt"] = "service_id,monday,tuesday,wednesday,thursday,friday,saturday,sunday,start_date,end_date\n"
	files["calendar_dates.txt"] = "service_id,date,exception_type\n" +
		"day_1,20261005,1\n" +
		"day_1,20261014,1\n"
	calLess, err := LoadZip(writeZip(t, files), LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		feed *Feed
	}{
		{"calendar-based", load(t)},
		{"calendar-less", calLess},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			if err := WriteSnapshot(&buf, tc.feed); err != nil {
				t.Fatal(err)
			}
			got, err := ReadSnapshot(bytes.NewReader(buf.Bytes()))
			if err != nil {
				t.Fatal(err)
			}
			if !got.FeedStart().Equal(tc.feed.FeedStart()) {
				t.Fatalf("FeedStart = %v, want %v", got.FeedStart(), tc.feed.FeedStart())
			}
			if !got.FeedEnd().Equal(tc.feed.FeedEnd()) {
				t.Fatalf("FeedEnd = %v, want %v", got.FeedEnd(), tc.feed.FeedEnd())
			}
			probe := ServiceDay(time.Date(2026, 10, 19, 10, 0, 0, 0, Athens))
			if got.ServiceActive(0, probe) != tc.feed.ServiceActive(0, probe) {
				t.Fatalf("ServiceActive mismatch after snapshot round-trip")
			}
		})
	}
}

func BenchmarkCandidateTripsShiftedCalendarLess(b *testing.B) {
	const (
		numServices = 50
		daysPerSvc  = 100 // 50 * 100 = 5,000 exceptions
		numTrips    = 2000
	)
	f := &Feed{
		Stops:      []Stop{{ID: "A"}, {ID: "B"}},
		Routes:     []Route{{ID: "R", ShortName: "040"}},
		Patterns:   []Pattern{{Stops: []int32{0, 1}, Seq: []int32{1, 2}}},
		Profiles:   []Profile{{Arr: []uint16{0, 600}}},
		Headsigns:  []string{"B"},
		Services:   make([]Service, numServices),
		Exceptions: make(map[int64]int8, numServices*daysPerSvc),
		Trips:      make([]Trip, numTrips),
	}
	baseDate := time.Date(2026, 7, 1, 0, 0, 0, 0, Athens)
	for s := 0; s < numServices; s++ {
		f.Services[s] = Service{ID: fmt.Sprintf("svc_%d", s)}
		for d := 0; d < daysPerSvc; d++ {
			date := yyyymmdd(baseDate.AddDate(0, 0, d))
			f.Exceptions[int64(s)<<32|int64(date)] = 1
		}
	}
	for i := 0; i < numTrips; i++ {
		f.Trips[i] = Trip{
			ID:      fmt.Sprintf("t_%d", i),
			Route:   0,
			Service: int32(i % numServices),
			Shape:   -1,
			Pattern: 0,
			Profile: 0,
			Base:    int32(6*3600 + (i%600)*60),
		}
	}
	f.index()

	// Expired date after the 100-day feed span so PlanningTime exercises bounds.
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, Athens)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		cands := f.CandidateTripsShifted("040", now, 15*60, 48*3600, 0)
		if len(cands) == 0 {
			b.Fatal("expected candidates")
		}
	}
}
