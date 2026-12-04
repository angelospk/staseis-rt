package main

import (
	"encoding/csv"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/angelospk/athens-transit-rt/internal/rail"
	"github.com/angelospk/athens-transit-rt/internal/railgeo"
)

// ---- the model, by hand ----

func TestEnterExitModel(t *testing.T) {
	// 55 m from the station point: 30 m outside the 25 m box, 30 × 1.3 / 1.2 = 32.5 s of walk.
	// Depth 20 m: 20 / 0.5 = 40 s. Enter: 32.5 + 15 gate + 40 + 30 platform = 117.5 -> 120.
	// Exit: 32.5 + 10 gate + 40 + 30 = 112.5 -> 115.
	if got := enterS(55, 20); got != 120 {
		t.Errorf("enterS(55, 20) = %d, want 120", got)
	}
	if got := exitS(55, 20); got != 115 {
		t.Errorf("exitS(55, 20) = %d, want 115", got)
	}
}

func TestEntranceOnTheBoxWalksNothing(t *testing.T) {
	// Inside the box: no walk. 15 + 40 + 30 = 85.
	if got := enterS(10, 20); got != 85 {
		t.Errorf("enterS(10, 20) = %d, want 85", got)
	}
	if got := enterS(25, 20); got != 85 {
		t.Errorf("enterS(25, 20) = %d, want 85 (on the edge of the box)", got)
	}
}

func TestAtGradeStationStillClimbsFourMetres(t *testing.T) {
	// Depth 0 reads as a footbridge or underpass of 4 m: 8 s. 15 + 8 + 30 = 53 -> 55.
	if got := enterS(0, 0); got != 55 {
		t.Errorf("enterS(0, 0) = %d, want 55", got)
	}
}

func TestTransferModel(t *testing.T) {
	// Syntagma: concourse 8 m, platforms at 17 and 28 m, corridor 120 m.
	// Vertical |17-8| + |28-8| = 29 m = 58 s. Walk 120 / 1.2 = 100 s. Platform 30 s. = 188 -> 190.
	if got := transferS(120, 8, 17, 28); got != 190 {
		t.Errorf("transferS = %d, want 190", got)
	}
	if got := transferVerticalM(8, 17, 28); got != 29 {
		t.Errorf("transferVerticalM = %v, want 29", got)
	}
}

func TestMedianRoundsToFive(t *testing.T) {
	if got := medianS([]int{100, 120, 200}); got != 120 {
		t.Errorf("odd median = %d, want 120", got)
	}
	if got := medianS([]int{100, 115}); got != 110 { // 107.5 -> 110
		t.Errorf("even median = %d, want 110", got)
	}
	if got := medianS(nil); got != 0 {
		t.Errorf("empty median = %d, want 0", got)
	}
}

// ---- the generator on a small input ----

const fixtureStations = `{
 "generated": "2026-12-01", "source": "test",
 "lines": {"M1": {"stations": [1, 2]}, "M2": {"stations": [2]}, "M3": {"stations": []}},
 "stations": [
  {"id": 1, "name": "Ένα", "name_en": "One", "lat": 38.0, "lon": 23.7, "lines": ["M1"], "entrances": []},
  {"id": 2, "name": "Δύο", "name_en": "Two", "lat": 38.01, "lon": 23.71, "lines": ["M1", "M2"], "entrances": [
    {"id": 20, "lat": 38.01045, "lon": 23.71, "name": "A", "wheelchair": "yes", "elevator": true, "flag": null},
    {"id": 21, "lat": 38.0102, "lon": 23.71, "name": "B", "wheelchair": "", "elevator": false, "flag": "check"},
    {"id": 22, "lat": 38.0102, "lon": 23.7101, "name": "dup", "wheelchair": "", "elevator": false, "flag": "likely_duplicate"}
  ]}
 ]}`

const fixtureDepths = `{
 "stations": [
  {"osm_id": 1, "name_el": "Ένα", "stasy_id": "stasy:συνταγμα-metro", "platforms": {"M1": {"depth_m": 0, "depth_source": "estimate"}}},
  {"osm_id": 2, "name_el": "Δύο", "stasy_id": "stasy:ομονοια-metro", "platforms": {
    "M1": {"depth_m": 8, "depth_source": "estimate"},
    "M2": {"depth_m": 20, "depth_source": "sourced", "source": "https://example.org/x"}}}
 ],
 "transfers": [{"stasy_id": "stasy:ομονοια-metro", "lines": ["M1", "M2"], "concourse_m": 6, "corridor_m": 110, "note": "x"}]
}`

