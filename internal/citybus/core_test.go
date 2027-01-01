package citybus

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
	"time"
)

// Ported from citybus-bridge test/core.test.ts and test/health.test.ts.

// A straight east-west route of 5 stops, ~0.9 km apart (0.01° lon at 35.3° N is ~908 m).
func lineRaw() *RawCity {
	codes := []string{"A", "B", "C", "D", "E"}
	var stops []RawStop
	var seq []RawSeq
	for i, c := range codes {
		stops = append(stops, RawStop{Code: c, Name: "S" + c, Latitude: 35.3, Longitude: Num(25.1 + float64(i)*0.01),
			LineCodes: []string{"1"}, RouteCodes: []string{"10"}})
		seq = append(seq, RawSeq{Sequence: i + 1, Code: c})
	}
	day := athensClock(time.Now().Unix()).Day
	var trips []RawTripRow
	for i, c := range []string{"A", "B", "C", "D"} {
		trips = append(trips, RawTripRow{ID: 7, Day: day, RouteCode: "10", StopCode: c, TripTime: []string{"10:00", "10:02", "10:04", "10:06"}[i]})
	}
	return &RawCity{
		Lines:     []RawLine{{Code: "1", Name: "ΓΡΑΜΜΗ 1", Color: "#D50000", TextColor: "#ffffff", Routes: []RawRouteRef{{Code: "10", Name: "A - E.", Direction: 1}}}},
		Stops:     stops,
		Sequences: map[string][]RawSeq{"10": seq},
		Points: map[string][]RawPoints{"1": {{RouteCode: "10", RoutePoints: []RawPoint{
			{Sequence: 1, Latitude: 35.3, Longitude: 25.1}, {Sequence: 2, Latitude: 35.3, Longitude: 25.14}}}}},
		Trips: map[string][]RawTripRow{"10": trips},
	}
}

func row(route, lat, lon string, mins int, vehicle string) LiveRow {
	return LiveRow{LineCode: "1", RouteCode: route, Latitude: mustNum(lat), Longitude: mustNum(lon), DepartureMins: Num(mins), VehicleCode: vehicle}
}

func mustNum(s string) Num {
	var n Num
	if err := n.UnmarshalJSON([]byte(`"` + s + `"`)); err != nil {
		panic(err)
	}
	return n
}

func TestNumReadsNumbersAndStrings(t *testing.T) {
	for in, want := range map[string]float64{`35.3`: 35.3, `"25.1389530000001"`: 25.1389530000001, `null`: 0, `""`: 0} {
		var n Num
		if err := n.UnmarshalJSON([]byte(in)); err != nil || float64(n) != want {
			t.Errorf("%s: got %v %v, want %v", in, float64(n), err, want)
		}
	}
	var n Num
	if err := n.UnmarshalJSON([]byte(`"abc"`)); err == nil {
		t.Error("a non-number string must fail")
	}
}

