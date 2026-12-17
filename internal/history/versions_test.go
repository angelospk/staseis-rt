package history

import (
	"testing"

	"github.com/angelospk/athens-transit-rt/internal/gtfs"
	"github.com/angelospk/athens-transit-rt/internal/gtfs/gtfstest"
)

func TestAthensVersionsRequireMatchingSnapshots(t *testing.T) {
	dir := t.TempDir()
	zip := gtfstest.Zip(t, gtfstest.StraightLine{Stops: 5, Trips: 2, Headway: 30, Leg: 5}.Files())
	load := func(closed bool) *gtfs.Feed {
		f, err := gtfs.LoadZip(zip, gtfs.LoadOptions{Meta: gtfs.Meta{
			LastModified: "Wed, 18 Nov 2026 10:00:00 GMT", ETag: "one", Size: 123, StopSuspensions: map[string]bool{"S2": closed},
		}})
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	versions := func(f *gtfs.Feed, record bool) Versions {
		v, err := AthensVersions(dir, f, f.Version(), record)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	open, closed := load(false), load(true)
	if versions(open, false).Matches(closed.Version()) {
		t.Fatal("unobserved alias")
	}
	versions(closed, true)
	for name, change := range map[string]func(*gtfs.Feed){
		"source":         func(f *gtfs.Feed) { f.Meta.ETag = "two" },
		"size":           func(f *gtfs.Feed) { f.Meta.Size++ },
		"missing source": func(f *gtfs.Feed) { f.Meta.Size = 0 },
		"geometry":       func(f *gtfs.Feed) { f.Shapes[0].Points[1][1] += 0.001 },
		"direction":      func(f *gtfs.Feed) { f.Trips[0].Dir = 1 },
		"route":          func(f *gtfs.Feed) { f.Routes[0].ID = "reused" },
		"trip":           func(f *gtfs.Feed) { f.Trips[0].ID = "changed" },
		"lost trip":      func(f *gtfs.Feed) { f.Trips = f.Trips[1:] },
	} {
		f := load(false)
		change(f)
		if versions(f, false).Matches(closed.Version()) {
			t.Errorf("accepted %s change", name)
		}
	}
	v := versions(open, true)
	if !v.Matches(closed.Version()) || !v.Closed(closed.Version())["S2"] {
		t.Fatal("lost proven closure")
	}
	for _, bad := range []string{"", "2026-11-18-closed-S3", "2026-11-18-closed-S2-extra", "2026-11-19", "other"} {
		if v.Matches(bad) {
			t.Errorf("accepted %q", bad)
		}
	}
	closed.Meta.ETag = "two"
	if versions(closed, true).Matches(closed.Version()) || versions(open, false).Matches(closed.Version()) {
		t.Fatal("ambiguous public stamp must stay excluded after restart")
	}
}
