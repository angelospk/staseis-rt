package history

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/angelospk/athens-transit-rt/internal/match"
)

func TestAthensARM64Replay(t *testing.T) {
	dir, path, load := journalFixture(t)
	f := load(true, "one")
	// Off-centre stops on a bend expose the different rounding paths.
	f.Shapes[0].Points[1][0] += 0.0007
	f.Stops[0].Lon += 0.0004
	f.Stops[len(f.Stops)-1].Lon -= 0.0003
	const archived = "8d833c3882a8e3f3eacd17d319df2e14b5439429ce2d0f5a542f1abc178825b3"
	id, err := geometryIdentity(f, match.AthensArchiveGeometry(f))
	if err != nil || id != archived {
		t.Fatalf("archive geometry %s: %v", id, err)
	}
	addVersion(t, dir, f)
	data, err := json.Marshal(observation{archived, f.Meta.StopSuspensions})
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, '\n')
	setJournal(t, path, data)
	check := func(want bool) {
		t.Helper()
		v, err := AthensVersions(dir, f, f.Version(), false)
		if err != nil || v.Matches(f.Version()) != want {
			t.Fatalf("want accepted %v, got %+v %v", want, v, err)
		}
	}
	check(true)
	// Reopening an interior stop changes the stamp. The unobserved public
	// version still needs the old suspension alias from the validated source.
	closed := f.Version()
	f.Meta.StopSuspensions = nil
	v, err := AthensVersions(dir, f, f.Version(), false)
	if err != nil || !v.Matches(closed) || !v.Closed(closed)["S2"] {
		t.Fatal("lost archived closure", err)
	}
	f.Meta.StopSuspensions = map[string]bool{"S2": true}
	f.Meta.ETag = "different"
	check(false)
	f.Meta.ETag = "one"
	f.Shapes[0].Points[1][0] += 0.001
	check(false)
	if !bytes.Equal(data, journalBytes(t, path)) {
		t.Fatal("offline replay changed journal")
	}
	collision := observationLine(t, f)
	setJournal(t, path, append(data, collision...))
	check(false)
}