func generateFixture(t *testing.T, stations, depths string) (*Access, error) {
	t.Helper()
	var in StationsFile
	if err := json.Unmarshal([]byte(stations), &in); err != nil {
		t.Fatal(err)
	}
	var d DepthsFile
	if err := json.Unmarshal([]byte(depths), &d); err != nil {
		t.Fatal(err)
	}
	return generate(&in, &d, "abc")
}

func TestGenerateFixture(t *testing.T) {
	a, err := generateFixture(t, fixtureStations, fixtureDepths)
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Stations) != 2 {
		t.Fatalf("%d stations, want 2", len(a.Stations))
	}
	s2 := a.Stations[1]
	if s2.OSMID != 2 || s2.DepthM != 20 || s2.DepthSource != "sourced" {
		t.Errorf("station 2 depth = %v %q, want the deepest platform, 20 sourced", s2.DepthM, s2.DepthSource)
	}
	if len(s2.Entrances) != 2 {
		t.Fatalf("station 2 has %d entrances, want 2 (the likely_duplicate is dropped)", len(s2.Entrances))
	}
	// Entrance 20 is 50 m north: 25 m outside the box, 27.1 s walk. Deepest platform 20 m.
	// Enter 27.1 + 15 + 40 + 30 = 112.1 -> 110. By line: M1 (8 m): 27.1+15+16+30 = 88.1 -> 90.
	e := s2.Entrances[0]
	if e.EnterS != 110 {
		t.Errorf("entrance 20 enter_s = %d, want 110", e.EnterS)
	}
	if e.ByLine["M1"].EnterS != 90 || e.ByLine["M2"].EnterS != 110 {
		t.Errorf("by_line = %+v, want M1 90 and M2 110", e.ByLine)
	}
	if !e.Elevator || e.Wheelchair != "yes" {
		t.Errorf("entrance 20 lost its access flags: %+v", e)
	}
	// Station 1 has no entrances: the fallback walk is the median of the entrance distances.
	s1 := a.Stations[0]
	// Fallback distance 36 m (the median of 50 and 22 m): walk 11.9 s, depth 0 floors at 4 m = 8 s.
	// Enter 11.9 + 15 + 8 + 30 = 64.9 -> 65. Exit 11.9 + 10 + 8 + 30 = 59.9 -> 60.
	if len(s1.Entrances) != 0 || s1.EnterSMedian != 65 || s1.ExitSMedian != 60 {
		t.Errorf("station 1 = %d entrances, medians %d/%d; want none and 65/60", len(s1.Entrances), s1.EnterSMedian, s1.ExitSMedian)
	}
	if len(a.Transfers) != 2 {
		t.Fatalf("transfers = %+v, want M1->M2 and M2->M1", a.Transfers)
	}
	if a.Transfers[0].FromLine != "M1" || a.Transfers[1].FromLine != "M2" {
		t.Errorf("transfers = %+v, want M1->M2 and M2->M1", a.Transfers)
	}
	if a.Transfers[0].TransferS != a.Transfers[1].TransferS || a.Transfers[0].TransferS == 0 {
		t.Errorf("transfer_s = %d / %d, want equal and not 0", a.Transfers[0].TransferS, a.Transfers[1].TransferS)
	}
}

func TestGenerateRefusesAStationWithoutDepth(t *testing.T) {
	d := strings.Replace(fixtureDepths, `{"osm_id": 1,`, `{"osm_id": 99,`, 1)
	_, err := generateFixture(t, fixtureStations, d)
	if err == nil || !strings.Contains(err.Error(), "1") {
		t.Fatalf("err = %v, want a refusal naming station 1", err)
	}
}

func TestGenerateRefusesAnInterchangeWithoutTransfer(t *testing.T) {
	d := strings.Replace(fixtureDepths, `"transfers": [{"stasy_id": "stasy:ομονοια-metro", "lines": ["M1", "M2"], "concourse_m": 6, "corridor_m": 110, "note": "x"}]`, `"transfers": []`, 1)
	_, err := generateFixture(t, fixtureStations, d)
	if err == nil || !strings.Contains(err.Error(), "transfer") {
		t.Fatalf("err = %v, want a refusal about the missing transfer", err)
	}
}