func TestTripTimesFollowStopOrder(t *testing.T) {
	rows := []RawTripRow{{ID: 1, Day: 1, RouteCode: "r", StopCode: "A", TripTime: "07:00"},
		{ID: 1, Day: 1, RouteCode: "r", StopCode: "X", TripTime: "07:01"},
		{ID: 1, Day: 1, RouteCode: "r", StopCode: "C", TripTime: "07:05"}}
	got := tripTimes([]string{"A", "B", "C", "A"}, rows)
	if want := []int{25200, NoTime, 25500, NoTime}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestTripTimesPastMidnightKeepGrowing(t *testing.T) {
	rows := []RawTripRow{{ID: 1, Day: 5, RouteCode: "r", StopCode: "A", TripTime: "23:55"},
		{ID: 1, Day: 5, RouteCode: "r", StopCode: "B", TripTime: "00:10"}}
	if got := tripTimes([]string{"A", "B"}, rows); !reflect.DeepEqual(got, []int{86100, 87000}) {
		t.Fatalf("got %v", got)
	}
}

func TestModelBasics(t *testing.T) {
	m := buildModel(lineRaw())
	r := m.Routes["10"]
	if r.Dir != 0 || r.Name != "A - E" || m.Lines[0].Color != "#d50000" {
		t.Fatalf("dir %d name %q color %q", r.Dir, r.Name, m.Lines[0].Color)
	}
	if got := math.Round(r.StopM[1] / 10); got != 91 {
		t.Fatalf("stop B at %v m", r.StopM[1])
	}
	if want := []int{36000, 36120, 36240, 36360, NoTime}; !reflect.DeepEqual(r.Trips[0].Times, want) {
		t.Fatalf("times %v", r.Trips[0].Times)
	}
	if r.Trips[0].ID != "7" {
		t.Fatalf("trip id %q", r.Trips[0].ID)
	}
}

func TestModelDropsUnusedStopsAndSortsLines(t *testing.T) {
	raw := lineRaw()
	raw.Stops = append(raw.Stops, RawStop{Code: "Z", Name: "nowhere", Latitude: 35, Longitude: 25})
	raw.Lines = append(raw.Lines, RawLine{Code: "02A", Name: "x", Color: "bad", TextColor: "", Routes: []RawRouteRef{{Code: "20", Name: "R", Direction: 2}}})
	raw.Sequences["20"] = []RawSeq{{Sequence: 2, Code: "C"}, {Sequence: 1, Code: "B"}}
	m := buildModel(raw)
	if _, ok := m.Stops["Z"]; ok {
		t.Fatal("a stop no route calls at must be left out")
	}
	if m.Lines[0].Code != "1" || m.Lines[1].Code != "02A" {
		t.Fatalf("line order %v %v", m.Lines[0].Code, m.Lines[1].Code)
	}
	l := m.LineByCode["02A"]
	if l.Color != "#1565c0" || l.TextColor != "#ffffff" {
		t.Fatalf("fallback colours %q %q", l.Color, l.TextColor)
	}
	r := m.Routes["20"]
	if r.Dir != 1 || !reflect.DeepEqual(r.Stops, []string{"B", "C"}) || len(r.Shape) != 2 {
		t.Fatalf("route 20: dir %d stops %v shape %v", r.Dir, r.Stops, r.Shape)
	}
	if !reflect.DeepEqual(m.Stops["B"].Lines, []string{"1", "02A"}) {
		t.Fatalf("stop B lines %v", m.Stops["B"].Lines)
	}
}

func TestProbeStopsCoverMiddleAndEnd(t *testing.T) {
	if got := probeStops(buildModel(lineRaw()), nil); !reflect.DeepEqual(got, []string{"C"}) {
		t.Fatalf("got %v", got) // C is both the middle and 2 from the end
	}
}

// Two lines, one route each, on separate streets.
func mk(code string, lat float64) []RawStop {
	var out []RawStop
	for i, s := range []string{"A", "B", "C", "D", "E"} {
		out = append(out, RawStop{Code: code + s, Name: s, Latitude: Num(lat), Longitude: Num(25.1 + float64(i)*0.01),
			LineCodes: []string{code}, RouteCodes: []string{code + "0"}})
	}
	return out
}

func seqOf(code string) []RawSeq {
	var out []RawSeq
	for i, s := range []string{"A", "B", "C", "D", "E"} {
		out = append(out, RawSeq{Sequence: i + 1, Code: code + s})
	}
	return out
}

func linesRaw(codes ...string) *RawCity {
	raw := &RawCity{Sequences: map[string][]RawSeq{}, Points: map[string][]RawPoints{}, Trips: map[string][]RawTripRow{}}
	for i, c := range codes {
		raw.Lines = append(raw.Lines, RawLine{Code: c, Name: c, Color: "#000000", TextColor: "#ffffff", Routes: []RawRouteRef{{Code: c + "0", Name: "R", Direction: 1}}})
		raw.Stops = append(raw.Stops, mk(c, 35.3+0.1*float64(i))...)
		raw.Sequences[c+"0"] = seqOf(c)
	}
	return raw
}

func TestProbeStopsSkipLines(t *testing.T) {
	m := buildModel(linesRaw("1", "2"))
	got := probeStops(m, nil)
	sort.Strings(got)
	if !reflect.DeepEqual(got, []string{"1C", "2C"}) {
		t.Fatalf("got %v", got)
	}
	if got := probeStops(m, map[string]bool{"2": true}); !reflect.DeepEqual(got, []string{"1C"}) {
		t.Fatalf("skip 2: %v", got)
	}
	if got := probeStops(m, map[string]bool{"1": true, "2": true}); len(got) != 0 {
		t.Fatalf("skip all: %v", got)
	}
}

func TestSightingsPlaceAndMaxAge(t *testing.T) {
	m := buildModel(lineRaw())
	rows := []LiveRow{row("10", "35.3", "25.11", 2, "v1"), row("10", "36.0", "25.11", 1, "far")}
	s := sightings(m, Board{Stop: "D", At: 1000, Rows: rows})
	if len(s) != 1 || s[0].ID != "v1" {
		t.Fatalf("sightings %v", s) // the bus 78 km off the shape is skipped
	}
	if s[0].Speed == nil || *s[0].Speed != 15 {
		t.Fatalf("speed %v", s[0].Speed) // 1.8 km in 120 s is 15 m/s: the cap
	}
	now := place(m, s[0], 1000)
	if now == nil || now.Kind != "gps" || m.Routes["10"].Stops[now.NextIdx] != "C" {
		t.Fatalf("placed now %+v", now)
	}
	later := place(m, s[0], 1120)
	// The estimate reaches the board's stop D; the map waits 15 s at B, which the bus is seen at,
	// then goes on at half speed (#145).
	if later.EstM <= s[0].ToM-30 || later.EstM > s[0].ToM {
		t.Fatalf("later est %v (to %v)", later.EstM, s[0].ToM)
	}
	if want := s[0].M + 7.5*105; later.Kind != "estimate" || math.Abs(later.M-want) > 1 {
		t.Fatalf("later shown at %v (%s), want %v", later.M, later.Kind, want)
	}
	if later.At != 1120 || now.At != 1000 {
		t.Fatalf("at: gps keeps the sighting time, estimate is now: %d %d", now.At, later.At)
	}
	if MaxAge != 120 || place(m, s[0], 1000+121) != nil {
		t.Fatal("a sighting older than 120 s must not be placed")
	}
}

func TestStopArrivalsLiveTakesNearestRun(t *testing.T) {
	m := buildModel(lineRaw())
	c := athensClock(time.Now().Unix())
	now := c.Midnight + 36000 - 600 // 09:50, today
	live := &Board{Stop: "B", At: now, Rows: []LiveRow{row("10", "35.3", "25.1", 12, "v1")}}
	a := stopArrivals(m, "B", live, nil, now)
	if len(a) != 1 || !a[0].Live || a[0].At-now != 720 {
		t.Fatalf("live: %+v", a) // the 10:02 run is that bus
	}
	none := stopArrivals(m, "B", nil, nil, now)
	if len(none) != 1 || none[0].Live || none[0].At-now != 720 || none[0].Trip != "7" {
		t.Fatalf("timetable: %+v", none)
	}
	if got := stopArrivals(m, "E", nil, nil, now); len(got) != 0 {
		t.Fatalf("the trip ends at E: %+v", got)
	}
}

// A board row at 0,0 has no GPS: citybus.gr made it from its timetable (vehicleCode is a trip key such
// as 20261107_0302_0000010_22_45). It is no bus; the timetable run stays, once.
func TestStopArrivalsNoGPSRowIsTimetable(t *testing.T) {
	m := buildModel(lineRaw())
	c := athensClock(time.Now().Unix())
	now := c.Midnight + 36000 - 600 // 09:50, today
	ghost := &Board{Stop: "B", At: now, Rows: []LiveRow{row("10", "0", "0", 12, "20261107_10_0000007_10_00")}}
	a := stopArrivals(m, "B", ghost, nil, now)
	if len(a) != 1 || a[0].Live || a[0].Vehicle != "" || a[0].Trip != "7" || a[0].At-now != 720 {
		t.Fatalf("no GPS: %+v", a)
	}
}

func TestStopArrivalsAroundMidnight(t *testing.T) {
	m := buildModel(lineRaw())
	c := athensClock(time.Now().Unix())
	r := m.Routes["10"]
	r.Trips = []Trip{{ID: "t1", Day: (c.Day + 1) % 7, Times: []int{600, 720, 840, 960, NoTime}}} // 00:10 tomorrow at A
	now := c.Midnight + 86400 - 600                                                              // 23:50 today
	a := stopArrivals(m, "B", nil, nil, now)
	if len(a) != 1 || a[0].At-now != 600+720 {
		t.Fatalf("tomorrow: %+v", a)
	}
	r.Trips = []Trip{{ID: "t2", Day: c.Day, Times: []int{86400 + 60, 86400 + 180, NoTime, NoTime, NoTime}}} // 24:01 today
	a = stopArrivals(m, "A", nil, nil, c.Midnight+86400)
	if len(a) != 1 || a[0].At-c.Midnight != 86460 {
		t.Fatalf("yesterday late: %+v", a)
	}
}

func TestStopArrivalsDropPassedLiveRows(t *testing.T) {
	m := buildModel(lineRaw())
	now := int64(10_000)
	for _, at := range []int64{now - 200, now - 61} {
		b := &Board{Stop: "B", At: at, Rows: []LiveRow{row("10", "35.3", "25.1", 1, "v1")}}
		for _, a := range stopArrivals(m, "B", b, nil, now) {
			if a.Live {
				t.Fatalf("board at %d: a passed bus shown as due: %+v", at, a)
			}
		}
	}
}

func TestLiveCityKeepsNewestSighting(t *testing.T) {
	m := buildModel(lineRaw())
	l := newLiveCity(m)
	b := func(lon string, at int64) Board {
		return Board{Stop: "D", At: at, Rows: []LiveRow{row("10", "35.3", lon, 3, "v")}}
	}
	l.add(b("25.12", 2000))
	l.add(b("25.11", 1990))
	if l.Buses["v"].Lon != 25.12 {
		t.Fatalf("lon %v", l.Buses["v"].Lon)
	}
	l.prune(2000 + 121)
	if len(l.Buses) != 0 || len(l.Boards) != 0 {
		t.Fatal("prune must drop sightings and boards older than 120 s")
	}
}

// A loop: out along A..C and back to A on the same street (A B C B A).
func loopRaw() *RawCity {
	var stops []RawStop
	for _, s := range []struct {
		c   string
		lon float64
	}{{"A", 25.1}, {"B", 25.11}, {"C", 25.12}} {
		stops = append(stops, RawStop{Code: s.c, Name: s.c, Latitude: 35.3, Longitude: Num(s.lon), LineCodes: []string{"L"}, RouteCodes: []string{"90"}})
	}
	var seq []RawSeq
	for i, c := range []string{"A", "B", "C", "B", "A"} {
		seq = append(seq, RawSeq{Sequence: i + 1, Code: c})
	}
	return &RawCity{
		Lines:     []RawLine{{Code: "L", Name: "LOOP", Color: "#000000", TextColor: "#ffffff", Routes: []RawRouteRef{{Code: "90", Name: "LOOP", Direction: 1}}}},
		Stops:     stops,
		Sequences: map[string][]RawSeq{"90": seq},
		Points: map[string][]RawPoints{"L": {{RouteCode: "90", RoutePoints: []RawPoint{
			{Sequence: 0, Latitude: 35.3, Longitude: 25.1}, {Sequence: 1, Latitude: 35.3, Longitude: 25.12}, {Sequence: 2, Latitude: 35.3, Longitude: 25.1}}}}},
	}
}

func TestProjectNeverBeforeMinM(t *testing.T) {
	shape := []LL{{35.3, 25.1}, {35.3, 25.12}, {35.3, 25.1}}
	cum := cumulative(shape)
	if p := project(shape, cum, LL{35.3, 25.11}, 3000); p.M < 3000 {
		t.Fatalf("m %v", p.M)
	}
}

func TestLoopStopMetresGrow(t *testing.T) {
	r := buildModel(loopRaw()).Routes["90"]
	if !reflect.DeepEqual(r.Stops, []string{"A", "B", "C", "B", "A"}) {
		t.Fatalf("stops %v", r.Stops)
	}
	for i := 1; i < len(r.StopM); i++ {
		if r.StopM[i] <= r.StopM[i-1] {
			t.Fatalf("stopM %v", r.StopM)
		}
	}
}

func TestLoopBusOnTheWayBack(t *testing.T) {
	m := buildModel(loopRaw())
	r := m.Routes["90"]
	// 1 min to B: the point is on both legs; 1 min fits the ~450 m back to B, not the ~1360 m via C.
	s := sightings(m, Board{Stop: "B", At: 1000, Rows: []LiveRow{{LineCode: "L", RouteCode: "90", Latitude: 35.3, Longitude: 25.115, DepartureMins: 1, VehicleCode: "v"}}})
	if len(s) != 1 || s[0].M <= r.StopM[2] || s[0].ToM != r.StopM[3] {
		t.Fatalf("sighting %+v stopM %v", s, r.StopM)
	}
}

func TestMotionStopsAtDueStop(t *testing.T) {
	m := buildModel(lineRaw())
	s := sightings(m, Board{Stop: "C", At: 1000, Rows: []LiveRow{row("10", "35.3", "25.1105", 2, "v")}})[0] // ~45 m past B
	mo := motion(place(m, s, 1000))
	// The path ends 20 m before the due stop C, where the map waits for it (#145).
	if len(mo.PathStops) != 0 {
		t.Fatalf("path stops %v (to %v)", mo.PathStops, s.ToM-s.M)
	}
	r := m.Routes["10"]
	if q := pointAt(r.Shape, r.Cum, s.ToM-20); len(mo.Path) > 0 && dist(mo.Path[len(mo.Path)-1], LL{q[0], q[1]}) > 1 {
		t.Fatalf("path ends at %v, want 20 m before C %v", mo.Path[len(mo.Path)-1], q)
	}
	if mo.PathBeyond != nil {
		t.Fatalf("path beyond %v", mo.PathBeyond)
	}
	if len(mo.Path) < 2 {
		t.Fatalf("path %v", mo.Path)
	}
}

func TestGeoHelpers(t *testing.T) {
	if d := dist(LL{35.3, 25.1}, LL{35.3, 25.11}); math.Abs(d-908) > 5 {
		t.Fatalf("dist %v", d)
	}
	if b := bearing(LL{35.3, 25.1}, LL{35.3, 25.11}); b != 90 {
		t.Fatalf("bearing %v", b)
	}
	if b := bearing(LL{35.3, 25.1}, LL{35.2, 25.1}); b != 180 {
		t.Fatalf("bearing %v", b)
	}
	if x, y := tileOf(35.3387, 25.1442, 13); x != 4668 || y != 3235 {
		t.Fatalf("tile %d %d", x, y)
	}
	shape := []LL{{35.3, 25.1}, {35.3, 25.11}, {35.3, 25.12}}
	cum := cumulative(shape)
	sl := slice(shape, cum, 100, cum[2]-100)
	if len(sl) != 3 || sl[1] != shape[1] {
		t.Fatalf("slice %v", sl)
	}
	if p := pointAt(shape, cum, -5); p != shape[0] {
		t.Fatalf("pointAt <0 %v", p)
	}
	if p := pointAt(shape, cum, 1e9); p != shape[2] {
		t.Fatalf("pointAt past end %v", p)
	}
	if c := candidates([]LL{{35.3, 25.1}, {35.3, 25.12}, {35.3, 25.1}}, cumulative([]LL{{35.3, 25.1}, {35.3, 25.12}, {35.3, 25.1}}), LL{35.3, 25.11}, 30); len(c) != 2 {
		t.Fatalf("a loop passes twice: %v", c)
	}
}

func TestAthensClock(t *testing.T) {
	// 2026-11-07 01:22:19 EET (UTC+2) is a Saturday.
	c := athensClock(time.Date(2026, 11, 6, 23, 22, 19, 0, time.UTC).Unix())
	if c.Date != "2026-11-07" || c.Day != 6 || c.Sec != 1*3600+22*60+19 {
		t.Fatalf("clock %+v", c)
	}
	if c.Midnight != time.Date(2026, 11, 6, 22, 0, 0, 0, time.UTC).Unix() {
		t.Fatalf("midnight %d", c.Midnight)
	}
}

// ---- line health ----

const D = 86400

func TestTimetableOnlyAfterSevenTrackedDays(t *testing.T) {
	if Days != 7 {
		t.Fatal("Days must be 7")
	}
	h := loadHealth(filepath.Join(t.TempDir(), "health.json"), 1000)
	if h.Since != 1000 || h.timetableOnly("91", 1000+6*D) || !h.timetableOnly("91", 1000+7*D) {
		t.Fatal("tracked under 7 days: never; at 7 days: yes")
	}
	h.saw("20", 1000+5*D)
	if h.timetableOnly("20", 1000+7*D) || !h.timetableOnly("20", 1000+12*D+1) {
		t.Fatal("live 2 days ago: no; last live over 7 days ago: yes")
	}
	h.saw("20", 1000+12*D+2)
	if h.timetableOnly("20", 1000+12*D+3) {
		t.Fatal("live again: back at once")
	}
	h.saw("20", 10)
	if h.LastLive["20"] != 1000+12*D+2 {
		t.Fatal("an older sighting never moves it back")
	}
}

func TestHealthSurvivesRestart(t *testing.T) {
	f := filepath.Join(t.TempDir(), "health.json")
	h := loadHealth(f, 500)
	h.saw("7", 600)
	if err := h.save(); err != nil {
		t.Fatal(err)
	}
	again := loadHealth(f, 9999)
	if again.Since != 500 || !reflect.DeepEqual(again.LastLive, map[string]int64{"7": 600}) {
		t.Fatalf("again %+v", again)
	}
	os.WriteFile(f, []byte("{not json"), 0o644)
	fresh := loadHealth(f, 7777)
	if fresh.Since != 7777 || len(fresh.LastLive) != 0 || fresh.FirstSeen == nil {
		t.Fatalf("fresh %+v", fresh)
	}
}

func TestHealthReadsBridgeFile(t *testing.T) {
	f := filepath.Join(t.TempDir(), "health.json")
	os.WriteFile(f, []byte(`{"since":1793972740,"lastLive":{"01":1794004952},"firstSeen":{"01":1793972992}}`), 0o644)
	h := loadHealth(f, 1)
	if h.Since != 1793972740 || h.LastLive["01"] != 1794004952 || h.FirstSeen["01"] != 1793972992 {
		t.Fatalf("%+v", h)
	}
}

func TestNewLineGetsOwnSevenDays(t *testing.T) {
	h := loadHealth(filepath.Join(t.TempDir(), "health.json"), 1000)
	h.track([]string{"1"}, 1000)
	h.track([]string{"1", "9"}, 1000+8*D) // line 9 is new on day 8
	if !h.timetableOnly("1", 1000+8*D) || h.timetableOnly("9", 1000+8*D) || !h.timetableOnly("9", 1000+15*D) {
		t.Fatal("line 9 gets its own 7 days")
	}
	h.track([]string{"9"}, 1000+20*D) // tracking start never moves on
	if !h.timetableOnly("9", 1000+20*D) {
		t.Fatal("first seen must not move")
	}
}

func TestGapFor(t *testing.T) {
	for probes, want := range map[int]int{61: 983, 30: 1000, 0: 1000, 200: 300, 1000: 250} {
		if got := gapFor(probes); got != want {
			t.Errorf("gapFor(%d) = %d, want %d", probes, got, want)
		}
	}
}

func TestOnePointShapeFallsBackToStops(t *testing.T) {
	raw := lineRaw()
	raw.Points["1"][0].RoutePoints = raw.Points["1"][0].RoutePoints[:1]
	r := buildModel(raw).Routes["10"]
	if len(r.Shape) != 5 || r.StopM[4] <= 0 {
		t.Fatalf("shape %v stopM %v", r.Shape, r.StopM)
	}
}

// Kavala 04 (2026-11-10): a loop whose shape starts ~27 m from its first stop and ends ~9 m from it.
// The first stop must sit at the start, not at the end with every later stop squeezed after it.
func TestLoopFirstStopNearerTheShapeEnd(t *testing.T) {
	raw := loopRaw()
	raw.Points["L"][0].RoutePoints = []RawPoint{
		{Sequence: 0, Latitude: 35.3, Longitude: 25.1003}, {Sequence: 1, Latitude: 35.3, Longitude: 25.12},
		{Sequence: 2, Latitude: 35.3, Longitude: 25.1001}}
	r := buildModel(raw).Routes["90"]
	if r.StopM[0] > 50 {
		t.Fatalf("first stop at %v m of %v: stopM %v", r.StopM[0], r.Cum[len(r.Cum)-1], r.StopM)
	}
	for i := 1; i < len(r.StopM); i++ {
		if r.StopM[i] <= r.StopM[i-1] {
			t.Fatalf("stopM %v", r.StopM)
		}
	}
	if r.StopM[2] < 1700 || r.StopM[2] > 1850 { // C, the turn, ~1790 m along
		t.Fatalf("C at %v: stopM %v", r.StopM[2], r.StopM)
	}
}

// Out along one street and back along the next (11 m apart). B is 2 m from the way back and 9 m
// from the way out: the nearest point alone puts it on the way back and squeezes C after it.
func TestStopNearerTheWayBackStaysOnTheWayOut(t *testing.T) {
	var stops []RawStop
	for _, s := range []struct {
		c        string
		lat, lon float64
	}{{"A", 35.3, 25.1}, {"B", 35.30008, 25.11}, {"C", 35.3, 25.12}, {"D", 35.3001, 25.105}} {
		stops = append(stops, RawStop{Code: s.c, Name: s.c, Latitude: Num(s.lat), Longitude: Num(s.lon), LineCodes: []string{"L"}, RouteCodes: []string{"91"}})
	}
	var seq []RawSeq
	for i, c := range []string{"A", "B", "C", "D"} {
		seq = append(seq, RawSeq{Sequence: i + 1, Code: c})
	}
	raw := &RawCity{
		Lines:     []RawLine{{Code: "L", Name: "OUT AND BACK", Color: "#000000", TextColor: "#ffffff", Routes: []RawRouteRef{{Code: "91", Name: "X", Direction: 1}}}},
		Stops:     stops,
		Sequences: map[string][]RawSeq{"91": seq},
		Points: map[string][]RawPoints{"L": {{RouteCode: "91", RoutePoints: []RawPoint{
			{Sequence: 0, Latitude: 35.3, Longitude: 25.1}, {Sequence: 1, Latitude: 35.3, Longitude: 25.12},
			{Sequence: 2, Latitude: 35.3001, Longitude: 25.12}, {Sequence: 3, Latitude: 35.3001, Longitude: 25.1}}}}},
	}
	r := buildModel(raw).Routes["91"]
	if r.StopM[1] < 850 || r.StopM[1] > 960 { // B on the way out, ~908 m
		t.Fatalf("B at %v: stopM %v", r.StopM[1], r.StopM)
	}
	if r.StopM[2] < 1750 || r.StopM[2] > 1850 || r.StopM[3] < 3150 || r.StopM[3] > 3230 {
		t.Fatalf("stopM %v", r.StopM)
	}
}

// No order fits (the stops run against the shape): the old nearest-point walk still gives growing metres.
func TestStopsAgainstTheShapeFallBack(t *testing.T) {
	raw := lineRaw()
	raw.Points["1"][0].RoutePoints = []RawPoint{{Sequence: 1, Latitude: 35.3, Longitude: 25.14}, {Sequence: 2, Latitude: 35.3, Longitude: 25.1}}
	r := buildModel(raw).Routes["10"]
	if len(r.StopM) != 5 {
		t.Fatalf("stopM %v", r.StopM)
	}
	for i := 1; i < len(r.StopM); i++ {
		if r.StopM[i] < r.StopM[i-1] {
			t.Fatalf("stopM %v", r.StopM)
		}
	}
}

// Out and back on one street; three stops each ~4 m against the way out (codex review). Clamping a
// stop up to the one before it must not cut the chain: all three stay on one pass, not split.
func TestStopsSlightlyBackStayOnOnePass(t *testing.T) {
	shape := []LL{{35.3, 25.1}, {35.3, 25.12}, {35.3, 25.1}}
	cum := cumulative(shape)
	m := stopMetres(shape, cum, []LL{{35.3, 25.11}, {35.3, 25.10996}, {35.3, 25.10992}})
	if math.Abs(m[2]-m[0]) > 50 || m[1] < m[0] || m[2] < m[1] {
		t.Fatalf("stopM %v", m)
	}
}

// ---- estimated arrivals (rt#136 B): a stop with no board gets the tracked buses due at it ----

func estimated(a []Arrival) []Arrival {
	out := []Arrival{}
	for _, x := range a {
		if x.Estimate {
			out = append(out, x)
		}
	}
	return out
}

// near: within 2 s (metres along the shape are floats).
func near(got, want int64) bool { return got >= want-2 && got <= want+2 }

// A bus due at B in 1 min (the board of B said so): the stops after B get B's time plus the
// timetable's ride from B (2 min per stop), and that bus takes the timetable run of each stop.
func TestEstimatesAfterTheDueStopFollowTheTimetable(t *testing.T) {
	m := buildModel(lineRaw())
	now := athensClock(time.Now().Unix()).Midnight + 36000 - 60 // 09:59, today
	l := newLiveCity(m)
	l.add(Board{Stop: "B", At: now, Rows: []LiveRow{row("10", "35.3", "25.105", 1, "v1")}})
	placed := l.placed(now, "")
	for stop, want := range map[string]int64{"B": 60, "C": 180, "D": 300} {
		a := stopArrivals(m, stop, nil, placed, now)
		if len(a) != 1 || !a[0].Live || !a[0].Estimate || a[0].Vehicle != "v1" || a[0].At-now != want || a[0].Scheduled != nil || a[0].Lat == 0 {
			t.Fatalf("%s: want one estimate in %d s (the timetable run is that bus): %+v", stop, want, a)
		}
	}
	if a := stopArrivals(m, "E", nil, placed, now); len(a) != 0 {
		t.Fatalf("the trip ends at E: %+v", a)
	}
	if a := stopArrivals(m, "A", nil, placed, now); len(estimated(a)) != 0 {
		t.Fatalf("the bus has passed A: %+v", a)
	}
	// 100 s later the bus is past its due time and stands at B: C keeps B's time + 2 min, and B
	// itself (no longer ahead) gets no estimate.
	later := l.placed(now+100, "")
	if a := estimated(stopArrivals(m, "C", nil, later, now+100)); len(a) != 1 || a[0].At != now+180 {
		t.Fatalf("C, 100 s later: %+v", a)
	}
	if a := estimated(stopArrivals(m, "B", nil, later, now+100)); len(a) != 0 {
		t.Fatalf("B, 100 s later: %+v", a)
	}
}

// The stops between the bus and the stop it is due at count back from that time on the timetable.
func TestEstimatesBeforeTheDueStopCountBack(t *testing.T) {
	m := buildModel(lineRaw())
	now := athensClock(time.Now().Unix()).Midnight + 36000 - 60
	l := newLiveCity(m)
	l.add(Board{Stop: "D", At: now, Rows: []LiveRow{row("10", "35.3", "25.105", 6, "v1")}})
	placed := l.placed(now, "")
	for stop, want := range map[string]int64{"B": 120, "C": 240, "D": 360} {
		a := estimated(stopArrivals(m, stop, nil, placed, now))
		if len(a) != 1 || a[0].At-now != want {
			t.Fatalf("%s: want %d s: %+v", stop, want, a)
		}
	}
}

// A board, even an empty or a stale one, wins: no estimates are mixed in.
func TestBoardWinsOverEstimates(t *testing.T) {
	m := buildModel(lineRaw())
	now := athensClock(time.Now().Unix()).Midnight + 36000 - 60
	l := newLiveCity(m)
	l.add(Board{Stop: "B", At: now, Rows: []LiveRow{row("10", "35.3", "25.105", 1, "v1")}})
	placed := l.placed(now, "")
	a := stopArrivals(m, "C", &Board{Stop: "C", At: now - 60}, placed, now)
	if len(a) != 1 || a[0].Live || a[0].Estimate || a[0].Trip != "7" {
		t.Fatalf("empty board: %+v", a)
	}
	a = stopArrivals(m, "C", &Board{Stop: "C", At: now, Rows: []LiveRow{row("10", "35.3", "25.105", 4, "v1")}}, placed, now)
	if len(a) != 1 || !a[0].Live || a[0].Estimate || a[0].At-now != 240 {
		t.Fatalf("board row: %+v", a)
	}
}

// Nothing later than 60 min is estimated.
func TestEstimatesStopAtOneHour(t *testing.T) {
	m := buildModel(lineRaw())
	now := athensClock(time.Now().Unix()).Midnight + 36000 - 60
	l := newLiveCity(m)
	l.add(Board{Stop: "B", At: now, Rows: []LiveRow{row("10", "35.3", "25.105", 59, "v1")}})
	placed := l.placed(now, "")
	if a := estimated(stopArrivals(m, "B", nil, placed, now)); len(a) != 1 || a[0].At-now != 59*60 {
		t.Fatalf("B in 59 min: %+v", a)
	}
	if a := estimated(stopArrivals(m, "C", nil, placed, now)); len(a) != 0 {
		t.Fatalf("C in 61 min: %+v", a)
	}
}

// A loop with no timetable: distance over the bus's speed. The bus is on its way out and due at C in
// 3 min (1362 m, 7.6 m/s): B is 454 m ahead (1 min) and again 908 m after C (2 more min).
func TestEstimatesOnALoopVisitTwiceByDistance(t *testing.T) {
	m := buildModel(loopRaw())
	now := int64(1_000_000)
	l := newLiveCity(m)
	l.add(Board{Stop: "C", At: now, Rows: []LiveRow{{LineCode: "L", RouteCode: "90", Latitude: 35.3, Longitude: 25.105, DepartureMins: 3, VehicleCode: "v"}}})
	placed := l.placed(now, "")
	a := stopArrivals(m, "B", nil, placed, now)
	if len(a) != 2 || !a[0].Estimate || !a[1].Estimate || a[0].Vehicle != "v" || !near(a[0].At-now, 60) || !near(a[1].At-now, 300) {
		t.Fatalf("B twice: %+v", a)
	}
	if a := stopArrivals(m, "C", nil, placed, now); len(a) != 1 || a[0].At-now != 180 {
		t.Fatalf("C: %+v", a)
	}
	if a := stopArrivals(m, "A", nil, placed, now); len(a) != 0 {
		t.Fatalf("A is behind the bus, and the trip ends there: %+v", a)
	}
}

// A bus with no speed (too near its due stop to tell) is taken at 6 m/s.
func TestEstimatesDefaultSpeed(t *testing.T) {
	m := buildModel(loopRaw())
	now := int64(1_000_000)
	l := newLiveCity(m)
	l.add(Board{Stop: "B", At: now, Rows: []LiveRow{{LineCode: "L", RouteCode: "90", Latitude: 35.3, Longitude: 25.1095, DepartureMins: 0, VehicleCode: "v"}}})
	placed := l.placed(now, "")
	if len(placed) != 1 || placed[0].S.Speed != nil {
		t.Fatalf("placed %+v", placed)
	}
	if a := stopArrivals(m, "C", nil, placed, now); len(a) != 1 || !a[0].Estimate || !near(a[0].At-now, 151) {
		t.Fatalf("C, 908 m after B at 6 m/s: %+v", a)
	}
}

// Before the due stop, the trip that fits is the one nearest the bus at the due stop (where its time
// is known), not at the asked stop: rides differ from trip to trip (codex).
func TestEstimatesCountBackOnTheTripNearestAtTheDueStop(t *testing.T) {
	m := buildModel(lineRaw())
	c := athensClock(time.Now().Unix())
	now := c.Midnight + 36000 // 10:00, today
	hm := func(h, m int) int { return h*3600 + m*60 }
	m.Routes["10"].Trips = []Trip{
		{ID: "slow", Day: c.Day, Times: []int{hm(10, 15), hm(10, 17), hm(10, 19), hm(10, 30), NoTime}}, // at C 1 min off the bus's time at D
		{ID: "fits", Day: c.Day, Times: []int{hm(10, 10), hm(10, 12), hm(10, 14), hm(10, 20), NoTime}}, // at D when the bus is
	}
	l := newLiveCity(m)
	l.add(Board{Stop: "D", At: now, Rows: []LiveRow{row("10", "35.3", "25.105", 20, "v1")}})
	a := estimated(stopArrivals(m, "C", nil, l.placed(now, ""), now))
	if len(a) != 1 || a[0].At-now != 20*60-6*60 {
		t.Fatalf("C: want 6 min before D (the 10:20 trip): %+v", a)
	}
}

// With no timetable too, a stop before the due stop is never sooner than the bus can drive there
// (15 m/s): C in 1 min is 1771 m ahead, B is 863 m ahead (codex).
func TestEstimatesByDistanceNeverFasterThanTheCap(t *testing.T) {
	m := buildModel(loopRaw())
	now := int64(1_000_000)
	l := newLiveCity(m)
	l.add(Board{Stop: "C", At: now, Rows: []LiveRow{{LineCode: "L", RouteCode: "90", Latitude: 35.3, Longitude: 25.1005, DepartureMins: 1, VehicleCode: "v"}}})
	a := stopArrivals(m, "B", nil, l.placed(now, ""), now)
	if len(a) == 0 || !a[0].Estimate || !near(a[0].At-now, 58) {
		t.Fatalf("B: want 863 m at 15 m/s, not its share of the minute (29 s): %+v", a)
	}
}

// A bus seen twice at the same point is standing: it is not moved on at a board speed (#139).
func TestLiveCityStandingBusIsNotMovedOn(t *testing.T) {
	m := buildModel(lineRaw())
	l := newLiveCity(m)
	b := func(at int64) Board {
		return Board{Stop: "D", At: at, Rows: []LiveRow{row("10", "35.3", "25.11", 2, "v")}}
	}
	l.add(b(1000))
	if l.Buses["v"].Speed == nil {
		t.Fatal("the first sighting keeps its board speed")
	}
	l.add(b(1030))
	if l.Buses["v"].Speed != nil {
		t.Fatalf("a bus at the same point 30 s later is standing: speed %v", *l.Buses["v"].Speed)
	}
	p := l.placed(1060, "")
	if len(p) != 1 || p[0].M != l.Buses["v"].M || p[0].Kind != "gps" {
		t.Fatalf("a standing bus stays at its sighting: %+v", p)
	}
}

// A bus never goes back on the map: a new sighting behind the last shown point holds the bus
// there; a sighting far behind (> 300 m) is taken as it is (#139).
func TestLiveCityPlacedNeverGoesBack(t *testing.T) {
	m := buildModel(lineRaw())
	r := m.Routes["10"]
	l := newLiveCity(m)
	b := func(lon string, at int64) Board {
		return Board{Stop: "D", At: at, Rows: []LiveRow{row("10", "35.3", lon, 2, "v")}}
	}
	l.add(b("25.11", 1000))
	first := l.placed(1120, "")[0] // 15 s at B, then on at 7.5 m/s: ~1695 m
	l.add(b("25.118", 1125))       // ~1634 m: behind the shown point
	held := l.placed(1125, "")[0]
	if held.M < first.M {
		t.Fatalf("went back from %.0f to %.0f", first.M, held.M)
	}
	if q := pointAt(r.Shape, r.Cum, held.M); held.Lat != q[0] || held.Lon != q[1] {
		t.Fatalf("held point %v,%v is not the shape at %.0f", held.Lat, held.Lon, held.M)
	}
	l.add(b("25.10", 1130)) // far behind: a real reset
	if p := l.placed(1130, "")[0]; p.M > 100 {
		t.Fatalf("a sighting > 300 m behind is taken as it is: %.0f", p.M)
	}
}

// The shown point is on the route's shape, also for a fresh GPS sighting off it (#139).
func TestPlaceIsOnTheShape(t *testing.T) {
	m := buildModel(lineRaw())
	s := sightings(m, Board{Stop: "D", At: 1000, Rows: []LiveRow{row("10", "35.3004", "25.11", 2, "v")}})
	p := place(m, s[0], 1000)
	if p == nil || p.Kind != "gps" || p.Lat != 35.3 {
		t.Fatalf("a GPS point 45 m off the shape is shown on it: %+v", p)
	}
}

// Boards come every ~10 s: a bus standing for 20 s over several sightings is standing (#139, review).
func TestLiveCityStandingOverShortSightings(t *testing.T) {
	m := buildModel(lineRaw())
	l := newLiveCity(m)
	at := func(lon string, ts int64) {
		l.add(Board{Stop: "D", At: ts, Rows: []LiveRow{row("10", "35.3", lon, 2, "v")}})
	}
	at("25.11", 1000)
	at("25.11", 1010)
	if l.Buses["v"].Speed == nil {
		t.Fatal("10 s at one point is not standing yet")
	}
	at("25.11", 1020)
	at("25.11", 1030)
	if l.Buses["v"].Speed != nil {
		t.Fatal("30 s at one point over 10 s sightings is standing")
	}
	at("25.112", 1040) // it moves on (~180 m)
	if l.Buses["v"].Speed == nil {
		t.Fatal("a bus that moves on gets its board speed back")
	}
}

// A standing bus that an estimate had moved on stays where the map showed it: it never goes back (#145).
func TestLiveCityStandingBusIsHeldNotPulledBack(t *testing.T) {
	m := buildModel(lineRaw())
	l := newLiveCity(m)
	at := func(ts int64) {
		l.add(Board{Stop: "D", At: ts, Rows: []LiveRow{row("10", "35.3", "25.105", 2, "v")}}) // ~454 m
	}
	at(1000)
	first := l.placed(1015, "")[0] // moved on ~225 m
	at(1010)
	l.placed(1019, "")
	at(1020)
	if l.Buses["v"].Speed != nil {
		t.Fatal("20 s at one point is standing")
	}
	p := l.placed(1020, "")[0]
	if p.M < first.M {
		t.Fatalf("standing bus went back from %.0f to %.0f", first.M, p.M)
	}
	if p.EstM != l.Buses["v"].M {
		t.Fatalf("stop ETAs count from the standing point %.0f, not %.0f", l.Buses["v"].M, p.EstM)
	}
}

// The map never runs a bus past the next stop ahead of its sighting: a board of that stop would
// pull it back. ETAs still use the estimate without the cap (#145).
func TestLiveCityMapWaitsBeforeTheNextStop(t *testing.T) {
	m := buildModel(lineRaw())
	l := newLiveCity(m)
	l.add(Board{Stop: "D", At: 1000, Rows: []LiveRow{row("10", "35.3", "25.105", 2, "v")}}) // ~454 m, B at ~908 m
	p := l.placed(1040, "")[0]                                                              // 15 m/s: ~1054 m
	if math.Abs(p.M-(908-20)) > 1 {
		t.Fatalf("shown at %.0f, want 20 m before B (~908 m), which no board has seen it pass", p.M)
	}
	if p.EstM < 1000 {
		t.Fatalf("ETAs use the estimate without the cap: %.0f", p.EstM)
	}
	// B is reached at ~29 s; after 15 s there it goes on at half speed: ~888 + 7.5*16 at 60 s.
	if p := l.placed(1060, "")[0]; p.M < 908 || p.M > 888+7.5*17 {
		t.Fatalf("after 15 s at B the bus goes on slowly: %.0f", p.M)
	}
}

// A board of the nearer stop still lists the bus: the map does not pull it back (#145).
func TestLiveCityNearerBoardDoesNotPullBack(t *testing.T) {
	m := buildModel(lineRaw())
	l := newLiveCity(m)
	l.add(Board{Stop: "D", At: 1000, Rows: []LiveRow{row("10", "35.3", "25.105", 2, "v")}}) // ~454 m
	first := l.placed(1035, "")[0]
	l.add(Board{Stop: "B", At: 1040, Rows: []LiveRow{row("10", "35.3", "25.1085", 1, "v")}}) // ~771 m, due at B
	p := l.placed(1040, "")[0]
	if p.M < first.M {
		t.Fatalf("went back from %.0f to %.0f", first.M, p.M)
	}
}

// The held point never passes the stop the newest board says the bus is still due at (#139, review).
func TestLiveCityHoldStopsBeforeTheDueStop(t *testing.T) {
	m := buildModel(lineRaw())
	l := newLiveCity(m)
	l.add(Board{Stop: "D", At: 1000, Rows: []LiveRow{row("10", "35.3", "25.11", 2, "v")}})
	l.placed(1060, "")                                                                      // moved on to ~1808 m, just before C (~1815 m)
	l.add(Board{Stop: "C", At: 1070, Rows: []LiveRow{row("10", "35.3", "25.118", 1, "v")}}) // due at C still
	p := l.placed(1070, "")[0]
	if p.M > l.Buses["v"].ToM-15 {
		t.Fatalf("held at %.0f, past the due stop at %.0f", p.M, l.Buses["v"].ToM)
	}
	if a := estimates("C", []Placed{p}, 1070); len(a) != 1 {
		t.Fatalf("stop C is still due: %+v", a)
	}
}

// A bus that crawls 10 m every 10 s is moving, not standing: standing counts from where it stopped (#139, review 2).
func TestLiveCityCrawlingBusIsNotStanding(t *testing.T) {
	m := buildModel(lineRaw())
	l := newLiveCity(m)
	for i, lon := range []string{"25.11", "25.1101", "25.1102", "25.1103", "25.1104"} { // ~9 m apart
		l.add(Board{Stop: "D", At: 1000 + int64(i)*10, Rows: []LiveRow{row("10", "35.3", lon, 2, "v")}})
	}
	if l.Buses["v"].Speed == nil {
		t.Fatal("36 m in 40 s is moving")
	}
}

// Stop ETAs come from where the bus is, not from where the map holds it (#139, review 2).
func TestEstimatesIgnoreTheHold(t *testing.T) {
	m := buildModel(lineRaw())
	l := newLiveCity(m)
	l.add(Board{Stop: "D", At: 1000, Rows: []LiveRow{row("10", "35.3", "25.105", 2, "v")}})  // ~454 m
	l.placed(1035, "")                                                                       // moved on at 15 m/s; the map waits 20 m before B (~908 m)
	l.add(Board{Stop: "D", At: 1040, Rows: []LiveRow{row("10", "35.3", "25.1085", 2, "v")}}) // ~771 m, before B
	p := l.placed(1040, "")[0]
	if p.M < 880 {
		t.Fatalf("the map holds the bus: %.0f", p.M)
	}
	if a := estimates("B", []Placed{p}, 1040); len(a) != 1 {
		t.Fatalf("stop B is still ahead of the bus: %+v", a)
	}
}

// The path the client drives ends where the map waits, 20 m before the next stop: a client that
// drove on to the board's stop would be pulled back at the next update (#145).
func TestMotionEndsWhereTheMapWaits(t *testing.T) {
	m := buildModel(lineRaw())
	l := newLiveCity(m)
	l.add(Board{Stop: "D", At: 1000, Rows: []LiveRow{row("10", "35.3", "25.105", 2, "v")}}) // ~454 m, B at ~908 m
	p := l.placed(1000, "")[0]
	r := m.Routes["10"]
	mo := motion(&p)
	if len(mo.Path) < 2 || mo.PathBeyond != nil {
		t.Fatalf("a path up to B and nothing beyond it: %+v", mo)
	}
	last := mo.Path[len(mo.Path)-1]
	if q := pointAt(r.Shape, r.Cum, r.StopM[1]-20); dist(last, LL{q[0], q[1]}) > 1 {
		t.Fatalf("path ends at %v, want 20 m before B %v", last, q)
	}
	if mo.Speed == nil {
		t.Fatal("the path keeps the board speed")
	}
	if w := l.placed(1040, "")[0]; motion(&w).Path != nil {
		t.Fatalf("waiting before B: no path on: %+v", motion(&w))
	}
}

// A bus seen 10 m before B has not passed it: the map waits there, so the board of B, which still
// lists it, does not pull it back (#145, review).
func TestLiveCityBusJustBeforeAStopWaitsThere(t *testing.T) {
	m := buildModel(lineRaw())
	l := newLiveCity(m)
	l.add(Board{Stop: "D", At: 1000, Rows: []LiveRow{row("10", "35.3", "25.10989", 2, "v")}}) // ~898 m, B at ~908 m
	first := l.placed(1012, "")[0]                                                            // waiting at B: < 15 s
	if first.M > 908 {
		t.Fatalf("shown at %.0f, past B which no board has seen it pass", first.M)
	}
	l.add(Board{Stop: "B", At: 1014, Rows: []LiveRow{row("10", "35.3", "25.10989", 1, "v")}}) // still due at B
	if p := l.placed(1014, "")[0]; p.M < first.M {
		t.Fatalf("went back from %.0f to %.0f", first.M, p.M)
	}
}

// The client drives the dot on from the last point shown; a new board with the same GPS point
// (the bus not yet standing) must not put it back behind where the client got to (#145, review 2).
func TestLiveCityHoldMovesOnWithTheClient(t *testing.T) {
	m := buildModel(lineRaw())
	l := newLiveCity(m)
	b := func(at int64) Board {
		return Board{Stop: "D", At: at, Rows: []LiveRow{row("10", "35.3", "25.105", 2, "v")}} // ~454 m, B at ~908 m
	}
	l.add(b(1000))
	first := l.placed(1000, "")[0]
	l.add(b(1010)) // same point 10 s later: not standing yet
	if l.Buses["v"].Speed == nil {
		t.Fatal("10 s at one point is not standing yet")
	}
	p := l.placed(1010, "")[0]
	if v := *l.Buses["v"].Speed; p.M < first.M+0.8*v*10 {
		t.Fatalf("shown at %.0f; the client drove on from %.0f at %.1f m/s for 10 s", p.M, first.M, v)
	}
	if p.M > 908-20+1 {
		t.Fatalf("shown at %.0f, past B", p.M)
	}
}

// The map waits at a stop for at most 15 s, then goes on at half speed to the next stop, where it
// waits again; never past the board's stop (#145: no 30-90 s freeze).
func TestMapAtWaitsAtMost15sPerStop(t *testing.T) {
	m := buildModel(lineRaw())
	r := m.Routes["10"]
	s := sightings(m, Board{Stop: "E", At: 1000, Rows: []LiveRow{row("10", "35.3", "25.105", 3, "v")}})[0] // ~454 m, due at E
	v := *s.Speed
	toB := (r.StopM[1] - 20 - s.M) / v
	for _, c := range []struct {
		age       float64
		want, end float64
	}{
		{toB / 2, s.M + v*toB/2, r.StopM[1] - 20},
		{toB + 10, r.StopM[1] - 20, r.StopM[1] - 20},
		{toB + 15 + 20, r.StopM[1] - 20 + v/2*20, r.StopM[2] - 20},
		{1e4, r.StopM[4], r.StopM[4]},
	} {
		got, end := mapAt(r, s, c.age)
		if math.Abs(got-c.want) > 1 || math.Abs(end-c.end) > 1 {
			t.Fatalf("age %.0f: at %.0f waiting at %.0f, want %.0f and %.0f", c.age, got, end, c.want, c.end)
		}
	}
}

// placed runs on every request: with no new board the map follows mapAt and never goes back; the
// hold does not move on again at each call (#145, review 3).
func TestLiveCityRepeatedPlacedFollowsMapAt(t *testing.T) {
	m := buildModel(lineRaw())
	l := newLiveCity(m)
	l.add(Board{Stop: "D", At: 1000, Rows: []LiveRow{row("10", "35.3", "25.105", 2, "v")}}) // ~454 m
	s, r := l.Buses["v"], m.Routes["10"]
	prev := -1.0
	for now := int64(1040); now <= 1110; now += 2 {
		p := l.placed(now, "")[0]
		want, _ := mapAt(r, s, float64(now-1000))
		if p.M < prev || math.Abs(p.M-want) > 1 {
			t.Fatalf("at %d: shown %.0f (before %.0f), want %.0f", now, p.M, prev, want)
		}
		prev = p.M
	}
}

// On a street driven out and back, a bus seen on the way back stays on the way back: the next
// board picks the pass that goes on from the last sighting, not the one its minutes fit best (#147).
func TestLiveCityKeepsTheLegOnAnOutAndBackStreet(t *testing.T) {
	m := buildModel(loopRaw()) // A 0, B 908, C 1815, B 2723, A 3630
	l := newLiveCity(m)
	r := func(stop string, at int64, lon float64, mins, secs int) Board {
		return Board{Stop: stop, At: at, Rows: []LiveRow{{LineCode: "L", RouteCode: "90", Latitude: 35.3, Longitude: Num(lon), DepartureMins: Num(mins), DepartureSeconds: Num(secs), VehicleCode: "v"}}}
	}
	l.add(r("A", 1000, 25.117, 4, 17)) // 1543 m to A on the way back: the way back (~2087 m)
	if m := l.Buses["v"].M; m < 2000 {
		t.Fatalf("first sighting on the way back: %.0f", m)
	}
	l.add(r("B", 1010, 25.115, 3, 47)) // 3:47 fits B from the way out (1362 m), but the bus is on the way back
	if s := l.Buses["v"]; s.M < 2200 || s.Against {
		t.Fatalf("the way back goes on at ~2269 m: %.0f against %v", s.M, s.Against)
	}
}

// A bus whose sightings go back along its route is not on it (citybus.gr lists it on its last run
// while it drives the way back): it is shown at its GPS point, with no estimate, hold or path (#147).
func TestLiveCityBusGoingAgainstItsRoute(t *testing.T) {
	m := buildModel(lineRaw())
	l := newLiveCity(m)
	l.add(Board{Stop: "D", At: 1000, Rows: []LiveRow{row("10", "35.3", "25.118", 2, "v")}}) // ~1634 m
	l.placed(1008, "")
	l.add(Board{Stop: "D", At: 1010, Rows: []LiveRow{row("10", "35.3", "25.116", 2, "v")}}) // ~1452 m: 182 m back
	s := l.Buses["v"]
	if !s.Against || s.Speed != nil {
		t.Fatalf("182 m back along the route is against it: against %v speed %v", s.Against, s.Speed)
	}
	p := l.placed(1015, "")[0]
	if math.Abs(p.M-s.M) > 1 || p.Kind != "gps" || p.Bearing != nil {
		t.Fatalf("shown at its GPS point, no bearing: %+v", p)
	}
	if mo := motion(&p); mo.Path != nil || mo.Speed != nil {
		t.Fatalf("no path to drive along: %+v", mo)
	}
}

// GPS noise and a new trip from the start of the route are not against it (#147).
func TestLiveCityNotAgainstForNoiseOrANewTrip(t *testing.T) {
	m := buildModel(lineRaw())
	for _, c := range []struct {
		lon  string
		what string
	}{{"25.1178", "18 m back is noise"}, {"25.1005", "45 m from the start is a new trip"}} {
		l := newLiveCity(m)
		l.add(Board{Stop: "D", At: 1000, Rows: []LiveRow{row("10", "35.3", "25.118", 2, "v")}})
		l.add(Board{Stop: "D", At: 1010, Rows: []LiveRow{row("10", "35.3", c.lon, 2, "v")}})
		if l.Buses["v"].Against {
			t.Fatalf("%s", c.what)
		}
	}
}

// A bus against its route gives no estimated arrivals at the stops of that route (#147).
func TestEstimatesSkipABusAgainstItsRoute(t *testing.T) {
	m := buildModel(lineRaw())
	l := newLiveCity(m)
	l.add(Board{Stop: "D", At: 1000, Rows: []LiveRow{row("10", "35.3", "25.118", 2, "v")}}) // ~1634 m
	l.add(Board{Stop: "D", At: 1010, Rows: []LiveRow{row("10", "35.3", "25.116", 2, "v")}}) // ~1452 m, against
	if a := estimates("C", l.placed(1010, ""), 1010); len(a) != 0 {
		t.Fatalf("C is not ahead of a bus going the other way: %+v", a)
	}
}

// A bus against its route stays so when the same GPS point comes again (another board, the same
// time or later); real progress along the route ends it (#147, review).
func TestLiveCityAgainstStaysUntilTheBusGoesOn(t *testing.T) {
	m := buildModel(lineRaw())
	l := newLiveCity(m)
	at := func(ts int64, lon string) {
		l.add(Board{Stop: "D", At: ts, Rows: []LiveRow{row("10", "35.3", lon, 2, "v")}})
	}
	at(1000, "25.118") // ~1634 m
	at(1010, "25.116") // ~1452 m: against
	at(1020, "25.116") // the same point again
	if s := l.Buses["v"]; !s.Against || s.Speed != nil {
		t.Fatalf("the same point keeps it against: %+v", s)
	}
	at(1030, "25.118") // ~180 m on along the route
	if s := l.Buses["v"]; s.Against {
		t.Fatal("going on along the route ends it")
	}
}

// A last sighting older than MaxAge is gone: it sets neither the pass nor against (#147, review).
func TestLiveCityOldSightingSetsNothing(t *testing.T) {
	m := buildModel(lineRaw())
	l := newLiveCity(m)
	l.add(Board{Stop: "D", At: 1000, Rows: []LiveRow{row("10", "35.3", "25.118", 2, "v")}})
	l.add(Board{Stop: "D", At: 1000 + MaxAge + 1, Rows: []LiveRow{row("10", "35.3", "25.116", 2, "v")}})
	if l.Buses["v"].Against {
		t.Fatal("a sighting older than MaxAge does not make the bus against its route")
	}
}

// Progress out of against counts from the furthest point back: a bus that goes on 20 m at a
// time is on its route again after 40 m (#147, review 2).
func TestLiveCityAgainstEndsAfterGradualProgress(t *testing.T) {
	m := buildModel(lineRaw())
	l := newLiveCity(m)
	at := func(ts int64, lon string) {
		l.add(Board{Stop: "D", At: ts, Rows: []LiveRow{row("10", "35.3", lon, 2, "v")}})
	}
	at(1000, "25.118")  // ~1634 m
	at(1010, "25.116")  // ~1452 m: against
	at(1020, "25.1162") // +18 m
	at(1030, "25.1164") // +36 m from the furthest point back
	if l.Buses["v"].Against {
		t.Fatal("36 m on from the furthest point back ends against")
	}
}

func TestStopVisitsIndexNormalAndFallbackParity(t *testing.T) {
	c := athensClock(time.Now().Unix())
	now := c.Midnight + 36000 - 600 // 09:50 today
	raw := &RawCity{
		Stops: []RawStop{
			{Code: "A", Name: "SA", Latitude: 35.3, Longitude: 25.1},
			{Code: "B", Name: "SB", Latitude: 35.3, Longitude: 25.11},
			{Code: "C", Name: "SC", Latitude: 35.3, Longitude: 25.12},
			{Code: "D", Name: "SD", Latitude: 35.3, Longitude: 25.13},
		},
		Lines: []RawLine{
			{Code: "3", Name: "L3", Routes: []RawRouteRef{{Code: "30", Name: "R30", Direction: 1}}},
			{Code: "1", Name: "L1", Routes: []RawRouteRef{{Code: "10", Name: "R10", Direction: 1}}},
			{Code: "2", Name: "L2", Routes: []RawRouteRef{{Code: "20", Name: "R20", Direction: 1}}},
		},
		Sequences: map[string][]RawSeq{
			"30": {{Sequence: 1, Code: "A"}, {Sequence: 2, Code: "B"}, {Sequence: 3, Code: "C"}},
			"10": {{Sequence: 1, Code: "B"}, {Sequence: 2, Code: "D"}},
			"20": {{Sequence: 1, Code: "A"}, {Sequence: 2, Code: "C"}, {Sequence: 3, Code: "B"}, {Sequence: 4, Code: "D"}},
		},
		Points: map[string][]RawPoints{},
		Trips: map[string][]RawTripRow{
			"30": {{ID: 301, Day: c.Day, RouteCode: "30", StopCode: "B", TripTime: "10:05"}},
			"10": {{ID: 101, Day: c.Day, RouteCode: "10", StopCode: "B", TripTime: "10:05"}},
			"20": {{ID: 201, Day: c.Day, RouteCode: "20", StopCode: "B", TripTime: "10:05"}},
		},
	}
	m := buildModel(raw)
	visits := m.StopVisits["B"]
	if len(visits) != 3 {
		t.Fatalf("expected 3 serving routes for B, got %d", len(visits))
	}
	wantCodes := []string{"10", "20", "30"}
	wantIndices := [][]int{{0}, {2}, {1}}
	for i, sv := range visits {
		if sv.Route.Code != wantCodes[i] || !reflect.DeepEqual(sv.Indices, wantIndices[i]) {
			t.Fatalf("visit %d: got route %q indices %v, want %q %v", i, sv.Route.Code, sv.Indices, wantCodes[i], wantIndices[i])
		}
	}
	got := stopArrivals(m, "B", nil, nil, now)
	fallback := *m
	fallback.StopVisits = nil
	want := stopArrivals(&fallback, "B", nil, nil, now)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("indexed arrivals differ from fallback:\ngot:  %+v\nwant: %+v", got, want)
	}
	if len(got) != 3 || got[0].Route != "10" || got[1].Route != "20" || got[2].Route != "30" {
		t.Fatalf("unexpected arrival route order: %+v", got)
	}
}

