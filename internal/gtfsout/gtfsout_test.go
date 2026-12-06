package gtfsout

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/gtfs"
	"github.com/angelospk/athens-transit-rt/internal/plan"
)

func day(date string) *plan.Input {
	noon, err := time.ParseInLocation(time.DateOnly, date, gtfs.Athens)
	if err != nil {
		panic(err)
	}
	noon = noon.Add(12 * time.Hour)
	return &plan.Input{Day: date, Ref: gtfs.ServiceDay(noon)}
}

var shared = [][2]float64{{37.97, 23.72}, {37.98, 23.73}, {37.99, 23.74}}

// fixture: D has a bus trip on a shared shape, a metro trip past midnight, a trip with one call
// (skipped) and a trip whose times go back (skipped); D+1 repeats the bus Run id (a duplicate)
// and has one new bus trip on the same shape.
func fixture() []*plan.Input {
	d := day("2026-12-04")
	d.Stops = []plan.Stop{
		{ID: "oasa:1", Lat: 37.97, Lon: 23.72},
		{ID: "oasa:2", Lat: 37.98, Lon: 23.73},
		{ID: "stasy:a", Lat: 37.99, Lon: 23.74, Station: true},
		{ID: "stasy:b", Lat: 38.00, Lon: 23.75, Station: true},
		{ID: "oasa:unused", Lat: 38.1, Lon: 23.8},
	}
	d.Shapes = [][][2]float64{shared}
	d.Trips = []plan.Trip{
		{Line: "oasa:040", Mode: "bus", Headsign: "Πειραιάς", Run: "oasa:run:T1:2026-12-04", Pattern: "oasa:p1", Shape: 0,
			Times: []plan.StopTime{{Stop: 0, Arr: 8 * 3600, Dep: 8 * 3600}, {Stop: 1, Arr: 8*3600 + 300, Dep: 8*3600 + 330}}},
		{Line: "stasy:M2", Mode: "metro", Headsign: "Ελληνικό", Run: "stasy:run:9:2026-12-04", Shape: -1,
			Times: []plan.StopTime{{Stop: 2, Arr: 24*3600 + 600, Dep: 24*3600 + 600}, {Stop: 3, Arr: 25*3600 + 5, Dep: 25*3600 + 5}}},
		{Line: "oasa:040", Mode: "bus", Run: "oasa:run:one:2026-12-04", Shape: -1,
			Times: []plan.StopTime{{Stop: 0, Arr: 9 * 3600, Dep: 9 * 3600}}},
		{Line: "oasa:040", Mode: "bus", Run: "oasa:run:back:2026-12-04", Shape: -1,
			Times: []plan.StopTime{{Stop: 0, Arr: 9 * 3600, Dep: 9 * 3600}, {Stop: 1, Arr: 8 * 3600, Dep: 8 * 3600}}},
	}
	d1 := day("2026-12-05")
	d1.Stops = []plan.Stop{{ID: "oasa:2", Lat: 37.98, Lon: 23.73}, {ID: "oasa:1", Lat: 37.97, Lon: 23.72}}
	d1.Shapes = [][][2]float64{shared}
	d1.Trips = []plan.Trip{
		{Line: "oasa:040", Mode: "bus", Run: "oasa:run:T1:2026-12-04", Shape: -1,
			Times: []plan.StopTime{{Stop: 1, Arr: 3600, Dep: 3600}, {Stop: 0, Arr: 4000, Dep: 4000}}},
		{Line: "oasa:040", Mode: "bus", Headsign: "Σύνταγμα", Run: "oasa:run:T2:2026-12-05", Shape: 0,
			Times: []plan.StopTime{{Stop: 1, Arr: 7 * 3600, Dep: 7 * 3600}, {Stop: 0, Arr: 7*3600 + 400, Dep: 7*3600 + 400}}},
	}
	return []*plan.Input{d, d1}
}

func meta() Feed {
	return Feed{
		AgencyID: "athens", AgencyName: "Athens", AgencyURL: "https://transit.haroldpoi.dev",
		StopName: func(id string) string {
			if id == "oasa:1" {
				return "Σύνταγμα"
			}
			return ""
		},
		Line: func(id string) LineInfo {
			if id == "oasa:040" {
				return LineInfo{Short: "040", Long: "Σύνταγμα - Πειραιάς", Color: "0055aa", TextColor: "ffffff"}
			}
			return LineInfo{}
		},
		Transfers: []Transfer{{From: "stasy:a", To: "stasy:b", Secs: 240}},
	}
}