func TestGenerateRefusesAnUnknownStasyID(t *testing.T) {
	d := strings.Replace(fixtureDepths, `stasy:συνταγμα-metro`, `stasy:δεν-υπαρχει-metro`, 1)
	_, err := generateFixture(t, fixtureStations, d)
	if err == nil || !strings.Contains(err.Error(), "stasy") {
		t.Fatalf("err = %v, want a refusal about the stasy id", err)
	}
}

// ---- the real data: data/metro/access.json, built from the real stations.json ----

func loadAccess(t *testing.T) *Access {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "data", "metro", "access.json"))
	if err != nil {
		t.Fatal(err)
	}
	var a Access
	if err := json.Unmarshal(b, &a); err != nil {
		t.Fatal(err)
	}
	return &a
}

func TestRealEveryStationPresent(t *testing.T) {
	a := loadAccess(t)
	// 24 + 20 + 27 line slots; Attiki, Ομόνοια, Μοναστηράκι and Σύνταγμα sit on two lines
	// and are one OSM station each; the two Πειραιάς stations are separate OSM stations.
	if len(a.Stations) != 67 {
		t.Errorf("%d stations, want 67", len(a.Stations))
	}
	perLine := map[string]int{}
	for _, s := range a.Stations {
		for _, l := range s.Lines {
			perLine[l]++
		}
	}
	for l, want := range map[string]int{"M1": 24, "M2": 20, "M3": 27} {
		if perLine[l] != want {
			t.Errorf("line %s has %d stations, want %d", l, perLine[l], want)
		}
	}
	for _, s := range a.Stations {
		if s.NameEl == "" || s.OSMID == 0 || s.StasyID == "" {
			t.Errorf("station %+v lacks a name, an OSM id or a stasy id", s.OSMID)
		}
		if _, ok := railgeo.STASYStopName(s.StasyID); !ok {
			t.Errorf("%s: stasy id %q is not in the name table", s.NameEl, s.StasyID)
		}
		if s.DepthSource != "sourced" && s.DepthSource != "estimate" {
			t.Errorf("%s: depth_source %q", s.NameEl, s.DepthSource)
		}
		if s.EnterSMedian <= 0 || s.ExitSMedian <= 0 {
			t.Errorf("%s: medians %d/%d", s.NameEl, s.EnterSMedian, s.ExitSMedian)
		}
	}
}

func TestRealTimesAreInRange(t *testing.T) {
	a := loadAccess(t)
	for _, s := range a.Stations {
		check := func(what string, v int) {
			if v < 30 || v > 600 {
				t.Errorf("%s %s = %d s, want 30..600", s.NameEl, what, v)
			}
		}
		check("enter_s_median", s.EnterSMedian)
		check("exit_s_median", s.ExitSMedian)
		for _, e := range s.Entrances {
			check("entrance enter_s", e.EnterS)
			check("entrance exit_s", e.ExitS)
			if e.Lat == 0 || e.Lon == 0 || e.OSMID == 0 {
				t.Errorf("%s: entrance %+v lacks a position", s.NameEl, e)
			}
		}
	}
	for _, tr := range a.Transfers {
		if tr.TransferS < 60 || tr.TransferS > 600 {
			t.Errorf("%s %s->%s = %d s, want 60..600", tr.Station, tr.FromLine, tr.ToLine, tr.TransferS)
		}
	}
}

func TestRealDeepStationsTakeAtLeastNinetySeconds(t *testing.T) {
	a := loadAccess(t)
	deep := map[string]bool{"Σύνταγμα": true, "Ακρόπολη": true, "Ευαγγελισμός": true, "Πανόρμου": true,
		"Αμπελόκηποι": true, "Χαλάνδρι": true, "Νίκαια": true}
	seen := 0
	for _, s := range a.Stations {
		if deep[s.NameEl] {
			seen++
			if s.DepthM < 22 {
				t.Errorf("%s depth %v m, want a deep station", s.NameEl, s.DepthM)
			}
		}
		if s.DepthM >= 22 {
			if s.EnterSMedian < 90 {
				t.Errorf("%s (%v m): enter_s_median %d, want >= 90", s.NameEl, s.DepthM, s.EnterSMedian)
			}
			for _, e := range s.Entrances {
				if e.EnterS < 90 {
					t.Errorf("%s (%v m): entrance %d enter_s %d, want >= 90", s.NameEl, s.DepthM, e.OSMID, e.EnterS)
				}
			}
		}
	}
	if seen != len(deep) {
		t.Errorf("found %d of the %d deep stations", seen, len(deep))
	}
}

