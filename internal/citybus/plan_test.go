package citybus

import (
	"fmt"
	"testing"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/plan"
)

// planModel: line 1 (route 10: stops A B C) and line 2 (route 20: stops C D E), city id "t".
// 2026-12-02 is a Wednesday (3), the day after is a Thursday (4).
func planModel() *Model {
	hm := func(h, m int) int { return h*3600 + m*60 }
	st := func(code string, lat, lon float64) *Stop {
		return &Stop{Code: code, Name: "S" + code, Lat: lat, Lon: lon}
	}
	return &Model{
		Stops: map[string]*Stop{
			"A": st("A", 38.00, 21.70), "B": st("B", 38.00, 21.71), "C": st("C", 38.00, 21.72),
			"D": st("D", 38.00, 21.73), "E": st("E", 38.00, 21.74),
		},
		Routes: map[string]*Route{
			"10": {Code: "10", Line: "1", Name: "A - C", Stops: []string{"A", "B", "C"},
				Shape: []LL{{38.0, 21.70}, {38.0, 21.72}},
				Trips: []Trip{
					{ID: "1", Day: 3, Times: []int{hm(8, 0), hm(8, 10), hm(8, 20)}},
					{ID: "2", Day: 4, Times: []int{hm(8, 0), hm(8, 10), hm(8, 20)}},    // tomorrow, not before 03:00: out
					{ID: "3", Day: 3, Times: []int{hm(23, 50), hm(24, 5), hm(24, 20)}}, // runs past midnight, in
					{ID: "4", Day: 4, Times: []int{hm(1, 0), hm(1, 10), hm(1, 20)}},    // D+1 before 03:00, in
					{ID: "5", Day: 3, Times: []int{hm(1, 0), hm(1, 10), hm(1, 20)}},    // D before 03:00: night of D-1, out
				}},
			"20": {Code: "20", Line: "2", Name: "C - E", Stops: []string{"C", "D", "E"},
				Trips: []Trip{
					{ID: "6", Day: 3, Times: []int{hm(9, 0), hm(9, 10), NoTime}},       // 2 timed calls, in
					{ID: "7", Day: 3, Times: []int{hm(9, 0), NoTime, NoTime}},          // 1 call: skipped
					{ID: "8", Day: 3, Times: []int{hm(10, 0), hm(9, 50), hm(10, 5)}},   // goes back: skipped
					{ID: "9", Day: 3, Times: []int{hm(11, 0), hm(11, 10), hm(11, 20)}}, // stop F not in the model: see below
				}},
		},
	}
}

