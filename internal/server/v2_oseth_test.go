package server

import (
	"testing"

	"github.com/angelospk/athens-transit-rt/internal/model"
)

func newThessV2App(t *testing.T) *App {
	t.Helper()
	a := newApp(t, monday1020)
	c, err := CityByID("thessaloniki")
	if err != nil {
		t.Fatal(err)
	}
	a.city = c
	return oasaOnly(a)
}

func TestV2ThessalonikiUsesOsethNamespaceAndAliasesOasa(t *testing.T) {
	a := newThessV2App(t)
	poll(a, monday1020)

	var ls v2Lines
	if code, _ := v2get(t, a, "/v2/lines", &ls); code != 200 || len(ls.Lines) != 1 || stateOf(ls.Sources, "oseth") != model.OK {
		t.Fatalf("lines: code=%d %s", code, asJSON(ls))
	}
	if ls.Lines[0].ID != "oseth:L" || ls.Lines[0].Source != "oseth" {
		t.Fatalf("line id/source = %s/%s, want oseth:L/oseth", ls.Lines[0].ID, ls.Lines[0].Source)
	}

	// Canonical oseth: and legacy oasa: line details both answer 200 with oseth: IDs.
	for _, id := range []string{"oseth:L", "oasa:L"} {
		var d v2LineDetail
		if code, _ := v2get(t, a, "/v2/lines/"+esc(id), &d); code != 200 || d.Line == nil || d.Line.ID != "oseth:L" {
			t.Fatalf("line %s: code=%d %s", id, code, asJSON(d))
		}
		if len(d.Patterns) != 1 || d.Patterns[0].ID != "oseth:SH" {
			t.Fatalf("line %s patterns: %s", id, asJSON(d.Patterns))
		}
		if _, ok := d.Stops["oseth:S3"]; !ok {
			t.Fatalf("line %s missing oseth:S3 stop: %s", id, asJSON(d.Stops))
		}
	}

	// Canonical oseth: and legacy oasa: stop boards both answer 200 with oseth: IDs.
	for _, id := range []string{"oseth:S3", "oasa:S3"} {
		var s v2Stop
		if code, _ := v2get(t, a, "/v2/stops/"+esc(id), &s); code != 200 || s.Stop == nil || s.Stop.ID != "oseth:S3" || s.Stop.Source != "oseth" {
			t.Fatalf("stop %s: code=%d %s", id, code, asJSON(s))
		}
		if len(s.Lines) != 1 || s.Lines[0].ID != "oseth:L" {
			t.Fatalf("stop %s lines: %s", id, asJSON(s.Lines))
		}
		if len(s.Arrivals) == 0 || s.Arrivals[0].Line != "oseth:L" || s.Arrivals[0].Stop != "oseth:S3" {
			t.Fatalf("stop %s arrivals: %s", id, asJSON(s.Arrivals))
		}
	}

	// Canonical oseth: and legacy oasa: line vehicles both answer 200 with oseth: vehicle/line/next_stop IDs.
	for _, id := range []string{"oseth:L", "oasa:L"} {
		var v v2Vehicles
		if code, _ := v2get(t, a, "/v2/lines/"+esc(id)+"/vehicles", &v); code != 200 || v.Line != "oseth:L" || len(v.Vehicles) == 0 {
			t.Fatalf("vehicles %s: code=%d %s", id, code, asJSON(v))
		}
		veh := v.Vehicles[0]
		if veh.ID != "oseth:44548" || veh.Line != "oseth:L" || veh.Source != "oseth" {
			t.Fatalf("vehicle: %s", asJSON(veh))
		}
		if veh.NextStop == nil || *veh.NextStop != "oseth:S3" {
			t.Fatalf("vehicle next_stop: %s", asJSON(veh))
		}
		if veh.Run == nil || *veh.Run != "oseth:run:T00:2026-10-05" {
			t.Fatalf("vehicle run: %s", asJSON(veh))
		}
	}

	// Canonical oseth: and legacy oasa: run lookups both answer 200.
	for _, id := range []string{"oseth:run:T00:2026-10-05", "oasa:run:T00:2026-10-05"} {
		var r struct {
			Run *model.Run `json:"run"`
		}
		if code, _ := v2get(t, a, "/v2/runs/"+esc(id), &r); code != 200 || r.Run == nil || r.Run.ID != "oseth:run:T00:2026-10-05" || r.Run.Line != "oseth:L" {
			t.Fatalf("run %s: code=%d %s", id, code, asJSON(r))
		}
	}
}
