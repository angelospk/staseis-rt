package server

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/gtfs"
	"github.com/angelospk/athens-transit-rt/internal/history"
)

func writeHistoryCSV(t *testing.T, dir, name string, gz bool, rows string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if !gz {
		if err := os.WriteFile(p, []byte(history.Header+rows), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	zw := gzip.NewWriter(f)
	if _, err := zw.Write([]byte(history.Header + rows)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestRestoreTodayGTFSSeen(t *testing.T) {
	// monday1020 is 2026-10-05 10:20 Athens (07:20 UTC); fixture trips T00..T05 start at 10:00..10:50.
	now := monday1020.Add(2 * time.Hour) // 12:20 Athens (09:20 UTC)
	a := newApp(t, now)
	histDir := t.TempDir()
	ver := worldVersion(a.world())

	// T00 ran at 10:05 Athens (07:05 UTC) in an earlier gzipped hour.
	t00 := time.Date(2026, 10, 5, 10, 5, 0, 0, gtfs.Athens)
	// T01 has a mismatched GTFS version and must be ignored.
	t01 := time.Date(2026, 10, 5, 10, 15, 0, 0, gtfs.Athens)
	// T02 ran at 10:25 Athens in the current plain CSV (testing mixed .csv.gz + .csv).
	t02 := time.Date(2026, 10, 5, 10, 25, 0, 0, gtfs.Athens)
	// T03 ran yesterday and must be ignored.
	t03Yesterday := time.Date(2026, 10, 4, 10, 35, 0, 0, gtfs.Athens)
	// T04 has a fix at 00:05 today — outside T04's 10:40 window (like an overnight fix from yesterday).
	t04BadTime := time.Date(2026, 10, 5, 0, 5, 0, 0, gtfs.Athens)

	writeHistoryCSV(t, histDir, t00.UTC().Format(historyHourLayout)+".csv.gz", true,
		fmt.Sprintf("%d,L,R1,V1,37.98,23.73,%s,T00,S1,400,0,,\n", t00.Unix(), ver)+
			fmt.Sprintf("%d,L,R1,V2,37.98,23.73,old-version,T01,S1,400,0,,\n", t01.Unix()))
	writeHistoryCSV(t, histDir, now.UTC().Format(historyHourLayout)+".csv", false,
		fmt.Sprintf("%d,L,R1,V3,37.98,23.73,%s,T02,S1,500,0,,\n", t02.Unix(), ver))
	writeHistoryCSV(t, histDir, t03Yesterday.UTC().Format(historyHourLayout)+".csv.gz", true,
		fmt.Sprintf("%d,L,R1,V4,37.98,23.73,%s,T03,S1,400,0,,\n", t03Yesterday.Unix(), ver))
	writeHistoryCSV(t, histDir, t04BadTime.UTC().Format(historyHourLayout)+".csv.gz", true,
		fmt.Sprintf("%d,L,R1,V5,37.98,23.73,%s,T04,S1,400,0,,\n", t04BadTime.Unix(), ver))
	// Corrupted archive in an adjacent hour must be skipped without aborting restore.
	if err := os.WriteFile(filepath.Join(histDir, now.Add(-time.Hour).UTC().Format(historyHourLayout)+".csv.gz"), []byte("not-gzip"), 0o644); err != nil {
		t.Fatal(err)
	}

	seenN, _, err := a.restoreToday(histDir)
	if err != nil {
		t.Fatalf("restoreToday: %v", err)
	}
	if seenN != 2 {
		t.Fatalf("restored seen_trips=%d, want 2 (T00 and T02)", seenN)
	}

	_, body := get(t, a, "/v1/lines/L/schedule")
	var sr ScheduleResponse
	if err := json.Unmarshal(body, &sr); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, dep := range sr.Directions[0].Departures {
		if dep.Seen == nil {
			t.Fatalf("%s: missing seen flag", dep.Trip)
		}
		got[dep.Trip] = *dep.Seen
	}
	if !got["T00"] || !got["T02"] {
		t.Fatalf("expected T00 and T02 seen=true, got %v", got)
	}
	for _, id := range []string{"T01", "T03", "T04", "T05"} {
		if got[id] {
			t.Errorf("%s: unexpectedly marked seen=true", id)
		}
	}
}

func TestRestoreTodayRunStarts(t *testing.T) {
	// monday1020 is 2026-10-05 10:20 Athens; simulate restart at 11:30 Athens after a 10:00 bus left.
	now := time.Date(2026, 10, 5, 11, 30, 0, 0, gtfs.Athens)
	a := newApp(t, now)
	histDir := t.TempDir()
	w := a.world()
	ver := worldVersion(w)
	shapeID := w.feed.Shapes[0].ID

	tNear := time.Date(2026, 10, 5, 10, 1, 0, 0, gtfs.Athens)
	tAway := time.Date(2026, 10, 5, 10, 4, 0, 0, gtfs.Athens)

	// Write the away fix in one file and the near fix in another (out-of-order across files) to
	// verify chronological sorting before replay into runStarts.observe.
	writeHistoryCSV(t, histDir, tNear.UTC().Format(historyHourLayout)+".1.csv.gz", true,
		fmt.Sprintf("%d,L,R1,V1,37.98,23.73,%s,T00,%s,50,0,,\n", tNear.Unix(), ver, shapeID))
	writeHistoryCSV(t, histDir, tNear.UTC().Format(historyHourLayout)+".csv.gz", true,
		fmt.Sprintf("%d,L,R1,V1,37.98,23.73,%s,T00,%s,900,0,,\n", tAway.Unix(), ver, shapeID))

	_, startN, err := a.restoreToday(histDir)
	if err != nil {
		t.Fatalf("restoreToday: %v", err)
	}
	if startN != 1 {
		t.Fatalf("restored run_starts=%d, want 1", startN)
	}

	resp := ScheduleResponse{
		Line:   "L",
		Date:   "2026-10-05",
		Source: "oasa-daily",
		Directions: []ScheduleDirection{{
			Direction: 0,
			Headsign:  "EAST",
			Departures: []ScheduleDeparture{
				{T: "10:00"}, // left at 10:01 -> seen=true
				{T: "10:30"}, // no bus left by 11:30 -> seen=false
			},
		}},
	}
	a.markDailySeen(w.feed, "L", &resp, gtfs.Midnight(now), false)
	deps := resp.Directions[0].Departures
	if deps[0].Seen == nil || !*deps[0].Seen {
		t.Fatalf("10:00 departure seen=%v, want true", deps[0].Seen)
	}
	if deps[1].Seen == nil || *deps[1].Seen {
		t.Fatalf("10:30 departure seen=%v, want false", deps[1].Seen)
	}
}
