package staticsite

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"

	"github.com/angelospk/athens-transit-rt/internal/gtfs"
	"github.com/angelospk/athens-transit-rt/internal/gtfs/gtfstest"
	"github.com/angelospk/athens-transit-rt/internal/telematics"
)

func TestWrite(t *testing.T) {
	f := gtfstest.StraightLine{Stops: 3, Trips: 2, First: 36000, Headway: 10, Leg: 5}.Feed(t)
	dir := t.TempDir()
	tel := []telematics.Line{{LineCode: "9", LineID: "L", LineDescr: "OTHER", LineDescrEng: "OTHER EN"},
		{LineCode: "R1", LineID: "L", LineDescr: "WEST - EAST", LineDescrEng: "WEST - EAST EN"}}
	if err := Write(f, tel, dir); err != nil {
		t.Fatal(err)
	}
	var lines LinesFile
	read(t, filepath.Join(dir, "static/v1/lines.json"), &lines)
	want := Line{ID: "L", Name: "WEST - EAST", NameEn: "WEST - EAST EN", Color: "#153ce0", TextColor: "#ffffff", Kind: "bus"}
	if lines.GTFSVersion != "2026-07-06" || len(lines.Lines) != 1 || lines.Lines[0] != want {
		t.Fatalf("lines.json %+v", lines)
	}
	var lf LineFile
	read(t, filepath.Join(dir, "static/v1/lines/L.json"), &lf)
	v := lf.Variants["SH"]
	if lf.ID != "L" || v.Headsign != "EAST" || v.Direction != 0 || !reflect.DeepEqual(v.Stops, []string{"S0", "S1", "S2"}) ||
		len(v.Shape) != 3 || v.Shape[1] != [2]float64{37.98, 23.71} || v.LengthM != 1753 { // 2 x 876.4 m (0.01° of lon), the server's metres
		t.Fatalf("line file %+v", lf)
	}
	if s := lf.Stops["S1"]; s.Name != "STOP 1" || s.Lat != 37.98 || s.Lon != 23.71 {
		t.Fatalf("stop %+v", s)
	}
}

// Keys must match the contract fixtures exactly.
func TestFixtureKeys(t *testing.T) {
	f := gtfstest.StraightLine{Stops: 3, Trips: 2, First: 36000, Headway: 10, Leg: 5}.Feed(t)
	dir := t.TempDir()
	if err := Write(f, nil, dir); err != nil {
		t.Fatal(err)
	}
	for got, fixture := range map[string]string{
		"static/v1/lines.json":   "lines.json",
		"static/v1/lines/L.json": "lines-040.json",
	} {
		g, _ := os.ReadFile(filepath.Join(dir, got))
		w, err := os.ReadFile(filepath.Join("../../docs/fixtures", fixture))
		if err != nil {
			t.Fatal(err)
		}
		if gk, wk := keys(t, g), keys(t, w); !reflect.DeepEqual(gk, wk) {
			t.Fatalf("%s keys %v, fixture %v", got, gk, wk)
		}
	}
}

// keys lists object keys two levels deep, using the first element of maps/arrays.
func keys(t *testing.T, b []byte) []string {
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	var out []string
	var walk func(prefix string, v any, depth int)
	walk = func(prefix string, v any, depth int) {
		if depth > 3 {
			return
		}
		switch x := v.(type) {
		case map[string]any:
			for k, c := range x {
				name := k
				if prefix == "id-map" {
					name = "*"
				}
				out = append(out, name)
				next := ""
				if k == "variants" || k == "stops" && depth == 0 {
					next = "id-map"
				}
				walk(next, c, depth+1)
				if prefix == "id-map" {
					break
				}
			}
		case []any:
			if len(x) > 0 {
				walk("", x[0], depth+1)
			}
		}
	}
	walk("", v, 0)
	sort.Strings(out)
	return out
}

func read(t *testing.T, path string, v any) {
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatal(err)
	}
}

func TestTextColorReadsOnRouteColor(t *testing.T) {
	for _, c := range []struct{ bg, fg, want string }{
		{"000080", "000080", "#ffffff"}, // OSETH: text colour = route colour
		{"FFFF00", "ffff00", "#000000"},
		{"000080", "FFFFFF", "#ffffff"}, // a real text colour stays
		{"000080", "", "#ffffff"},
	} {
		if got := textColor(c.bg, c.fg); got != c.want {
			t.Errorf("textColor(%q, %q) = %q, want %q", c.bg, c.fg, got, c.want)
		}
	}
}