func TestStopVisitsLoopRouteRepeatedVisits(t *testing.T) {
	c := athensClock(time.Now().Unix())
	now := c.Midnight + 36000 - 600 // 09:50 today
	raw := &RawCity{
		Stops: []RawStop{
			{Code: "A", Name: "SA", Latitude: 35.3, Longitude: 25.1},
			{Code: "B", Name: "SB", Latitude: 35.3, Longitude: 25.11},
			{Code: "C", Name: "SC", Latitude: 35.3, Longitude: 25.12},
		},
		Lines: []RawLine{
			{Code: "1", Name: "Loop", Routes: []RawRouteRef{{Code: "10", Name: "Loop", Direction: 1}}},
		},
		Sequences: map[string][]RawSeq{
			"10": {
				{Sequence: 1, Code: "A"},
				{Sequence: 2, Code: "B"},
				{Sequence: 3, Code: "C"},
				{Sequence: 4, Code: "B"},
				{Sequence: 5, Code: "A"},
			},
		},
		Points: map[string][]RawPoints{},
		Trips: map[string][]RawTripRow{
			"10": {
				{ID: 1, Day: c.Day, RouteCode: "10", StopCode: "A", TripTime: "10:00"},
				{ID: 1, Day: c.Day, RouteCode: "10", StopCode: "B", TripTime: "10:05"},
				{ID: 1, Day: c.Day, RouteCode: "10", StopCode: "C", TripTime: "10:10"},
				{ID: 1, Day: c.Day, RouteCode: "10", StopCode: "B", TripTime: "10:15"},
				{ID: 1, Day: c.Day, RouteCode: "10", StopCode: "A", TripTime: "10:20"},
			},
		},
	}
	m := buildModel(raw)
	if visits := m.StopVisits["B"]; len(visits) != 1 || !reflect.DeepEqual(visits[0].Indices, []int{1, 3}) {
		t.Fatalf("loop stop B visits: got %+v, want indices [1 3]", visits)
	}
	if visits := m.StopVisits["A"]; len(visits) != 1 || !reflect.DeepEqual(visits[0].Indices, []int{0}) {
		t.Fatalf("loop stop A visits: got %+v, want indices [0] (terminal excluded)", visits)
	}

	gotB := stopArrivals(m, "B", nil, nil, now)
	if len(gotB) != 2 || gotB[0].At != c.Midnight+36300 || gotB[1].At != c.Midnight+36900 {
		t.Fatalf("loop stop B arrivals: %+v", gotB)
	}
	gotA := stopArrivals(m, "A", nil, nil, now)
	if len(gotA) != 1 || gotA[0].At != c.Midnight+36000 {
		t.Fatalf("loop stop A arrivals: %+v", gotA)
	}

	fallback := *m
	fallback.StopVisits = nil
	if !reflect.DeepEqual(gotB, stopArrivals(&fallback, "B", nil, nil, now)) {
		t.Fatalf("loop stop B mismatch vs fallback")
	}
	if !reflect.DeepEqual(gotA, stopArrivals(&fallback, "A", nil, nil, now)) {
		t.Fatalf("loop stop A mismatch vs fallback")
	}
}