func TestRealAtGradeIsFasterThanDeep(t *testing.T) {
	a := loadAccess(t)
	by := map[string]Station{}
	for _, s := range a.Stations {
		by[s.NameEl+"/"+strings.Join(s.Lines, "")] = s
	}
	if by["Σύνταγμα/M2M3"].EnterSMedian <= by["Καλλιθέα/M1"].EnterSMedian+30 {
		t.Errorf("Σύνταγμα %d s vs Καλλιθέα %d s: a deep station must take much longer than one at grade",
			by["Σύνταγμα/M2M3"].EnterSMedian, by["Καλλιθέα/M1"].EnterSMedian)
	}
}

func TestRealInterchanges(t *testing.T) {
	a := loadAccess(t)
	want := map[string]string{
		"stasy:συνταγμα-metro":    "M2M3",
		"stasy:ομονοια-metro":     "M1M2",
		"stasy:μοναστηρακι-metro": "M1M3",
		"stasy:αττικη-metro":      "M1M2",
		"stasy:πειραιασ-metro":    "M1M3",
	}
	got := map[string]string{}
	for _, tr := range a.Transfers {
		if tr.FromLine < tr.ToLine {
			got[tr.Station] += tr.FromLine + tr.ToLine
		}
	}
	for id, lines := range want {
		if got[id] != lines {
			t.Errorf("transfer at %s = %q, want %q", id, got[id], lines)
		}
	}
	if len(got) != len(want) {
		t.Errorf("%d interchange stations, want %d: %v", len(got), len(want), got)
	}
	// Every transfer has its reverse with the same time.
	idx := map[string]int{}
	for _, tr := range a.Transfers {
		idx[tr.Station+tr.FromLine+tr.ToLine] = tr.TransferS
	}
	for _, tr := range a.Transfers {
		if r, ok := idx[tr.Station+tr.ToLine+tr.FromLine]; !ok || r != tr.TransferS {
			t.Errorf("%s %s->%s has no equal reverse", tr.Station, tr.FromLine, tr.ToLine)
		}
	}
}

func TestRealEntrancesAreMostlyKnown(t *testing.T) {
	a := loadAccess(t)
	n := 0
	for _, s := range a.Stations {
		n += len(s.Entrances)
	}
	if n < 150 {
		t.Errorf("%d entrances, want at least 150 (the OSM file has about 195)", n)
	}
}

// ---- the GTFS export ----

func loadBoarding(t *testing.T) *Boarding {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "data", "metro", "boarding.json"))
	if err != nil {
		t.Fatal(err)
	}
	var bo Boarding
	if err := json.Unmarshal(b, &bo); err != nil {
		t.Fatal(err)
	}
	return &bo
}

func TestRealBoardingCoversEveryPlatform(t *testing.T) {
	a, bo := loadAccess(t), loadBoarding(t)
	have := map[string]int{}
	for _, b := range bo.Stops {
		have[b.StasyID+"|"+b.Line]++
		if b.StopID == "" || b.Name == "" {
			t.Errorf("boarding stop %+v lacks an id or a name", b)
		}
	}
	want := map[string]bool{}
	for _, s := range a.Stations {
		for _, p := range s.Platforms {
			k := s.StasyID + "|" + p.Line
			want[k] = true
			if have[k] == 0 {
				t.Errorf("%s %s: no STASY boarding stop", s.NameEl, p.Line)
			}
		}
	}
	for k := range have {
		if !want[k] {
			t.Errorf("boarding stops for %s, which access.json has no platform for", k)
		}
	}
}