func TestLineInfosMatchesLineInfo(t *testing.T) {
	files := map[string]string{
		"stops.txt": "stop_id,stop_code,stop_name,stop_lat,stop_lon\nS0,10000,STOP 0,37.98,23.70\nS1,10001,STOP 1,37.98,23.71\n",
		"routes.txt": "route_id,route_short_name,route_long_name,route_type,route_color,route_text_color\n" +
			"R1,L1,ALPHA - BETA,3,153CE0,FFFFFF\n" +
			"R2,L2,GAMMA - DELTA,11,FFCC00,000000\n" +
			"R3,L3,EPSILON - ZETA,3,0055AA,FFFFFF\n" +
			"R4,L4,NO MATCH,3,112233,FFFFFF\n",
		"trips.txt": "route_id,service_id,trip_id,trip_headsign,direction_id,shape_id\n" +
			"R1,day_1,T1,B,0,SH\n" +
			"R2,day_1,T2,D,0,SH\n" +
			"R3,day_1,T3,Z,0,SH\n" +
			"R4,day_1,T4,N,0,SH\n",
		"stop_times.txt": "trip_id,arrival_time,departure_time,stop_id,stop_sequence\n" +
			"T1,10:00:00,10:00:00,S0,1\nT1,10:05:00,10:05:00,S1,2\n" +
			"T2,10:00:00,10:00:00,S0,1\nT2,10:05:00,10:05:00,S1,2\n" +
			"T3,10:00:00,10:00:00,S0,1\nT3,10:05:00,10:05:00,S1,2\n" +
			"T4,10:00:00,10:00:00,S0,1\nT4,10:05:00,10:05:00,S1,2\n",
		"shapes.txt":   "shape_id,shape_pt_lat,shape_pt_lon,shape_pt_sequence\nSH,37.98,23.70,1\nSH,37.98,23.71,2\n",
		"calendar.txt": "service_id,monday,tuesday,wednesday,thursday,friday,saturday,sunday,start_date,end_date\nday_1,1,0,0,0,0,0,0,20260706,20261006\n",
	}
	f, err := gtfs.LoadZip(gtfstest.Zip(t, files), gtfs.LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	tel := []telematics.Line{
		// Exact trimmed Greek match wins over earlier entry for L1.
		{LineCode: "1", LineID: "L1", LineDescr: "OTHER", LineDescrEng: " FIRST EN "},
		{LineCode: "2", LineID: "L1", LineDescr: " ALPHA - BETA ", LineDescrEng: " ALPHA - BETA EN "},
		// Exact Greek match with empty English name returns "" instead of falling back.
		{LineCode: "3", LineID: "L2", LineDescr: "OTHER", LineDescrEng: "FALLBACK EN"},
		{LineCode: "4", LineID: "L2", LineDescr: "GAMMA - DELTA", LineDescrEng: "   "},
		// Fallback skips blank entries and picks first non-empty trimmed English name.
		{LineCode: "5", LineID: "L3", LineDescr: "OTHER 1", LineDescrEng: "  "},
		{LineCode: "6", LineID: "L3", LineDescr: "OTHER 2", LineDescrEng: " FALLBACK L3 "},
		{LineCode: "7", LineID: "L3", LineDescr: "OTHER 3", LineDescrEng: "LATER L3"},
	}

	ids := f.Lines()
	got := LineInfos(f, tel, ids)
	if len(got) != len(ids) {
		t.Fatalf("len(LineInfos) = %d, want %d", len(got), len(ids))
	}
	for i, id := range ids {
		want := LineInfo(f, tel, id)
		if got[i] != want {
			t.Errorf("line %s: LineInfos=%+v, want LineInfo=%+v", id, got[i], want)
		}
	}
	if got[0].NameEn != "ALPHA - BETA EN" || got[1].NameEn != "" || got[2].NameEn != "FALLBACK L3" || got[3].NameEn != "" {
		t.Fatalf("unexpected NameEn values: %+v", got)
	}
	if empty := LineInfos(f, nil, nil); empty == nil || len(empty) != 0 {
		t.Fatalf("LineInfos(nil, nil) = %#v, want non-nil empty slice", empty)
	}
}