func TestStopVisitsTerminalOnlyStop(t *testing.T) {
	m := buildModel(lineRaw())
	if m.StopVisits == nil {
		t.Fatal("buildModel must initialize StopVisits")
	}
	if visits := m.StopVisits["E"]; len(visits) != 0 {
		t.Fatalf("terminal-only stop E should have no visits, got %+v", visits)
	}
	c := athensClock(time.Now().Unix())
	now := c.Midnight + 36000 - 600
	if got := stopArrivals(m, "E", nil, nil, now); len(got) != 0 {
		t.Fatalf("terminal-only stop E arrivals: %+v", got)
	}
}

func TestStopArrivalsDirectModelLiteralFallback(t *testing.T) {
	c := athensClock(time.Now().Unix())
	now := c.Midnight + 36000 - 600 // 09:50 today
	m := &Model{
		Routes: map[string]*Route{
			"20": {
				Code:  "20",
				Line:  "2",
				Name:  "R20",
				Stops: []string{"A", "B", "C", "B", "E"},
				Trips: []Trip{{ID: "t20", Day: c.Day, Times: []int{36000, 36300, 36600, 36900, 37200}}},
			},
			"10": {
				Code:  "10",
				Line:  "1",
				Name:  "R10",
				Stops: []string{"B", "E"},
				Trips: []Trip{{ID: "t10", Day: c.Day, Times: []int{36300, 36600}}},
			},
		},
	}
	got := stopArrivals(m, "B", nil, nil, now)
	if len(got) != 3 {
		t.Fatalf("expected 3 arrivals from fallback scan, got %+v", got)
	}
	if got[0].Route != "10" || got[0].At != c.Midnight+36300 ||
		got[1].Route != "20" || got[1].At != c.Midnight+36300 ||
		got[2].Route != "20" || got[2].At != c.Midnight+36900 {
		t.Fatalf("unexpected fallback arrivals: %+v", got)
	}
	if term := stopArrivals(m, "E", nil, nil, now); len(term) != 0 {
		t.Fatalf("terminal stop E in fallback should have no arrivals, got %+v", term)
	}
}

