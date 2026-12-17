package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/gtfs"
	"github.com/angelospk/athens-transit-rt/internal/gtfs/gtfstest"
	"github.com/angelospk/athens-transit-rt/internal/history"
	"github.com/angelospk/athens-transit-rt/internal/release"
	"github.com/angelospk/athens-transit-rt/internal/stats"
)

func TestOfflineCommandsWithTornHistoryJournal(t *testing.T) {
	state := t.TempDir()
	hist, out := filepath.Join(state, "history"), filepath.Join(state, "stats")
	zip := gtfstest.Zip(t, gtfstest.StraightLine{Stops: 5, Trips: 1, First: 8 * 3600, Leg: 5}.Files())
	load := func(closed bool) *gtfs.Feed {
		t.Helper()
		f, err := gtfs.LoadZip(zip, gtfs.LoadOptions{Meta: gtfs.Meta{
			LastModified: "Wed, 18 Nov 2026 10:00:00 GMT", ETag: "one", Size: 123, StopSuspensions: map[string]bool{"S2": closed},
		}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := history.AthensVersions(hist, f, f.Version(), true); err != nil {
			t.Fatal(err)
		}
		return f
	}
	prev, cur := load(false), load(true)
	m, err := release.Build(cur, state)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := filepath.Join(state, "snapshot-"+m.SHA256[:16]+".bin")
	// LoadLocal migrates the legacy unversioned filename when stats opens it.
	if err := os.Rename(filepath.Join(state, release.SnapshotName), snapshot); err != nil {
		t.Fatal(err)
	}
	writeGzip := func(path string, data []byte) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		var b bytes.Buffer
		w := gzip.NewWriter(&b)
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, b.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const date = "2026-11-20" // past and outside the synthetic GTFS calendar
	writeGzip(filepath.Join(state, "daily", date+".json.gz"), []byte(`{"version":1,"date":"2026-11-20","lines":{"L":{"descr":"WEST - EAST","go":["08:00","12:00","14:00"]}}}`))
	for _, hour := range []int{8, 12, 14} {
		stamp := cur.Version()
		if hour == 8 {
			stamp = prev.Version()
		}
		at := time.Date(2026, 11, 20, hour, 0, 0, 0, gtfs.Athens)
		b := bytes.NewBufferString(history.Header)
		for s := 0; s <= 3200; s += 80 {
			fmt.Fprintf(b, "%d,L,SH,a,37980000,23720000,%s,T00,SH,%d,0,,\n", at.Unix()+int64(s/4), stamp, s)
		}
		writeGzip(filepath.Join(hist, at.UTC().Format("2006-01-02T15")+".csv.gz"), b.Bytes())
	}
	path := filepath.Join(hist, ".athens-v1", "2026-11-18.jsonl")
	good, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	torn := append(good, `{"ID":"42`...)
	if err := os.WriteFile(path, torn, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Run("stats", func(t *testing.T) {
		if err := statsCmd([]string{"-state", state, "-history", hist, "-out", out}); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(out, "days", date+".json"))
		if err != nil {
			t.Fatal(err)
		}
		var day struct{ Trips *stats.Trips }
		if err := json.Unmarshal(b, &day); err != nil {
			t.Fatal(err)
		}
		if s := day.Trips; s == nil || s.Run != 2 || s.Missed != 1 || s.GTFS != cur.Version() {
			t.Fatalf("degraded stats should retain the two exact runs only: %+v", s)
		}
	})
	t.Run("quality replay", func(t *testing.T) {
		if err := qualityReplay([]string{"-snapshot", snapshot, "-history", hist, "-version", cur.Version(), "-hour", date + "T12", "-usual", t.TempDir()}); err != nil {
			t.Fatal(err)
		}
	})
	if b, err := os.ReadFile(path); err != nil || !bytes.Equal(b, torn) {
		t.Fatalf("offline commands modified the observation log: %v", err)
	}
}
