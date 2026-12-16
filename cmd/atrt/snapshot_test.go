package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/gtfs"
	"github.com/angelospk/athens-transit-rt/internal/gtfs/gtfstest"
	"github.com/angelospk/athens-transit-rt/internal/release"
	"github.com/angelospk/athens-transit-rt/internal/staticsite"
	"github.com/angelospk/athens-transit-rt/internal/telematics"
	"github.com/angelospk/athens-transit-rt/internal/upstreamgtfs"
)

// A closure and a reopening can both occur while CKAN still serves the same expired zip.
func TestSnapshotStopClosure(t *testing.T) {
	files := gtfstest.StraightLine{Stops: 3, Trips: 2, First: 36000, Headway: 10, Leg: 5}.Files()
	for name, body := range files {
		files[name] = strings.ReplaceAll(body, "S1", "400507")
	}
	zip := gtfstest.Zip(t, files)
	dir := t.TempDir()
	t.Setenv("GITHUB_OUTPUT", "")
	var routes string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ckan":
			fmt.Fprintf(w, `{"success":true,"result":{"resources":[{"id":%q,"url":"http://%s/feed"}]}}`, upstreamgtfs.Resource, r.Host)
		case "/feed":
			w.Header().Set("ETag", `"same"`)
			http.ServeFile(w, r, zip)
		case "/manifest":
			http.ServeFile(w, r, filepath.Join(dir, release.ManifestName))
		case "/api":
			if r.URL.Query().Get("act") != "webRoutesForStop" || r.URL.Query().Get("p1") != "400507" {
				t.Errorf("unexpected lookup %s", r.URL)
			}
			fmt.Fprint(w, routes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	args := []string{"--ckan", srv.URL + "/ckan", "--manifest-url", srv.URL + "/manifest",
		"--if-changed", "--names=false", "--work", dir, "--site", dir, "--out", dir}
	client := telematics.New(srv.URL+"/api", nil)
	notices := []stopSuspension{{"400507", time.Date(2026, 12, 1, 12, 18, 7, 0, gtfs.Athens)}}
	build := func(hour int, response string, want []string) string {
		t.Helper()
		routes = response
		if err := buildSnapshot(args, client, time.Date(2026, 12, 1, hour, 0, 0, 0, gtfs.Athens), notices); err != nil {
			t.Fatal(err)
		}
		f, m, err := (&release.Fetcher{Dir: dir}).LoadLocal()
		if err != nil || f == nil {
			t.Fatalf("load snapshot: %v", err)
		}
		served := slices.Contains(want, "400507")
		got := staticsite.LineFileOf(f, "L").Variants["SH"].Stops
		if !slices.Equal(got, want) || (f.StopIndex("400507") >= 0) != served {
			t.Fatalf("snapshot stops %v, want %v", got, want)
		}
		site, err := os.ReadFile(filepath.Join(dir, "static/v1/lines/L.json"))
		if err != nil || strings.Contains(string(site), "400507") != served {
			t.Fatalf("static line: %s %v", site, err)
		}
		for i := range f.Trips {
			trip := &f.Trips[i]
			last := f.StopTime(trip, len(want)-1)
			if last.Seq != 3 || last.Arr-f.Start(trip) != 600 {
				t.Fatalf("downstream stop retimed or renumbered: %+v", last)
			}
		}
		return m.GTFSVersion
	}
	open := []string{"S0", "400507", "S2"}
	before := build(12, "", open)
	suspended := []string{"S0", "S2"}
	closed := build(13, "null", suspended) // first check unavailable: the verified notice applies
	build(14, "[]", suspended)
	reopened := build(15, `[{"RouteCode":5205}]`, open)
	args = append(args, "--if-changed=false")
	build(16, "", open) // a failed lookup must not undo a reopening during a forced build
	args = append(args, "--if-changed=true")
	build(17, "[]", suspended) // an explicit empty list also triggers a rebuild
	if before == closed || closed == reopened {
		t.Fatal("static cache key unchanged")
	}
}
