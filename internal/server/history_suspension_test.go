package server

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/gtfs"
	"github.com/angelospk/athens-transit-rt/internal/gtfs/gtfstest"
	"github.com/angelospk/athens-transit-rt/internal/quality/replay"
	"github.com/angelospk/athens-transit-rt/internal/stats"
	"github.com/angelospk/athens-transit-rt/internal/usual"
)

// A stop disappears from the timetable, not from the shape. Exercise old CSV
// rows (no fingerprint column) through the same consumers as a server restart.
func TestSuspensionHistory(t *testing.T) {
	files := gtfstest.StraightLine{Stops: 5, Trips: 1, First: 8 * 3600, Leg: 5}.Files()
	for k, v := range files {
		files[k] = strings.ReplaceAll(v, "S2", "400507")
	}
	zip := gtfstest.Zip(t, files)
	load := func(closed bool) *gtfs.Feed {
		f, err := gtfs.LoadZip(zip, gtfs.LoadOptions{Meta: gtfs.Meta{LastModified: "Wed, 18 Nov 2026 10:00:00 GMT", ETag: "source", Size: 1234, StopSuspensions: map[string]bool{"400507": closed}}})
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	at := func(h int) time.Time { return time.Date(2026, 12, 14, h, 0, 0, 0, gtfs.Athens) }
	for _, closing := range []bool{true, false} {
		t.Run(fmt.Sprintf("closing=%t", closing), func(t *testing.T) {
			a := newApp(t, at(15))
			a.cfg.HistoryMaxBytes = 1 << 30
			dir := filepath.Join(a.cfg.StateDir, "history")
			if err := os.MkdirAll(dir, 0755); err != nil {
				t.Fatal(err)
			}
			prev, cur := load(!closing), load(closing)
			a.SetFeed(prev, nil)
			old := a.gtfsVersion()
			a.SetFeed(cur, nil)
			current := a.gtfsVersion()
			if current == old || current != cur.Version() || (cur.StopIndex("400507") < 0) != closing ||
				load(false).Version() != "2026-11-18" || load(true).Version() != "2026-11-18-closed-400507" {
				t.Fatal("public stop list or version did not change")
			}
			var inputs []string
			for _, hour := range []int{8, 12, 14} {
				// Old rows must count towards the majority too.
				stamp := old
				if hour == 14 {
					stamp = current
				}
				var b strings.Builder
				for _, veh := range []string{"a", "b"} {
					for s := 0; s <= 3200; s += 80 {
						fmt.Fprintf(&b, "%d,L,SH,%s,37980000,23720000,%s,T00,SH,%d,0,,\n", at(hour).Unix()+int64(s/4), veh, stamp, s)
					}
				}
				name := at(hour).UTC().Format(historyHourLayout) + ".csv.gz"
				writeHistoryCSV(t, dir, name, true, b.String())
				inputs = append(inputs, filepath.Join(dir, name))
			}
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			a.typicalSpeeds(ctx)
			// Exclude the all-hours fallback: a speed here must come from the old rows.
			if speed, ok := a.segs.Load().Between("SH", 0, 200, 8); !ok || speed != 4 {
				t.Errorf("08:00 speed=%v known=%v", speed, ok)
			}
			const date = "2026-12-14"
			if err := writeDailyArchive(a.dailyArchiveDir(), &dailyArchive{Version: 1, Date: date, Lines: map[string]archivedDaily{"L": {Descr: "WEST - EAST", Go: []string{"08:00", "12:00", "14:00"}}}}); err != nil {
				t.Fatal(err)
			}
			plan, err := a.statsPlan(date)
			if err != nil {
				t.Fatal(err)
			}
			d, err := stats.Compute(date, gtfs.Athens, inputs, at(15), plan)
			if err != nil || d.Trips == nil || d.Trips.Run != 3 || d.Trips.Missed != 0 || d.Trips.GTFS != current {
				t.Errorf("daily departures=%+v err=%v", d.Trips, err)
			}
			if n, _, err := a.restoreToday(dir); err != nil || n != 1 {
				t.Errorf("seen trips=%d err=%v", n, err)
			}
			passes, err := usual.BuildDayForVersions(dir, usual.ServiceDate(at(8)), a.world().versions, usual.FeedRoutes(cur))
			if err != nil || passes == nil {
				t.Fatalf("passes: %v", err)
			}
			var at8 int
			for _, p := range passes.Passes {
				if time.Unix(p.T, 0).In(gtfs.Athens).Hour() == 8 {
					if passes.Stops[p.Stop] == "400507" {
						t.Error("invented a pass at a suspended stop")
					}
					at8++
				}
			}
			if at8 != 2 {
				t.Errorf("08:00 passes %d, want both vehicles at S3", at8)
			}
			r, err := replay.Run(replay.Config{History: dir, Feed: cur, Version: current, Hour: at(8), Usual: t.TempDir()})
			if err != nil || r == nil || r.Fixes != 82 {
				t.Errorf("replay=%+v err=%v", r, err)
			}
			journal := filepath.Join(dir, ".athens-v1", "2026-11-18.jsonl")
			good, err := os.ReadFile(journal)
			if err != nil {
				t.Fatal(err)
			}
			torn := append(slices.Clone(good), `{"ID":"42`...)
			if err := os.WriteFile(journal, torn, 0o644); err != nil {
				t.Fatal(err)
			}
			usualDir := t.TempDir()
			previous := usual.ServiceDate(at(8)).AddDate(0, 0, -7)
			cached := usual.NewDay(previous)
			cached.Add("S3", "L", "EAST", at(8).AddDate(0, 0, -7).Unix())
			if err := usual.WriteDay(usualDir, cached); err != nil {
				t.Fatal(err)
			}
			for hour, want := range map[int]int{8: 0, 14: 82} {
				var warning error
				r, err := replay.Run(replay.Config{
					History: dir, Feed: cur, Version: current, Hour: at(hour), Usual: usualDir,
					Warn: func(err error) { warning = err },
				})
				if err != nil || r == nil || r.Fixes != want || r.UsualDays != 0 || warning == nil {
					t.Errorf("degraded replay at %d: want %d fixes and no cached day; got %+v err=%v warning=%v", hour, want, r, err, warning)
				}
			}
			if entries, err := os.ReadDir(usualDir); err != nil || len(entries) != 1 {
				t.Fatalf("degraded replay wrote to the configured usual cache: %v", err)
			}
			if got, err := os.ReadFile(journal); err != nil || !bytes.Equal(got, torn) {
				t.Fatalf("replay changed the observation log: %v", err)
			}
			a.SetFeed(cur, nil)
			if got, err := os.ReadFile(journal); err != nil || !bytes.Equal(got, good) || !a.world().versions.Matches(old) {
				t.Fatalf("installation did not recover the complete prefix: %v", err)
			}
			// An unrelated source with the same nominal public date and shape ID
			// must not acquire either the old data or a stale in-memory table.
			cur.Meta.ETag = "unrelated"
			a.SetFeed(cur, nil)
			if a.world().versions.Matches(a.segs.Load().Feed()) {
				t.Error("accepted a stale speed table")
			}
			plan, err = a.statsPlan(date)
			if err != nil {
				t.Fatal(err)
			}
			d, err = stats.Compute(date, gtfs.Athens, inputs, at(15), plan)
			if err != nil || d.Trips != nil {
				t.Errorf("ambiguous departures=%+v err=%v", d.Trips, err)
			}
		})
	}
}

func TestSetFeedQuarantinesCollisionDespiteTornJournal(t *testing.T) {
	a := newApp(t, time.Date(2026, 12, 14, 15, 0, 0, 0, gtfs.Athens))
	a.cfg.HistoryMaxBytes = 1 << 20
	zip := gtfstest.Zip(t, gtfstest.StraightLine{Stops: 5, Trips: 2, Headway: 30, Leg: 5}.Files())
	load := func(source string) *gtfs.Feed {
		f, err := gtfs.LoadZip(zip, gtfs.LoadOptions{Meta: gtfs.Meta{
			LastModified: "Wed, 18 Nov 2026 10:00:00 GMT", ETag: source, Size: 123, StopSuspensions: map[string]bool{"S2": true},
		}})
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	installed := load("one")
	a.SetFeed(installed, nil)
	a.SetFeed(load("two"), nil)
	path := filepath.Join(a.cfg.StateDir, "history", ".athens-v1", "2026-11-18.jsonl")
	good, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(slices.Clone(good), `{"ID":"42`...), 0o644); err != nil {
		t.Fatal(err)
	}
	a.SetFeed(installed, nil)
	if a.gtfsVersion() != installed.Version() || a.world().versions.Matches(installed.Version()) {
		t.Fatal("restart changed the public version or re-admitted an ambiguous stamp")
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, good) {
		t.Fatalf("restart left a torn tail or changed complete records: %v", err)
	}
}
