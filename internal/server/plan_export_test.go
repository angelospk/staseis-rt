package server

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/gtfs"
	"github.com/angelospk/athens-transit-rt/internal/metroaccess"
	"github.com/angelospk/athens-transit-rt/internal/model"
	"github.com/angelospk/athens-transit-rt/internal/rail"
)

func exportGet(a *App, auth string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", planExportPath, nil)
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	rec := httptest.NewRecorder()
	a.Handler().ServeHTTP(rec, req)
	return rec
}

func TestPlanExportServesTheInputAsGTFS(t *testing.T) {
	now := monday1020
	a := planAt(t, &now, func(a *App) { a.cfg.ExportToken = "s3cret" })
	rec := exportGet(a, "Bearer s3cret")
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "application/zip" || rec.Header().Get("Content-Encoding") != "" {
		t.Fatalf("code %d type %q encoding %q", rec.Code, rec.Header().Get("Content-Type"), rec.Header().Get("Content-Encoding"))
	}
	path := filepath.Join(t.TempDir(), "plan.zip")
	if err := os.WriteFile(path, rec.Body.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := gtfs.LoadZip(path, gtfs.LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Trips) == 0 || f.TripIndex("oasa:run:T02:2026-10-05") < 0 {
		t.Fatalf("trips %d", len(f.Trips))
	}
	if c := exportGet(a, "Bearer nope").Code; c != 404 {
		t.Fatalf("wrong token: %d", c)
	}
}

func TestPlanExportIs404WithoutAToken(t *testing.T) {
	now := monday1020
	a := planAt(t, &now)
	for _, auth := range []string{"", "Bearer ", "Bearer x"} {
		if rec := exportGet(a, auth); rec.Code != 404 || rec.Body.Len() != 0 {
			t.Fatalf("auth %q: %d %q", auth, rec.Code, rec.Body.String())
		}
	}
}

// Athens's export carries the metro change times (data/metro/access.json) as transfers of a
// station to itself; Thessaloniki's carries none.
func TestPlanExportFeedHasMetroInterchanges(t *testing.T) {
	now := monday1020
	a := planAt(t, &now)
	got := map[string]int{}
	for _, tr := range a.planExportFeed().Transfers {
		if tr.From != tr.To {
			t.Fatalf("transfer %+v: want a station to itself", tr)
		}
		got[tr.From] = tr.Secs
	}
	if s := got["stasy:συνταγμα-metro"]; s < 60 || s > 600 || len(got) < 4 {
		t.Fatalf("transfers %v", got)
	}
	// MOTIS keeps whole minutes: 200 s must not become 3 min.
	for id, s := range got {
		if est := metroaccess.Default().Interchanges()[id]; s%60 != 0 || s < est || s >= est+60 {
			t.Fatalf("%s: %d s is not the change time rounded up to a minute", id, s)
		}
	}
	a.city.ID = "thessaloniki"
	if tr := a.planExportFeed().Transfers; len(tr) != 0 {
		t.Fatalf("thessaloniki: %v", tr)
	}
}

// Athens's MOTIS plans add the metro enter and exit times; other cities have none.
func TestMetroAccessOnlyInAthens(t *testing.T) {
	f := metroAccessOf("athens")
	if f == nil {
		t.Fatal("athens: no metro access")
	}
	if e, x, ok := f("stasy:συνταγμα-metro"); !ok || e < 60 || x < 30 {
		t.Fatalf("Σύνταγμα %d %d %v", e, x, ok)
	}
	if _, _, ok := f("oasa:10368"); ok {
		t.Fatal("a bus stop is no metro station")
	}
	if metroAccessOf("thessaloniki") != nil {
		t.Fatal("thessaloniki has no access data")
	}
	now := monday1020
	if a := planAt(t, &now); a.metroAccess == nil {
		t.Fatal("New does not set metroAccess for athens")
	}
}

// Right after a restart no suburban board is cached: the export fetches the boards of D and D+1
// itself, so MOTIS gets the trains whatever users asked for (staseis-rt#210).
func TestPlanExportFetchesTheSuburbanBoards(t *testing.T) {
	a, fb, _ := proastiakosApp(t, wed1000)
	fb.days = map[string][]rail.SuburbanSchedule{}
	var fetched []string
	fb.fetchDay = func(day string) { fetched = append(fetched, day); fb.days[day] = subBoard() }
	days, err := a.planExportInputs(context.Background(), wed1000)
	if err != nil {
		t.Fatal(err)
	}
	trains := 0
	for _, tr := range days[0].Trips {
		if tr.Mode == model.Suburban {
			trains++
		}
	}
	d := wed1000.Format(time.DateOnly)
	if trains == 0 || fmt.Sprint(fetched) != fmt.Sprint([]string{d, wed1000.AddDate(0, 0, 1).Format(time.DateOnly)}) {
		t.Fatalf("trains %d fetched %v", trains, fetched)
	}
}

// A board that cannot be fetched fails the export: the refresh keeps the last good feed.
func TestPlanExportFailsWithoutASuburbanBoard(t *testing.T) {
	a, fb, _ := proastiakosApp(t, wed1000)
	fb.days = map[string][]rail.SuburbanSchedule{}
	if _, err := a.planExportInputs(context.Background(), wed1000); err == nil {
		t.Fatal("export without a suburban board")
	}
}
