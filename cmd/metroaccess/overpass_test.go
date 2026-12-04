package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// The fixtures are a small piece of a real Overpass answer (Πανεπιστήμιο, Μοναστηράκι, Κηφισιά
// and their entrances). overpass_expected_stations.json is what seed/build.py of the
// metro-exits project makes of the same two files: the Go port must give the same stations,
// entrances and flags.

func readTestdata(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestOverpassStationsMatchBuildPy(t *testing.T) {
	got, err := stationsFromOverpass(readTestdata(t, "overpass_full.json"), readTestdata(t, "overpass_routes.json"), "2026-12-04")
	if err != nil {
		t.Fatal(err)
	}
	var want StationsFile
	if err := json.Unmarshal(readTestdata(t, "overpass_expected_stations.json"), &want); err != nil {
		t.Fatal(err)
	}
	if got.Generated != "2026-12-04" || !strings.Contains(got.Source, "OpenStreetMap") {
		t.Errorf("generated/source = %q / %q", got.Generated, got.Source)
	}
	for l, ls := range want.Lines {
		if !reflect.DeepEqual(got.Lines[l].Stations, ls.Stations) {
			t.Errorf("line %s = %v, want %v", l, got.Lines[l].Stations, ls.Stations)
		}
	}
	if len(got.Stations) != len(want.Stations) {
		t.Fatalf("%d stations, want %d", len(got.Stations), len(want.Stations))
	}
	byID := map[int64]InStation{}
	for _, s := range got.Stations {
		byID[s.ID] = s
	}
	for _, w := range want.Stations {
		g, ok := byID[w.ID]
		if !ok {
			t.Errorf("station %d %s missing", w.ID, w.Name)
			continue
		}
		if g.Name != w.Name || g.NameEn != w.NameEn || g.Lat != w.Lat || g.Lon != w.Lon || !reflect.DeepEqual(g.Lines, w.Lines) {
			t.Errorf("station %d = %+v, want %+v", w.ID, g, w)
		}
		ge := map[int64]InEntrance{}
		for _, e := range g.Entrances {
			ge[e.ID] = e
		}
		if len(ge) != len(w.Entrances) {
			t.Errorf("%s: %d entrances, want %d", w.Name, len(ge), len(w.Entrances))
		}
		for _, we := range w.Entrances {
			e, ok := ge[we.ID]
			if !ok {
				t.Errorf("%s: entrance %d missing", w.Name, we.ID)
				continue
			}
			wf, gf := "", ""
			if we.Flag != nil {
				wf = *we.Flag
			}
			if e.Flag != nil {
				gf = *e.Flag
			}
			if e.Lat != we.Lat || e.Lon != we.Lon || e.Name != we.Name || e.Wheelchair != we.Wheelchair || e.Elevator != we.Elevator || gf != wf {
				t.Errorf("%s: entrance %d = %+v (flag %q), want %+v (flag %q)", w.Name, we.ID, e, gf, we, wf)
			}
		}
	}
	// The duplicate that generate() drops.
	var dup *InEntrance
	for _, e := range byID[250920014].Entrances {
		if e.ID == 11746775571 {
			dup = &e
		}
	}
	if dup == nil || dup.Flag == nil || *dup.Flag != "likely_duplicate" {
		t.Errorf("entrance 11746775571 = %+v, want flag likely_duplicate", dup)
	}
}

func TestOverpassRefusesAnAnswerWithNoStations(t *testing.T) {
	_, err := stationsFromOverpass([]byte(`{"elements": []}`), []byte(`{"elements": []}`), "2026-12-04")
	if err == nil {
		t.Fatal("want an error for an empty answer")
	}
}

// ---- fetch: retry, backoff, mirror ----

type fakeOverpass struct {
	replies []fakeReply // by call
	calls   []string    // endpoint of each call
}

type fakeReply struct {
	body string
	err  error
}

func (f *fakeOverpass) post(url, q string) ([]byte, error) {
	f.calls = append(f.calls, url)
	r := f.replies[len(f.calls)-1]
	return []byte(r.body), r.err
}

func TestOverpassFetchRetriesThenSucceeds(t *testing.T) {
	f := &fakeOverpass{replies: []fakeReply{
		{err: &httpStatusError{Code: 429}}, {body: "<html>runtime error</html>"}, {body: `{"elements": []}`},
	}}
	var slept []time.Duration
	b, err := overpassFetch("q", f.post, func(d time.Duration) { slept = append(slept, d) }, []string{"A", "B"}, []time.Duration{10 * time.Second, 30 * time.Second, 60 * time.Second})
	if err != nil || string(b) != `{"elements": []}` {
		t.Fatalf("got %q, %v", b, err)
	}
	if !reflect.DeepEqual(f.calls, []string{"A", "A", "A"}) {
		t.Errorf("calls = %v, want 3 tries on the first endpoint", f.calls)
	}
	if !reflect.DeepEqual(slept, []time.Duration{10 * time.Second, 30 * time.Second}) {
		t.Errorf("slept = %v, want 10 s then 30 s", slept)
	}
}

func TestOverpassFetchFallsBackToTheMirror(t *testing.T) {
	bad := fakeReply{err: &httpStatusError{Code: 503}}
	f := &fakeOverpass{replies: []fakeReply{bad, bad, bad, bad, {body: `{"elements": [1]}`}}}
	var slept []time.Duration
	b, err := overpassFetch("q", f.post, func(d time.Duration) { slept = append(slept, d) }, []string{"A", "B"}, []time.Duration{time.Second, 2 * time.Second, 3 * time.Second})
	if err != nil || string(b) != `{"elements": [1]}` {
		t.Fatalf("got %q, %v", b, err)
	}
	if !reflect.DeepEqual(f.calls, []string{"A", "A", "A", "A", "B"}) {
		t.Errorf("calls = %v, want 4 tries on A, then B", f.calls)
	}
	if len(slept) != 3 {
		t.Errorf("slept %v, want 3 sleeps (none after the last try of an endpoint)", slept)
	}
}

func TestOverpassFetchGivesUpAfterAllMirrors(t *testing.T) {
	f := &fakeOverpass{}
	for i := 0; i < 8; i++ {
		f.replies = append(f.replies, fakeReply{err: &httpStatusError{Code: 500}})
	}
	_, err := overpassFetch("q", f.post, func(time.Duration) {}, []string{"A", "B"}, []time.Duration{0, 0, 0})
	if err == nil || len(f.calls) != 8 {
		t.Fatalf("err = %v after %d calls, want an error after 8", err, len(f.calls))
	}
}

func TestOverpassFetchStopsOnAClientError(t *testing.T) {
	f := &fakeOverpass{replies: []fakeReply{{err: &httpStatusError{Code: 400}}, {body: `{"elements": []}`}}}
	_, err := overpassFetch("q", f.post, func(time.Duration) {}, []string{"A", "B"}, []time.Duration{0})
	if err == nil || len(f.calls) != 1 {
		t.Fatalf("err = %v after %d calls, want an error after 1 (a bad query does not get better)", err, len(f.calls))
	}
}

func TestOverpassFetchRetriesAServerSideRuntimeError(t *testing.T) {
	f := &fakeOverpass{replies: []fakeReply{
		{body: `{"elements": [], "remark": "runtime error: Query timed out in \"query\" at line 1"}`},
		{body: `{"elements": [2]}`},
	}}
	b, err := overpassFetch("q", f.post, func(time.Duration) {}, []string{"A"}, []time.Duration{0, 0})
	if err != nil || !strings.Contains(string(b), "[2]") {
		t.Fatalf("got %q, %v; want the second answer", b, err)
	}
}

func TestOverpassPostOverHTTP(t *testing.T) {
	var gotQuery, gotUA string
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		if n == 1 {
			http.Error(w, "busy", http.StatusTooManyRequests)
			return
		}
		_ = r.ParseForm()
		gotQuery, gotUA = r.PostForm.Get("data"), r.UserAgent()
		_, _ = w.Write([]byte(`{"elements": []}`))
	}))
	defer srv.Close()
	b, err := overpassFetch("[out:json];x;", overpassPost, func(time.Duration) {}, []string{srv.URL}, []time.Duration{0})
	if err != nil || string(b) != `{"elements": []}` {
		t.Fatalf("got %q, %v", b, err)
	}
	if gotQuery != "[out:json];x;" || !strings.Contains(gotUA, "athens-transit-rt") {
		t.Errorf("query %q, user agent %q", gotQuery, gotUA)
	}
	if n != 2 {
		t.Errorf("%d requests, want 2 (429, then OK)", n)
	}
}
