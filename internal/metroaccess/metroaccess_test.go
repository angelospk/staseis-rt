package metroaccess

import (
	"bytes"
	"os"
	"testing"
)

// The embedded copy must equal the generated file (cmd/metroaccess writes data/metro/access.json).
func TestEmbeddedCopyInSync(t *testing.T) {
	want, err := os.ReadFile("../../data/metro/access.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(want, raw) {
		t.Fatal("internal/metroaccess/access.json differs from data/metro/access.json: cp data/metro/access.json internal/metroaccess/")
	}
}

func TestParse(t *testing.T) {
	d, err := Parse([]byte(`{"stations":[
	 {"stasy_id":"stasy:a-metro","enter_s_median":140,"exit_s_median":70},
	 {"stasy_id":"stasy:b-metro","enter_s_median":0,"exit_s_median":0},
	 {"stasy_id":"","enter_s_median":50,"exit_s_median":50}],
	"transfers":[
	 {"station":"stasy:a-metro","from_line":"M2","to_line":"M3","transfer_s":170},
	 {"station":"stasy:a-metro","from_line":"M1","to_line":"M2","transfer_s":135},
	 {"station":"stasy:c-metro","from_line":"M1","to_line":"M3","transfer_s":0}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if e, x, ok := d.Access("stasy:a-metro"); !ok || e != 140 || x != 70 {
		t.Fatalf("a: %d %d %v", e, x, ok)
	}
	if _, _, ok := d.Access("stasy:b-metro"); ok {
		t.Fatal("a station with no time is not known")
	}
	if _, _, ok := d.Access("oasa:1"); ok {
		t.Fatal("unknown id")
	}
	// One change time per station: the longest of its line pairs; none for 0 s.
	got := d.Interchanges()
	if len(got) != 1 || got["stasy:a-metro"] != 170 {
		t.Fatalf("interchanges %v", got)
	}
	if _, err := Parse([]byte(`{`)); err == nil {
		t.Fatal("bad json")
	}
}

func TestDefault(t *testing.T) {
	d := Default()
	if d == nil {
		t.Fatal("embedded data does not parse")
	}
	e, x, ok := d.Access("stasy:συνταγμα-metro")
	if !ok || e < 60 || e > 600 || x < 30 || x > 600 {
		t.Fatalf("Σύνταγμα %d %d %v", e, x, ok)
	}
	ic := d.Interchanges()
	for _, id := range []string{"stasy:συνταγμα-metro", "stasy:ομονοια-metro", "stasy:μοναστηρακι-metro", "stasy:αττικη-metro"} {
		if s := ic[id]; s < 60 || s > 600 {
			t.Fatalf("%s change %d s", id, s)
		}
	}
}

// A station listed twice (Πειραιάς: M1 and M3) keeps the longer time of each direction, in any order.
func TestParseSharedStation(t *testing.T) {
	a := `{"stasy_id":"stasy:p-metro","enter_s_median":95,"exit_s_median":65}`
	b := `{"stasy_id":"stasy:p-metro","enter_s_median":70,"exit_s_median":90}`
	for _, rows := range [][2]string{{a, b}, {b, a}} {
		d, err := Parse([]byte(`{"stations":[` + rows[0] + `,` + rows[1] + `]}`))
		if err != nil {
			t.Fatal(err)
		}
		if e, x, ok := d.Access("stasy:p-metro"); !ok || e != 95 || x != 90 {
			t.Fatalf("%d %d %v", e, x, ok)
		}
	}
}