func write(t *testing.T) ([]byte, Counts) {
	t.Helper()
	var buf bytes.Buffer
	c, err := Write(&buf, meta(), fixture()...)
	if err != nil {
		t.Fatal(err)
	}
	return buf.Bytes(), c
}

func files(t *testing.T, b []byte) map[string]string {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, f := range zr.File {
		r, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(r)
		r.Close()
		out[f.Name] = string(data)
	}
	return out
}

func TestWriteCounts(t *testing.T) {
	_, c := write(t)
	want := Counts{Stops: 4, Routes: 2, Trips: 3, StopTimes: 6, Shapes: 1, Skipped: 2, Duplicates: 1, Transfers: 1}
	if c != want {
		t.Fatalf("counts %+v, want %+v", c, want)
	}
}

func TestWriteLoadsWithOurReader(t *testing.T) {
	b, _ := write(t)
	path := filepath.Join(t.TempDir(), "feed.zip")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := gtfs.LoadZip(path, gtfs.LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Trips) != 3 || len(f.Stops) != 4 || len(f.Shapes) != 1 {
		t.Fatalf("trips %d stops %d shapes %d", len(f.Trips), len(f.Stops), len(f.Shapes))
	}
	if f.TripIndex("oasa:run:T1:2026-12-04") < 0 || f.TripIndex("oasa:run:T2:2026-12-05") < 0 ||
		f.TripIndex("stasy:run:9:2026-12-04") < 0 {
		t.Fatal("trip_id is not the Run id")
	}
	if f.StopIndex("oasa:unused") >= 0 {
		t.Fatal("a stop no trip calls at is written")
	}
	if s := f.Stops[f.StopIndex("oasa:1")]; s.Name != "Σύνταγμα" {
		t.Fatalf("stop name %q", s.Name)
	}
	if s := f.Stops[f.StopIndex("stasy:b")]; s.Name != "stasy:b" {
		t.Fatalf("a stop with no name takes its id, got %q", s.Name)
	}
	m := f.Trip(f.TripIndex("stasy:run:9:2026-12-04"))
	if got := f.Routes[m.Route]; got.Type != 1 || got.ID != "stasy:M2" || got.ShortName != "M2" {
		t.Fatalf("metro route %+v", got)
	}
	if st := f.StopTime(m, 1); st.Arr != 25*3600+5 {
		t.Fatalf("past-midnight arrival %d", st.Arr)
	}
	bus := f.Trip(f.TripIndex("oasa:run:T1:2026-12-04"))
	if r := f.Routes[bus.Route]; r.Type != 3 || r.ShortName != "040" || r.LongName != "Σύνταγμα - Πειραιάς" || r.Color != "0055aa" {
		t.Fatalf("bus route %+v", r)
	}
	if f.Headsign(bus) != "Πειραιάς" || bus.Shape < 0 {
		t.Fatalf("headsign %q shape %d", f.Headsign(bus), bus.Shape)
	}
	if st := f.StopTime(bus, 1); st.Arr != 8*3600+300 || st.Dep != 8*3600+330 {
		t.Fatalf("bus times %+v", st)
	}
	// The duplicate Run keeps the first service day's times.
	if st := f.StopTime(bus, 0); st.Dep != 8*3600 {
		t.Fatalf("duplicate replaced the first: %+v", st)
	}
	d := f.Services[bus.Service]
	if f.Exceptions[int64(bus.Service)<<32|20261204] != 1 || f.Exceptions[int64(bus.Service)<<32|20261205] != 0 {
		t.Fatalf("service %+v runs on the wrong dates", d)
	}
	t2 := f.Trip(f.TripIndex("oasa:run:T2:2026-12-05"))
	if f.Exceptions[int64(t2.Service)<<32|20261205] != 1 {
		t.Fatal("D+1 trip not on D+1")
	}
}

