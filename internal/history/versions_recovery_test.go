package history

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/angelospk/athens-transit-rt/internal/gtfs"
	"github.com/angelospk/athens-transit-rt/internal/gtfs/gtfstest"
)

func journalFixture(t *testing.T) (string, string, func(bool, string) *gtfs.Feed) {
	t.Helper()
	dir := t.TempDir()
	zip := gtfstest.Zip(t, gtfstest.StraightLine{Stops: 5, Trips: 2, Headway: 30, Leg: 5}.Files())
	return dir, filepath.Join(dir, ".athens-v1", "2026-11-18.jsonl"), func(closed bool, source string) *gtfs.Feed {
		t.Helper()
		f, err := gtfs.LoadZip(zip, gtfs.LoadOptions{Meta: gtfs.Meta{
			LastModified: "Wed, 18 Nov 2026 10:00:00 GMT", ETag: source, Size: 123, StopSuspensions: map[string]bool{"S2": closed},
		}})
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
}

func journalBytes(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func setJournal(t *testing.T, path string, b []byte) {
	t.Helper()
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func addVersion(t *testing.T, dir string, f *gtfs.Feed) {
	t.Helper()
	if _, err := AthensVersions(dir, f, f.Version(), true); err != nil {
		t.Fatal(err)
	}
}

func observationLine(t *testing.T, f *gtfs.Feed) []byte {
	t.Helper()
	var b bytes.Buffer
	id, err := identity(f)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.NewEncoder(&b).Encode(observation{id, f.Meta.StopSuspensions}); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestAthensVersionsTruncatedTailPreservesCollision(t *testing.T) {
	dir, path, load := journalFixture(t)
	closed, closedOther, open := load(true, "one"), load(true, "two"), load(false, "one")
	addVersion(t, dir, closed)
	// The collision must remain sticky even after seeing the original identity again.
	addVersion(t, dir, closedOther)
	good := journalBytes(t, path)
	tail := append(append([]byte{}, good...), []byte(`{"ID":"42`)...)
	setJournal(t, path, tail)
	for _, readOnly := range []bool{true, false} {
		v, _ := AthensVersions(dir, closed, closed.Version(), !readOnly)
		if v.Matches(closed.Version()) {
			t.Errorf("collision escaped quarantine; readOnly=%v", readOnly)
		}
	}
	if b := journalBytes(t, path); !bytes.Equal(b, good) {
		t.Error("restart did not preserve exactly the complete records")
	}
	addVersion(t, dir, open)
	v, err := AthensVersions(dir, open, open.Version(), false)
	if err != nil || !v.Matches(open.Version()) || v.Matches(closed.Version()) {
		t.Fatalf("recovered or imported a collided stamp: %v, %v", v, err)
	}
}

func TestTruncatedJournalExactReadAndRestart(t *testing.T) {
	dir, path, load := journalFixture(t)
	closed, open := load(true, "one"), load(false, "one")
	addVersion(t, dir, closed)
	good := journalBytes(t, path)
	opening := observationLine(t, open)
	for i := 1; i < len(opening); i++ {
		tail := append(append([]byte{}, good...), opening[:i]...)
		setJournal(t, path, tail)
		v, err := AthensVersions(dir, open, open.Version(), false)
		if err == nil || !v.Matches(open.Version()) || v.Matches(closed.Version()) || !bytes.Equal(tail, journalBytes(t, path)) {
			t.Fatalf("cut at byte %d not exact-only read with warning/no writes: %v, %v", i, v, err)
		}
		v, err = AthensVersions(dir, open, open.Version(), true)
		if err != nil || !v.Matches(closed.Version()) || !v.Matches(open.Version()) {
			t.Fatalf("cut at byte %d not safely recoverable: %v, %v", i, v, err)
		}
		if got, want := journalBytes(t, path), append(append([]byte{}, good...), opening...); !bytes.Equal(got, want) {
			t.Fatalf("cut at byte %d changed the good prefix or duplicated the durable observation", i)
		}
	}
}

func TestObservationJournalCorruptionIsNotRepaired(t *testing.T) {
	for name, middle := range map[string]string{
		"interior cut":                     `{"ID":"42` + "\n",
		"interior malformed":               "!\n",
		"invalid digest even when cut":     `{"ID":"partial`,
		"invalid syntax at EOF":            `{"ID":,}`,
		"unknown field at EOF":             `{"NO`,
		"invalid closed value at EOF":      `{"ID":"` + strings.Repeat("a", 64) + `","Closed":{"S2":3`,
		"interior complete semantic error": "{}\n",
	} {
		t.Run(name, func(t *testing.T) {
			dir, path, load := journalFixture(t)
			closed, closedOther, open := load(true, "one"), load(true, "two"), load(false, "one")
			addVersion(t, dir, closed)
			good := journalBytes(t, path)
			corrupt := append(append([]byte{}, good...), middle...)
			// Known conflicts after an invalid but newline-framed row must still count.
			if strings.HasSuffix(middle, "\n") {
				corrupt = append(corrupt, observationLine(t, closedOther)...)
			}
			setJournal(t, path, corrupt)
			for _, record := range []bool{false, true} {
				v, err := AthensVersions(dir, open, open.Version(), record)
				if err == nil || !v.Matches(open.Version()) || v.Matches(closed.Version()) {
					t.Fatalf("non-recoverable evidence not handled conservatively: %v %v", v, err)
				}
				if strings.HasSuffix(middle, "\n") {
					v, err = AthensVersions(dir, closed, closed.Version(), record)
					if err == nil || v.Matches(closed.Version()) {
						t.Fatalf("collision lost after corrupt record: %v %v", v, err)
					}
				}
				if !bytes.Equal(corrupt, journalBytes(t, path)) {
					t.Fatal("rewrote bytes of non-recoverable journal")
				}
			}
		})
	}
}

func TestObservedCollisionInCompleteObjectWithoutNewline(t *testing.T) {
	dir, path, load := journalFixture(t)
	a, b := load(true, "one"), load(true, "two")
	addVersion(t, dir, a)
	line := observationLine(t, b)
	want := append(journalBytes(t, path), line...)
	setJournal(t, path, want[:len(want)-1])
	v, err := AthensVersions(dir, a, a.Version(), false)
	if err == nil || v.Matches(a.Version()) {
		t.Fatalf("complete observation without LF must still quarantine: %v %v", v, err)
	}
	v, err = AthensVersions(dir, a, a.Version(), true)
	if err != nil || v.Matches(a.Version()) || !bytes.Equal(want, journalBytes(t, path)) {
		t.Fatalf("completion lost or duplicated the observed collision: %v %v", v, err)
	}
}

func TestObservationPrefixAtEveryByte(t *testing.T) {
	for _, closed := range []map[string]bool{nil, {}, {"S1": true, "S2": false, "é/<>\\\"": true}} {
		b, err := json.Marshal(observation{strings.Repeat("a", 64), closed})
		if err != nil {
			t.Fatal(err)
		}
		for i := 1; i < len(b); i++ {
			if !partialObservation(b[:i]) {
				t.Errorf("failed to recognize byte cut %d of %q", i, b)
			}
		}
		if partialObservation(b) {
			t.Errorf("complete observation treated as partial: %q", b)
		}
	}
}

func TestObservationJournalCap(t *testing.T) {
	write := func(t *testing.T, path string, raw []byte) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		setJournal(t, path, raw)
	}

	t.Run("read over limit", func(t *testing.T) {
		dir, path, load := journalFixture(t)
		closedOne, closedOther := load(true, "one"), load(true, "two")
		openOne := load(false, "one")
		alias := load(false, "one")
		// Same source identity as openOne; only the closed stops differ.
		alias.Meta.StopSuspensions = map[string]bool{"S2": false, "S3": true}

		// Keep a proven collision and an alias candidate inside the parsed prefix.
		prefix := append([]byte{}, observationLine(t, closedOne)...)
		prefix = append(prefix, observationLine(t, closedOther)...)
		prefix = append(prefix, observationLine(t, alias)...)
		line := observationLine(t, closedOne)
		raw := append(prefix, bytes.Repeat(line, maxJournalBytes/len(line)+1)...)
		if len(raw) <= maxJournalBytes {
			t.Fatalf("journal %d bytes is not over cap", len(raw))
		}
		write(t, path, raw)

		for _, record := range []bool{false, true} {
			v, err := AthensVersions(dir, closedOne, closedOne.Version(), record)
			if err == nil || !strings.Contains(err.Error(), "exceeds") {
				t.Fatalf("record=%v: over-limit read error = %v", record, err)
			}
			if v.Matches(closedOne.Version()) {
				t.Fatalf("record=%v: over-limit read escaped known collision", record)
			}
			if !bytes.Equal(raw, journalBytes(t, path)) {
				t.Fatalf("record=%v: over-limit read changed journal", record)
			}

			v, err = AthensVersions(dir, openOne, openOne.Version(), record)
			if err == nil || !strings.Contains(err.Error(), "exceeds") {
				t.Fatalf("record=%v: over-limit read error = %v", record, err)
			}
			if !v.Matches(openOne.Version()) || v.Matches(alias.Version()) || v.Matches(closedOne.Version()) {
				t.Fatalf("record=%v: over-limit read trusted alias or collision: %v", record, v)
			}
			if !bytes.Equal(raw, journalBytes(t, path)) {
				t.Fatalf("record=%v: over-limit read changed journal", record)
			}
		}
	})

	t.Run("append over limit", func(t *testing.T) {
		dir, path, load := journalFixture(t)
		closedOne, openOne := load(true, "one"), load(false, "one")
		base, add := observationLine(t, closedOne), observationLine(t, openOne)
		n := (maxJournalBytes-len(add))/len(base) + 1
		raw := bytes.Repeat(base, n)
		if len(raw) > maxJournalBytes || len(raw)+len(add) <= maxJournalBytes {
			t.Fatalf("bad sizing: base=%d add=%d total=%d cap=%d", len(raw), len(add), len(raw)+len(add), maxJournalBytes)
		}
		write(t, path, raw)

		v, err := AthensVersions(dir, openOne, openOne.Version(), true)
		if err == nil || !strings.Contains(err.Error(), "would exceed") {
			t.Fatalf("over-limit append error = %v, versions = %v", err, v)
		}
		if !bytes.Equal(raw, journalBytes(t, path)) {
			t.Fatal("failed append changed journal")
		}
	})
}