func benchCityModel(nRoutes int, day int) *Model {
	const stopsPerRoute = 25
	const servingRoutes = 3
	raw := &RawCity{
		Stops:     []RawStop{{Code: "TARGET", Name: "Target", Latitude: 35.3, Longitude: 25.1}},
		Sequences: make(map[string][]RawSeq, nRoutes),
		Points:    map[string][]RawPoints{},
		Trips:     make(map[string][]RawTripRow, nRoutes),
	}
	for r := 0; r < nRoutes; r++ {
		lineCode := fmt.Sprintf("L%03d", r)
		routeCode := fmt.Sprintf("R%03d", r)
		raw.Lines = append(raw.Lines, RawLine{
			Code:   lineCode,
			Name:   lineCode,
			Routes: []RawRouteRef{{Code: routeCode, Name: "Headsign " + routeCode, Direction: 1}},
		})
		seq := make([]RawSeq, 0, stopsPerRoute)
		for s := 0; s < stopsPerRoute; s++ {
			var stopCode string
			if r < servingRoutes && s == 10 {
				stopCode = "TARGET"
			} else {
				stopCode = fmt.Sprintf("S%03d_%02d", r, s)
				raw.Stops = append(raw.Stops, RawStop{
					Code:      stopCode,
					Name:      stopCode,
					Latitude:  Num(35.3 + float64(r)*0.001),
					Longitude: Num(25.1 + float64(s)*0.001),
				})
			}
			seq = append(seq, RawSeq{Sequence: s + 1, Code: stopCode})
		}
		raw.Sequences[routeCode] = seq
		var trips []RawTripRow
		for tripIdx := 0; tripIdx < 20; tripIdx++ {
			baseMin := 8*60 + tripIdx*15
			id := int64(r*1000 + tripIdx + 1)
			for _, st := range seq[:len(seq)-1] {
				hh := (baseMin / 60) % 24
				mm := baseMin % 60
				trips = append(trips, RawTripRow{
					ID:        id,
					Day:       day,
					RouteCode: routeCode,
					StopCode:  st.Code,
					TripTime:  fmt.Sprintf("%02d:%02d", hh, mm),
				})
				baseMin++
			}
		}
		raw.Trips[routeCode] = trips
	}
	return buildModel(raw)
}

func BenchmarkStopArrivals(b *testing.B) {
	c := athensClock(time.Now().Unix())
	now := c.Midnight + 10*3600 // 10:00 today
	for _, nRoutes := range []int{50, 150, 300} {
		indexed := benchCityModel(nRoutes, c.Day)
		fallback := *indexed
		fallback.StopVisits = nil

		b.Run(fmt.Sprintf("indexed/routes=%d", nRoutes), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_ = stopArrivals(indexed, "TARGET", nil, nil, now)
			}
		})
		b.Run(fmt.Sprintf("fallback/routes=%d", nRoutes), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_ = stopArrivals(&fallback, "TARGET", nil, nil, now)
			}
		})
	}
}