func TestWriteFiles(t *testing.T) {
	b, _ := write(t)
	fs := files(t, b)
	for _, name := range []string{"agency.txt", "stops.txt", "routes.txt", "trips.txt", "stop_times.txt",
		"calendar.txt", "calendar_dates.txt", "shapes.txt", "transfers.txt"} {
		if _, ok := fs[name]; !ok {
			t.Fatalf("%s missing", name)
		}
	}
	if !strings.Contains(fs["agency.txt"], "Europe/Athens") {
		t.Fatal("agency timezone")
	}
	if !strings.Contains(fs["stop_times.txt"], "25:00:05") {
		t.Fatalf("times past 24:00 are written as GTFS hours: %s", fs["stop_times.txt"])
	}
	if !strings.Contains(fs["transfers.txt"], "stasy:a,stasy:b,2,240") {
		t.Fatalf("transfers.txt: %s", fs["transfers.txt"])
	}
	if strings.Contains(fs["trips.txt"], "oasa:run:one:") || strings.Contains(fs["trips.txt"], "oasa:run:back:") {
		t.Fatal("a skipped trip is written")
	}
}

func TestWriteIsDeterministic(t *testing.T) {
	a, _ := write(t)
	b, _ := write(t)
	if !bytes.Equal(a, b) {
		t.Fatal("two writes of the same input differ (zip timestamps or map order)")
	}
}

func TestWriteNeedsAnInput(t *testing.T) {
	if _, err := Write(io.Discard, meta()); err == nil {
		t.Fatal("no Input: want an error")
	}
}

// An export with no valid trip in any day is an error: the handler answers 503 and MOTIS keeps
// the last zip.
func TestWriteNeedsATrip(t *testing.T) {
	in := &plan.Input{Day: "2026-12-07", Stops: []plan.Stop{{ID: "a"}}, Trips: []plan.Trip{{Run: "r", Times: []plan.StopTime{{Stop: 0}}}}}
	if _, err := Write(io.Discard, meta(), in); err == nil {
		t.Fatal("no valid trip: want an error")
	}
}

func TestHandlerToken(t *testing.T) {
	build := func(_ context.Context, w io.Writer) error { _, err := w.Write([]byte("PK-zip")); return err }
	cases := []struct {
		name, token, auth, method string
		code                      int
	}{
		{"no token configured", "", "Bearer x", "GET", http.StatusNotFound},
		{"no header", "s3cret", "", "GET", http.StatusNotFound},
		{"wrong token", "s3cret", "Bearer nope", "GET", http.StatusNotFound},
		{"not bearer", "s3cret", "s3cret", "GET", http.StatusNotFound},
		{"HEAD builds nothing", "s3cret", "Bearer s3cret", "HEAD", http.StatusNotFound},
		{"right token", "s3cret", "Bearer s3cret", "GET", http.StatusOK},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(c.method, "/internal/plan-gtfs.zip", nil)
			if c.auth != "" {
				req.Header.Set("Authorization", c.auth)
			}
			Handler(c.token, build).ServeHTTP(rec, req)
			if rec.Code != c.code {
				t.Fatalf("code %d, want %d", rec.Code, c.code)
			}
			// Also on a 404: Cloudflare caches a .zip 404 and would serve it to the next request.
			if rec.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("Cache-Control: no-store (Cloudflare must not cache it)")
			}
			if c.code == http.StatusOK {
				if rec.Header().Get("Content-Type") != "application/zip" || rec.Body.String() != "PK-zip" {
					t.Fatalf("body %q type %q", rec.Body.String(), rec.Header().Get("Content-Type"))
				}
			}
		})
	}
}

func TestHandlerBuildError(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/internal/plan-gtfs.zip", nil)
	req.Header.Set("Authorization", "Bearer s3cret")
	Handler("s3cret", func(context.Context, io.Writer) error { return errors.New("not ready") }).ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("code %d, want 503 when the input is not ready", rec.Code)
	}
}

// One export at a time: a second request while one builds gets 503 at once.
func TestHandlerOneAtATime(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	h := Handler("s3cret", func(_ context.Context, w io.Writer) error {
		close(started)
		<-release
		_, err := w.Write([]byte("PK"))
		return err
	})
	req := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, "/internal/plan-gtfs.zip", nil)
		r.Header.Set("Authorization", "Bearer s3cret")
		h.ServeHTTP(rec, r)
		return rec
	}
	done := make(chan *httptest.ResponseRecorder)
	go func() { done <- req() }()
	<-started
	if rec := req(); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("second request: %d, want 503", rec.Code)
	}
	close(release)
	if rec := <-done; rec.Code != http.StatusOK {
		t.Fatalf("first request: %d", rec.Code)
	}
}