func TestRealGTFSPathways(t *testing.T) {
	a, bo := loadAccess(t), loadBoarding(t)
	dir := filepath.Join("..", "..", "data", "metro", "gtfs-pathways")
	stops := readCSV(t, filepath.Join(dir, "stops.txt"))
	paths := readCSV(t, filepath.Join(dir, "pathways.txt"))
	snap := readCSV(t, filepath.Join("..", "..", "data", "metro", "stasy-stops.txt"))
	if len(stops) < 2 || len(paths) < 2 || len(snap) < 2 {
		t.Fatal("empty GTFS files")
	}
	col := func(rows [][]string, name string) int {
		for i, h := range rows[0] {
			if h == name {
				return i
			}
		}
		t.Fatalf("no column %q in %v", name, rows[0])
		return -1
	}
	id, typ, parent := col(stops, "stop_id"), col(stops, "location_type"), col(stops, "parent_station")
	overlay := map[string]string{}
	entrances := 0
	for _, r := range stops[1:] {
		overlay[r[id]] = r[typ]
	}
	for _, r := range stops[1:] {
		switch r[typ] {
		case "1":
			if _, ok := railgeo.STASYStopName(r[id]); !ok {
				t.Errorf("station %s is not a stasy Stop id", r[id])
			}
		case "2", "3":
			if r[typ] == "2" {
				entrances++
			}
			if overlay[r[parent]] != "1" {
				t.Errorf("stop %s: parent_station %q is not a station row of the overlay", r[id], r[parent])
			}
		default:
			t.Errorf("stop %s has location_type %s, want 1, 2 or 3", r[id], r[typ])
		}
	}
	// One row per entrance, and one at the station point for a station with no mapped entrance
	// (its pathways carry the median times), so every platform can be reached from the street.
	want := 0
	for _, s := range a.Stations {
		want += max(1, len(s.Entrances))
	}
	if entrances != want {
		t.Errorf("%d entrance rows, want %d (one per entrance, one per station with none)", entrances, want)
	}

	// Every pathway end is an overlay stop or a stop of the STASY GTFS (the snapshot of its
	// stops.txt, taken by -refresh-boarding).
	sid := col(snap, "stop_id")
	stasy := map[string]bool{}
	for _, r := range snap[1:] {
		stasy[r[sid]] = true
	}
	from, to, tt := col(paths, "from_stop_id"), col(paths, "to_stop_id"), col(paths, "traversal_time")
	linked := map[string]int{} // platform node -> boarding stops linked
	for _, r := range paths[1:] {
		for _, end := range []string{r[from], r[to]} {
			if overlay[end] == "" && !stasy[end] {
				t.Errorf("pathway %s: stop %q is in neither the overlay nor the STASY GTFS", r[0], end)
			}
		}
		if n, err := strconv.Atoi(r[tt]); err != nil || n <= 0 {
			t.Errorf("pathway %s: traversal_time %q", r[0], r[tt])
		}
		if stasy[r[to]] && overlay[r[from]] == "3" {
			linked[r[from]]++
		}
	}
	for _, b := range bo.Stops {
		if !stasy[b.StopID] {
			t.Errorf("boarding stop %s (%s %s) is not in the STASY stops snapshot", b.StopID, b.StasyID, b.Line)
		}
		node := b.StasyID + ":platform:" + b.Line
		if overlay[node] != "3" {
			t.Errorf("boarding stop %s: no platform node %s", b.StopID, node)
		}
	}
	reach := map[string]bool{} // platform nodes an entrance leads to
	for _, r := range paths[1:] {
		if overlay[r[from]] == "2" && overlay[r[to]] == "3" {
			reach[r[to]] = true
		}
	}
	for node, typ := range overlay {
		if typ != "3" {
			continue
		}
		if linked[node] == 0 {
			t.Errorf("platform node %s has no link to a boarding stop", node)
		}
		if !reach[node] {
			t.Errorf("platform node %s: no entrance leads to it", node)
		}
	}
}

func TestWheelchairColumnPrefersTheExplicitNo(t *testing.T) {
	for _, c := range []struct {
		e    Entrance
		want string
	}{
		{Entrance{Elevator: true, Wheelchair: "yes"}, "1"},
		{Entrance{Elevator: true}, "1"},
		{Entrance{Elevator: true, Wheelchair: "no"}, "2"},
		{Entrance{Wheelchair: "limited"}, "2"},
		{Entrance{Wheelchair: "yes"}, "1"},
		{Entrance{}, "0"},
	} {
		if got := wheelchair(c.e); got != c.want {
			t.Errorf("wheelchair(%+v) = %s, want %s", c.e, got, c.want)
		}
	}
}