func TestPlanInput(t *testing.T) {
	m := planModel()
	m.Routes["20"].Trips = m.Routes["20"].Trips[:3] // keep the fixture exact: trip 9 is for the unknown-stop test
	in, n, err := planInput(m, "t", "2026-12-02")
	if err != nil {
		t.Fatal(err)
	}
	wantRef := time.Date(2026, 12, 2, 0, 0, 0, 0, athensLoc)
	if in.Day != "2026-12-02" || !in.Ref.Equal(wantRef) {
		t.Fatalf("day %q ref %v, want 2026-12-02 %v", in.Day, in.Ref, wantRef)
	}
	if len(in.Stops) != 4 || len(in.Trips) != 4 {
		t.Fatalf("stops %d trips %d, want 4 and 4: %+v", len(in.Stops), len(in.Trips), in.Stops)
	}
	if n != (PlanCounts{Stops: 4, Trips: 4, Events: 11, Skipped: 2}) {
		t.Fatalf("counts %+v", n)
	}
	for i, id := range []string{"t:A", "t:B", "t:C", "t:D"} { // order of first use
		if in.Stops[i].ID != id || in.Stops[i].Station {
			t.Fatalf("stop %d = %+v, want %s", i, in.Stops[i], id)
		}
	}
	if s := in.Stops[0]; s.Lat != 38.00 || s.Lon != 21.70 {
		t.Fatalf("stop A at %v,%v", s.Lat, s.Lon)
	}
	got := func(i int) string {
		tr := in.Trips[i]
		s := fmt.Sprintf("%s %s %s %s %q %q", tr.Run, tr.Line, tr.Pattern, tr.Mode, tr.Headsign, tr.Line)
		for _, x := range tr.Times {
			s += fmt.Sprintf(" %s/%d/%d", in.Stops[x.Stop].ID, x.Arr, x.Dep)
		}
		return s
	}
	want := []string{
		`t:run:1:2026-12-02 t:1 t:10 bus "A - C" "t:1" t:A/28800/28800 t:B/29400/29400 t:C/30000/30000`,
		`t:run:3:2026-12-02 t:1 t:10 bus "A - C" "t:1" t:A/85800/85800 t:B/86700/86700 t:C/87600/87600`,
		`t:run:4:2026-12-03 t:1 t:10 bus "A - C" "t:1" t:A/90000/90000 t:B/90600/90600 t:C/91200/91200`,
		`t:run:6:2026-12-02 t:2 t:20 bus "C - E" "t:2" t:C/32400/32400 t:D/33000/33000`,
	}
	for i, w := range want {
		if g := got(i); g != w {
			t.Fatalf("trip %d\n got %s\nwant %s", i, g, w)
		}
	}
	if in.Trips[0].Shape < 0 || len(in.Shapes[in.Trips[0].Shape]) != 2 || in.Trips[0].Shape != in.Trips[1].Shape {
		t.Fatalf("route 10 shares one shape: %d %d of %d", in.Trips[0].Shape, in.Trips[1].Shape, len(in.Shapes))
	}
	if in.Trips[3].Shape != -1 {
		t.Fatalf("route 20 has no shape, got %d", in.Trips[3].Shape)
	}
	if st := plan.Build(in).Stats(); st.Trips != 4 || st.Events != 11 || st.Skipped != 0 {
		t.Fatalf("plan.Build stats %+v", st)
	}
}

func TestPlanInputDropsAnUnknownStop(t *testing.T) {
	m := planModel()
	m.Routes["20"].Trips = m.Routes["20"].Trips[3:] // only trip 9 on route 20
	m.Routes["20"].Stops = []string{"C", "F", "E"}  // F is no stop of the model
	in, n, err := planInput(m, "t", "2026-12-02")
	if err != nil {
		t.Fatal(err)
	}
	var run9 *plan.Trip
	for i := range in.Trips {
		if in.Trips[i].Run == "t:run:9:2026-12-02" {
			run9 = &in.Trips[i]
		}
	}
	if run9 == nil || len(run9.Times) != 2 || n.Skipped != 0 {
		t.Fatalf("trip 9 keeps its 2 known calls: %+v skipped %d", run9, n.Skipped)
	}
}

func TestPlanInputDaysAndErrors(t *testing.T) {
	m := planModel()
	in, _, err := planInput(m, "t", "2026-12-03") // Thursday: trip 2 (08:00) in; trip 4 (01:00) is before 03:00 of its own day; no Friday trips
	if err != nil {
		t.Fatal(err)
	}
	var runs []string
	for _, tr := range in.Trips {
		runs = append(runs, tr.Run)
	}
	if fmt.Sprint(runs) != "[t:run:2:2026-12-03]" {
		t.Fatalf("Thursday runs %v", runs)
	}
	if _, _, err := planInput(m, "t", "nope"); err == nil {
		t.Fatal("a bad date is an error")
	}
	if _, _, err := planInput(nil, "t", "2026-12-02"); err == nil {
		t.Fatal("no model is an error")
	}
}

