package server

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"testing"

	"github.com/angelospk/athens-transit-rt/internal/meta"
	"github.com/angelospk/athens-transit-rt/internal/release"
	"github.com/angelospk/athens-transit-rt/internal/staticsite"
	"github.com/angelospk/athens-transit-rt/internal/telematics"
)

func TestStaticLinesFromFeed(t *testing.T) {
	a := newApp(t, monday1020)
	res, body := get(t, a, "/static/v1/lines.json")
	if res.StatusCode != 200 {
		t.Fatalf("lines.json: %d %s", res.StatusCode, body)
	}
	var lf staticsite.LinesFile
	if err := json.Unmarshal(body, &lf); err != nil || len(lf.Lines) == 0 {
		t.Fatalf("lines.json: %v %s", err, body)
	}
	id := lf.Lines[0].ID
	res, body = get(t, a, "/static/v1/lines/"+id+".json")
	if res.StatusCode != 200 {
		t.Fatalf("line %s: %d %s", id, res.StatusCode, body)
	}
	var one staticsite.LineFile
	if err := json.Unmarshal(body, &one); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/static/v1/lines/nope.json", "/static/v1/lines/" + id} {
		if res, _ := get(t, a, p); res.StatusCode != 404 {
			t.Fatalf("%s: %d, want 404", p, res.StatusCode)
		}
	}
}

// A GTFS without feed_info (Thessaloniki's OSETH slices): lines.json names the version of the
// manifest, as /v1/status does, so a client can tell when its copy of the stops is old (#110).
func TestStaticLinesVersionFromManifest(t *testing.T) {
	a := newApp(t, monday1020)
	a.SetFeed(a.world().feed, &release.Manifest{GTFSVersion: "2026-10-27"})
	_, body := get(t, a, "/static/v1/lines.json")
	var lf staticsite.LinesFile
	if err := json.Unmarshal(body, &lf); err != nil || lf.GTFSVersion != "2026-10-27" {
		t.Fatalf("gtfs_version %q, want the manifest's: %v %s", lf.GTFSVersion, err, body[:min(len(body), 200)])
	}
}

type stubMetaAPI struct {
	lines []telematics.Line
}

func (s *stubMetaAPI) Lines(context.Context) ([]telematics.Line, error) { return s.lines, nil }
func (s *stubMetaAPI) Routes(context.Context, string) ([]telematics.Route, error) {
	return []telematics.Route{{RouteCode: "R1"}}, nil
}
func (s *stubMetaAPI) Stops(context.Context, string) ([]telematics.RouteStop, error) {
	return nil, nil
}

func TestStaticLinesCachedAndInvalidated(t *testing.T) {
	a := newApp(t, monday1020)
	api := &stubMetaAPI{lines: []telematics.Line{
		{LineCode: "1", LineID: "L", LineDescr: "WEST - EAST", LineDescrEng: "WEST - EAST EN 1"},
	}}
	var q []func(context.Context) error
	drain := func() {
		for len(q) > 0 {
			fn := q[0]
			q = q[1:]
			_ = fn(context.Background())
		}
	}
	a.meta = meta.Open("", api, func(fn func(context.Context) error) { q = append(q, fn) }, nil)
	a.meta.Refresh()
	drain()

	plain, body := do(a, "GET", "/static/v1/lines.json", nil)
	if plain.StatusCode != 200 || maxAge(t, plain) != staticMaxAge || plain.Header.Get("ETag") != "" {
		t.Fatalf("plain: status %d max-age %d ETag %q", plain.StatusCode, maxAge(t, plain), plain.Header.Get("ETag"))
	}
	gz, zbody := do(a, "GET", "/static/v1/lines.json", map[string]string{"Accept-Encoding": "gzip"})
	if gz.StatusCode != 200 || gz.Header.Get("Content-Encoding") != "gzip" || gz.Header.Get("ETag") != "" {
		t.Fatalf("gzip: status %d enc %q ETag %q", gz.StatusCode, gz.Header.Get("Content-Encoding"), gz.Header.Get("ETag"))
	}
	zr, err := gzip.NewReader(bytes.NewReader(zbody))
	if err != nil {
		t.Fatal(err)
	}
	if unz, _ := io.ReadAll(zr); !bytes.Equal(unz, body) {
		t.Fatal("gzipped /static/v1/lines.json differs from plain body")
	}
	var lf staticsite.LinesFile
	if err := json.Unmarshal(body, &lf); err != nil || len(lf.Lines) != 1 || lf.Lines[0].NameEn != "WEST - EAST EN 1" {
		t.Fatalf("initial lines.json: %v %+v", err, lf)
	}

	// Second request hits the cached body pointer.
	firstCached := a.staticLines
	_, _ = do(a, "GET", "/static/v1/lines.json", nil)
	if a.staticLines != firstCached {
		t.Fatal("warm /static/v1/lines.json rebuilt cache unexpectedly")
	}

	// SetFeed invalidates the cache.
	a.SetFeed(a.world().feed, &release.Manifest{GTFSVersion: "2026-11-01"})
	_, body2 := do(a, "GET", "/static/v1/lines.json", nil)
	if a.staticLines == firstCached {
		t.Fatal("SetFeed did not invalidate /static/v1/lines.json cache")
	}
	if err := json.Unmarshal(body2, &lf); err != nil || lf.GTFSVersion != "2026-11-01" {
		t.Fatalf("after SetFeed: %v %+v", err, lf)
	}

	// Replacing/refreshing meta invalidates the cache.
	api2 := &stubMetaAPI{lines: []telematics.Line{
		{LineCode: "1", LineID: "L", LineDescr: "WEST - EAST", LineDescrEng: "WEST - EAST EN 2"},
	}}
	a.meta = meta.Open("", api2, func(fn func(context.Context) error) { q = append(q, fn) }, nil)
	a.meta.Refresh()
	drain()
	_, body3 := do(a, "GET", "/static/v1/lines.json", nil)
	if err := json.Unmarshal(body3, &lf); err != nil || len(lf.Lines) != 1 || lf.Lines[0].NameEn != "WEST - EAST EN 2" {
		t.Fatalf("after meta update: %v %+v", err, lf)
	}
}