func TestRealBoardingDirectionIsWhereTheTrainGoes(t *testing.T) {
	// The terminus: trains that end at Κηφισιά are headed "ΚΗΦΙΣΙΑ", those that leave it "ΠΕΙΡΑΙΑΣ".
	// The direction of a stop counts the calls that go on, so a departure platform says so.
	n := 0
	for _, b := range loadBoarding(t).Stops {
		if b.StasyID == "stasy:κηφισια-metro" && b.Direction == "ΠΕΙΡΑΙΑΣ" {
			n++
		}
	}
	if n == 0 {
		t.Errorf("no Κηφισιά boarding stop has direction ΠΕΙΡΑΙΑΣ: %+v", loadBoarding(t).Stops)
	}
}

// With STASY_DIR set to a directory of the STASY GTFS files, the boarding stops are checked
// against the whole timetable: each stop exists, is a metro stop, and is called at by its line.
func TestRealBoardingAgainstTheFullSTASYFeed(t *testing.T) {
	dir := os.Getenv("STASY_DIR")
	if dir == "" {
		t.Skip("STASY_DIR not set")
	}
	f, err := rail.ParseSTASY(dir)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := buildBoarding(f, "")
	got := map[string]bool{}
	for _, s := range b.Stops {
		got[s.StasyID+"|"+s.Line+"|"+s.StopID] = true
	}
	for _, s := range loadBoarding(t).Stops {
		if !got[s.StasyID+"|"+s.Line+"|"+s.StopID] {
			t.Errorf("boarding stop %+v is not in the full STASY feed", s)
		}
	}
}

// ---- boarding stops from a timetable ----

func TestBuildBoardingFromTheFixtureTimetable(t *testing.T) {
	f, err := rail.ParseSTASY(filepath.Join("..", "..", "internal", "rail", "testdata", "stasy"))
	if err != nil {
		t.Fatal(err)
	}
	b, snap := buildBoarding(f, "2026-01-01")
	got := map[string]BoardingStop{}
	for _, s := range b.Stops {
		got[s.StasyID+"|"+s.Line+"|"+s.StopID] = s
	}
	// Two platforms at Σύνταγμα. P1 is called at by M1 and M2 trips, P2 by M2 only.
	for _, k := range []string{"stasy:συνταγμα-metro|M2|P1", "stasy:συνταγμα-metro|M2|P2", "stasy:συνταγμα-metro|M1|P1", "stasy:ομονοια-metro|M1|O1", "stasy:ομονοια-metro|M2|O1"} {
		if _, ok := got[k]; !ok {
			t.Errorf("missing boarding stop %s; have %v", k, got)
		}
	}
	if _, ok := got["stasy:συνταγμα-metro|M1|P2"]; ok {
		t.Errorf("P2 is not called at by M1")
	}
	// The direction is the headsign most trips of that line have at that stop.
	if d := got["stasy:συνταγμα-metro|M2|P1"].Direction; d != "ΕΛΛΗΝΙΚΟ" {
		t.Errorf("direction at P1 on M2 = %q, want ΕΛΛΗΝΙΚΟ", d)
	}
	if !strings.Contains(string(snap), "P2,ΣΥΝΤΑΓΜΑ,37.975") {
		t.Errorf("snapshot lacks P2:\n%s", snap)
	}
	if b.Modified != "2026-01-01" {
		t.Errorf("modified = %q", b.Modified)
	}
}

func readCSV(t *testing.T, path string) [][]string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	rows, err := csv.NewReader(f).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// A change inside the station must not be slower than leaving by the best exit of one line and
// coming in by the best entrance of the other, even with no walk between them: a planner would
// take that way. The hand-set corridor lengths must respect it.
func TestRealTransferNotSlowerThanLeavingAndReentering(t *testing.T) {
	a := loadAccess(t)
	best := func(station, line string, exit bool) int {
		m := 1 << 30
		for _, s := range a.Stations {
			if s.StasyID != station || !slices.Contains(s.Lines, line) {
				continue
			}
			for _, e := range s.Entrances {
				v := e.EnterS
				if exit {
					v = e.ExitS
				}
				if e.ByLine != nil {
					v = e.ByLine[line].EnterS
					if exit {
						v = e.ByLine[line].ExitS
					}
				}
				m = min(m, v)
			}
		}
		return m
	}
	for _, tr := range a.Transfers {
		out, in := best(tr.Station, tr.FromLine, true), best(tr.Station, tr.ToLine, false)
		if tr.TransferS > out+in {
			t.Errorf("%s %s->%s: transfer_s %d > exit %d + enter %d", tr.Station, tr.FromLine, tr.ToLine, tr.TransferS, out, in)
		}
	}
}