// The clocks go back on Sunday 2026-10-25 at 04:00: Saturday's service day is 25 h long, and a
// trip on Sunday's sign at 01:00 leaves 25 h after Saturday's reference (not 26 h).
func TestPlanInputOnTheNightTheClocksChange(t *testing.T) {
	m := &Model{
		Stops: map[string]*Stop{"A": {Code: "A", Lat: 38, Lon: 21.7}, "B": {Code: "B", Lat: 38, Lon: 21.71}},
		Routes: map[string]*Route{"10": {Code: "10", Line: "1", Stops: []string{"A", "B"},
			Trips: []Trip{{ID: "1", Day: 0, Times: []int{3600, 3900}}}}},
	}
	in, _, err := planInput(m, "t", "2026-10-24")
	if err != nil {
		t.Fatal(err)
	}
	if len(in.Trips) != 1 || in.Trips[0].Times[0].Dep != 90000 || in.Trips[0].Run != "t:run:1:2026-10-25" {
		t.Fatalf("trips %+v", in.Trips)
	}
}

// The window of a day is [03:00, 03:00 of the next day): 03:00 is in, 02:59 is the night before.
func TestPlanInputWindowEdges(t *testing.T) {
	hm := func(h, m int) int { return h*3600 + m*60 }
	m := &Model{
		Stops: map[string]*Stop{"A": {Code: "A", Lat: 38, Lon: 21.7}, "B": {Code: "B", Lat: 38, Lon: 21.71}},
		Routes: map[string]*Route{"10": {Code: "10", Line: "1", Stops: []string{"A", "B"}, Trips: []Trip{
			{ID: "a", Day: 3, Times: []int{hm(2, 59), hm(3, 5)}}, // D 02:59: out
			{ID: "b", Day: 3, Times: []int{hm(3, 0), hm(3, 5)}},  // D 03:00: in
			{ID: "c", Day: 4, Times: []int{hm(2, 59), hm(3, 5)}}, // D+1 02:59: in
			{ID: "d", Day: 4, Times: []int{hm(3, 0), hm(3, 5)}},  // D+1 03:00: out
		}}},
	}
	in, n, err := planInput(m, "t", "2026-12-02")
	if err != nil {
		t.Fatal(err)
	}
	var runs []string
	for _, tr := range in.Trips {
		runs = append(runs, tr.Run)
	}
	if fmt.Sprint(runs) != "[t:run:b:2026-12-02 t:run:c:2026-12-03]" || n.Skipped != 0 {
		t.Fatalf("runs %v counts %+v", runs, n)
	}
}

// A skipped trip leaves no stop behind: a stop that only it calls at is not in the Input.
func TestPlanInputSkippedTripAddsNoStop(t *testing.T) {
	m := planModel() // route 20 trips 7 (one call) and 8 (goes back) call at C and D; E only in trip 9
	m.Routes["20"].Trips = m.Routes["20"].Trips[1:3]
	m.Routes["20"].Stops = []string{"D", "E", "C"}
	in, n, err := planInput(m, "t", "2026-12-02")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range in.Stops {
		if s.ID == "t:D" || s.ID == "t:E" {
			t.Fatalf("stop %s only a skipped trip calls at: %+v", s.ID, in.Stops)
		}
	}
	if n.Skipped != 2 || n.Stops != 3 {
		t.Fatalf("counts %+v", n)
	}
}

// The first timed call places a trip in the window, also when its stop is not in the model.
func TestPlanInputWindowUsesTheFirstTimedCall(t *testing.T) {
	m := &Model{
		Stops: map[string]*Stop{"B": {Code: "B", Lat: 38, Lon: 21.71}, "C": {Code: "C", Lat: 38, Lon: 21.72}},
		Routes: map[string]*Route{"10": {Code: "10", Line: "1", Stops: []string{"A", "B", "C"}, Trips: []Trip{
			{ID: "a", Day: 3, Times: []int{2*3600 + 59*60, 3*3600 + 5*60, 3*3600 + 10*60}}, // A unknown, 02:59: out
		}}},
	}
	in, n, err := planInput(m, "t", "2026-12-02")
	if err != nil || len(in.Trips) != 0 || n.Skipped != 0 || len(in.Stops) != 0 {
		t.Fatalf("%+v %+v %v", in, n, err)
	}
}
