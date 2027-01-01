package server

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/gtfs"
	"github.com/angelospk/athens-transit-rt/internal/gtfs/gtfstest"
	"github.com/angelospk/athens-transit-rt/internal/meta"
	"github.com/angelospk/athens-transit-rt/internal/model"
	"github.com/angelospk/athens-transit-rt/internal/rail"
	"github.com/angelospk/athens-transit-rt/internal/sched"
	"github.com/angelospk/athens-transit-rt/internal/telematics"
)

// writeV2's cache headers for each Source state: only warming_up and down make a response
// incomplete (5 s, no ETag); indicative is a steady state and is cached like ok.
func TestV2CacheHeadersByState(t *testing.T) {
	for _, c := range []struct {
		state  string
		maxAge int
		etag   bool
	}{
		{model.OK, 3600, true},
		{model.Stale, 3600, true},
		{model.Indicative, 3600, true},
		{model.WarmingUp, 5, false},
		{model.Down, 5, false},
	} {
		src := []model.SourceState{{ID: "oasa", State: model.OK}, {ID: "stasy", State: c.state}}
		rec := httptest.NewRecorder()
		writeV2(rec, httptest.NewRequest("GET", "/v2/lines", nil), v2ListMaxAge, src, map[string]any{"sources": src})
		res := rec.Result()
		if got := maxAge(t, res); got != c.maxAge || (res.Header.Get("ETag") != "") != c.etag {
			t.Errorf("%s: max-age %d, ETag %q", c.state, got, res.Header.Get("ETag"))
		}
	}
	// Below a minute no ETag, whatever the state.
	rec := httptest.NewRecorder()
	writeV2(rec, httptest.NewRequest("GET", "/v2/runs/x", nil), v2RunMaxAge, []model.SourceState{{State: model.OK}}, 1)
	if res := rec.Result(); maxAge(t, res) != v2RunMaxAge || res.Header.Get("ETag") != "" {
		t.Errorf("run: max-age %d, ETag %q", maxAge(t, res), res.Header.Get("ETag"))
	}
}

// An expired static GTFS (oasa indicative), the state production can stay in for weeks, keeps
// the hour-long cache and the ETag on every list endpoint, and the long snapshot life.
func TestV2ExpiredGTFSIsCachedLong(t *testing.T) {
	after := time.Date(2026, 10, 12, 10, 20, 0, 0, gtfs.Athens) // a Monday; the feed ends 2026-10-06
	a := oasaOnly(newApp(t, after))
	poll(a, after)
	var ls v2Lines
	if _, ma := v2get(t, a, "/v2/lines", &ls); stateOf(ls.Sources, "oasa") != model.Indicative || ma != v2ListMaxAge {
		t.Fatalf("max-age %d %s", ma, asJSON(ls.Sources))
	}
	for _, p := range []string{"/v2/lines", "/v2/stops", "/v2/lines/" + esc("oasa:L")} {
		res, _ := get(t, a, p)
		if maxAge(t, res) != v2ListMaxAge || res.Header.Get("ETag") == "" {
			t.Errorf("%s: max-age %d, ETag %q", p, maxAge(t, res), res.Header.Get("ETag"))
		}
	}
	if _, ma := v2get(t, a, "/v2/vehicles", nil); ma <= v2IncompleteAge {
		t.Errorf("/v2/vehicles max-age %d: the snapshot is rebuilt every 5 s", ma)
	}
}

// /v2/stops is built once: the same strong ETag across requests while the stops and the
// Source states stay the same (an ok Source's updated_at moving does not count), 304 on a
// match, the gzipped bytes decoding to the plain ones, and a new body when a state changes.
func TestV2StopsPrebuilt(t *testing.T) {
	now := monday1020
	a := oasaOnly(newAppWith(t, sched.DefaultConfig(), func() time.Time { return now }))
	poll(a, now)

	plain, body := do(a, "GET", "/v2/stops", nil)
	gz, zbody := do(a, "GET", "/v2/stops", map[string]string{"Accept-Encoding": "gzip"})
	etag := plain.Header.Get("ETag")
	if etag == "" || strings.HasPrefix(etag, "W/") || maxAge(t, plain) != v2ListMaxAge {
		t.Fatalf("ETag %q max-age %d", etag, maxAge(t, plain))
	}
	if gz.Header.Get("Content-Encoding") != "gzip" || gz.Header.Get("ETag") == etag {
		t.Fatalf("gzip: %q %q", gz.Header.Get("Content-Encoding"), gz.Header.Get("ETag"))
	}
	zr, err := gzip.NewReader(bytes.NewReader(zbody))
	if err != nil {
		t.Fatal(err)
	}
	if unz, _ := io.ReadAll(zr); !bytes.Equal(unz, body) {
		t.Fatal("gzipped body differs from the plain one")
	}
	if !strings.Contains(string(body), `"oasa:S3"`) {
		t.Fatalf("index without its stops: %.200s", body)
	}

	now = now.Add(30 * time.Second)
	poll(a, now) // oasa's updated_at moves; the index does not
	if r, _ := do(a, "GET", "/v2/stops", nil); r.Header.Get("ETag") != etag {
		t.Fatalf("ETag changed with updated_at: %q", r.Header.Get("ETag"))
	}
	if r, _ := do(a, "GET", "/v2/stops", map[string]string{"If-None-Match": etag}); r.StatusCode != 304 {
		t.Fatalf("If-None-Match: %d", r.StatusCode)
	}

	now = now.Add(10 * time.Minute) // no poll for 10 min: oasa stale
	r, b := do(a, "GET", "/v2/stops", nil)
	if r.Header.Get("ETag") == etag || !strings.Contains(string(b), `"stale"`) {
		t.Fatalf("state change kept the old body: %q %.300s", r.Header.Get("ETag"), b)
	}
}

// With an expired GTFS (oasa indicative), oasa's updated_at moves on every poll; the stop index
// does not, so /v2/stops keeps its ETag across polls and answers 304.
func TestV2StopsPrebuiltOnExpiredGTFS(t *testing.T) {
	now := time.Date(2026, 10, 12, 10, 20, 0, 0, gtfs.Athens) // a Monday; the feed ends 2026-10-06
	a := oasaOnly(newAppWith(t, sched.DefaultConfig(), func() time.Time { return now }))
	poll(a, now)
	var ls v2Lines
	if v2get(t, a, "/v2/lines", &ls); stateOf(ls.Sources, "oasa") != model.Indicative {
		t.Fatalf("oasa %s", asJSON(ls.Sources))
	}
	r1, _ := do(a, "GET", "/v2/stops", nil)
	etag := r1.Header.Get("ETag")
	now = now.Add(30 * time.Second)
	poll(a, now) // a new publish: oasa's updated_at moves
	if v2get(t, a, "/v2/lines", &ls); stateOf(ls.Sources, "oasa") != model.Indicative {
		t.Fatalf("oasa after the second poll %s", asJSON(ls.Sources))
	}
	r2, _ := do(a, "GET", "/v2/stops", map[string]string{"If-None-Match": etag})
	if etag == "" || r2.StatusCode != 304 || r2.Header.Get("ETag") != etag {
		t.Fatalf("ETag %q then %d %q", etag, r2.StatusCode, r2.Header.Get("ETag"))
	}
}

type stubStopsAdapter struct {
	ns         string
	state      model.SourceState
	stops      []model.Stop
	stopsErr   error
	stopsCalls atomic.Int64
}

func (s *stubStopsAdapter) Namespace() string                    { return s.ns }
func (s *stubStopsAdapter) State(time.Time) model.SourceState    { return s.state }
func (s *stubStopsAdapter) Resolve(_ Kind, id string) string     { return id }
func (s *stubStopsAdapter) Lines() ([]model.Line, error)         { return nil, nil }
func (s *stubStopsAdapter) LineInfo(string) (*model.Line, error) { return nil, errUnknown }
func (s *stubStopsAdapter) Line(string) (*LineDetail, error)     { return nil, errUnknown }
func (s *stubStopsAdapter) Stop(string) (*model.Stop, error)     { return nil, errUnknown }
func (s *stubStopsAdapter) Arrivals(context.Context, string, time.Time) ([]model.Arrival, error) {
	return nil, errUnknown
}
func (s *stubStopsAdapter) LineVehicles(string, time.Time) (*LineVehicles, error) {
	return nil, errUnknown
}
func (s *stubStopsAdapter) Vehicles(time.Time) ([]model.Vehicle, error) { return nil, nil }
func (s *stubStopsAdapter) Run(string, time.Time) (*model.Run, error)   { return nil, errUnknown }
func (s *stubStopsAdapter) Stops() ([]model.Stop, error) {
	s.stopsCalls.Add(1)
	if s.stopsErr != nil {
		return nil, s.stopsErr
	}
	return s.stops, nil
}

type stubVersionedStopsAdapter struct {
	stubStopsAdapter
	version any
}

func (s *stubVersionedStopsAdapter) stopsVersion() any { return s.version }

// Warm 200 and 304 /v2/stops hits must skip Stops() reconstruction when all adapters implement
// stopsVersioner; feed version changes (including nil -> loaded) and state changes invalidate.
func TestV2StopsVersionedCache(t *testing.T) {
	ad := &stubVersionedStopsAdapter{
		stubStopsAdapter: stubStopsAdapter{
			ns:       "stub",
			state:    model.SourceState{ID: "stub", State: model.WarmingUp},
			stopsErr: errWarming,
		},
		version: (*world)(nil),
	}
	a := &App{
		now:      func() time.Time { return monday1020 },
		adapters: []Adapter{ad},
	}

	// 1. Initial warming-up request builds once.
	res, body := do(a, "GET", "/v2/stops", nil)
	if res.StatusCode != 200 || maxAge(t, res) != v2IncompleteAge || res.Header.Get("ETag") != "" {
		t.Fatalf("warming: status %d max-age %d ETag %q", res.StatusCode, maxAge(t, res), res.Header.Get("ETag"))
	}
	if ad.stopsCalls.Load() != 1 {
		t.Fatalf("warming calls = %d, want 1", ad.stopsCalls.Load())
	}
	if strings.Contains(string(body), `"stub:S1"`) {
		t.Fatalf("unexpected stop while warming: %s", body)
	}

	// 2. Repeated warming-up request with same nil version hits cache.
	do(a, "GET", "/v2/stops", nil)
	if ad.stopsCalls.Load() != 1 {
		t.Fatalf("second warming calls = %d, want 1", ad.stopsCalls.Load())
	}

	// 3. First feed loads (nil -> version 1) and state becomes ok: cache invalidates.
	ad.version = 1
	ad.stopsErr = nil
	ad.stops = []model.Stop{{ID: "stub:S1", Name: "One", Lat: 37.98, Lon: 23.72, Modes: []string{model.Bus}, Lines: []string{"stub:L1"}, Source: "stub"}}
	ad.state = model.SourceState{ID: "stub", State: model.OK, UpdatedAt: model.Ptr(int64(1000))}

	res, body = do(a, "GET", "/v2/stops", nil)
	etag := res.Header.Get("ETag")
	if res.StatusCode != 200 || etag == "" || !strings.Contains(string(body), `"stub:S1"`) {
		t.Fatalf("loaded: status %d ETag %q body %.200s", res.StatusCode, etag, body)
	}
	if ad.stopsCalls.Load() != 2 {
		t.Fatalf("after load calls = %d, want 2", ad.stopsCalls.Load())
	}

	// 4. Warm 200 and 304 hits skip Stops() even as ok UpdatedAt moves.
	ad.state.UpdatedAt = model.Ptr(int64(1030))
	if r, _ := do(a, "GET", "/v2/stops", nil); r.StatusCode != 200 || r.Header.Get("ETag") != etag {
		t.Fatalf("warm 200: status %d ETag %q want %q", r.StatusCode, r.Header.Get("ETag"), etag)
	}
	if r, _ := do(a, "GET", "/v2/stops", map[string]string{"If-None-Match": etag}); r.StatusCode != 304 {
		t.Fatalf("warm 304: status %d", r.StatusCode)
	}
	if ad.stopsCalls.Load() != 2 {
		t.Fatalf("warm hits calls = %d, want 2", ad.stopsCalls.Load())
	}

	// 5. Feed version change invalidates cache.
	ad.version = 2
	ad.stops = append(ad.stops, model.Stop{ID: "stub:S2", Name: "Two", Lat: 37.99, Lon: 23.73, Modes: []string{model.Bus}, Lines: []string{"stub:L1"}, Source: "stub"})
	res, body = do(a, "GET", "/v2/stops", nil)
	etag2 := res.Header.Get("ETag")
	if etag2 == etag || !strings.Contains(string(body), `"stub:S2"`) {
		t.Fatalf("version change: ETag %q (old %q) body %.200s", etag2, etag, body)
	}
	if ad.stopsCalls.Load() != 3 {
		t.Fatalf("after version change calls = %d, want 3", ad.stopsCalls.Load())
	}

	// 6. State change to stale invalidates cache, and stale UpdatedAt changes invalidate too.
	ad.state = model.SourceState{ID: "stub", State: model.Stale, UpdatedAt: model.Ptr(int64(2000))}
	res, body = do(a, "GET", "/v2/stops", nil)
	etagStale1 := res.Header.Get("ETag")
	if etagStale1 == etag2 || !strings.Contains(string(body), `"stale"`) {
		t.Fatalf("stale change: ETag %q body %.200s", etagStale1, body)
	}
	if ad.stopsCalls.Load() != 4 {
		t.Fatalf("after stale calls = %d, want 4", ad.stopsCalls.Load())
	}

	ad.state = model.SourceState{ID: "stub", State: model.Stale, UpdatedAt: model.Ptr(int64(2060))}
	res, _ = do(a, "GET", "/v2/stops", nil)
	if res.Header.Get("ETag") == etagStale1 {
		t.Fatalf("stale UpdatedAt change kept ETag %q", etagStale1)
	}
	if ad.stopsCalls.Load() != 5 {
		t.Fatalf("after stale UpdatedAt change calls = %d, want 5", ad.stopsCalls.Load())
	}
}

// Adapters that do not implement stopsVersioner fall back to hashing marshaled stops so
// dynamic test mocks never serve stale data.
func TestV2StopsUnversionedFallback(t *testing.T) {
	ad := &stubStopsAdapter{
		ns:    "dyn",
		state: model.SourceState{ID: "dyn", State: model.OK, UpdatedAt: model.Ptr(int64(1000))},
		stops: []model.Stop{{ID: "dyn:S1", Name: "One", Lat: 37.98, Lon: 23.72, Modes: []string{model.Bus}, Lines: []string{"dyn:L1"}, Source: "dyn"}},
	}
	a := &App{
		now:      func() time.Time { return monday1020 },
		adapters: []Adapter{ad},
	}

	r1, b1 := do(a, "GET", "/v2/stops", nil)
	if !strings.Contains(string(b1), `"dyn:S1"`) {
		t.Fatalf("initial body: %s", b1)
	}
	ad.stops = append(ad.stops, model.Stop{ID: "dyn:S2", Name: "Two", Lat: 37.99, Lon: 23.73, Modes: []string{model.Bus}, Lines: []string{"dyn:L1"}, Source: "dyn"})
	r2, b2 := do(a, "GET", "/v2/stops", nil)
	if r2.Header.Get("ETag") == r1.Header.Get("ETag") || !strings.Contains(string(b2), `"dyn:S2"`) {
		t.Fatalf("unversioned adapter served stale body: ETag %q vs %q, body %.200s", r2.Header.Get("ETag"), r1.Header.Get("ETag"), b2)
	}
}

func TestV2StopsAdaptersImplementVersioner(t *testing.T) {
	a := &App{stasy: &rail.STASYStore{}}
	oasa := &oasaAdapter{a: a}
	stasy := &stasyAdapter{a: a}
	pro := &proastiakosAdapter{a: a}

	for _, ad := range []Adapter{oasa, stasy, pro} {
		if _, ok := ad.(stopsVersioner); !ok {
			t.Fatalf("%T does not implement stopsVersioner", ad)
		}
	}

	vNil := oasa.stopsVersion()
	a.w = &world{}
	vLoaded := oasa.stopsVersion()
	if vNil == vLoaded {
		t.Fatalf("oasaAdapter stopsVersion did not change on feed load: %#v", vLoaded)
	}
	if pro.stopsVersion() == nil {
		t.Fatal("proastiakosAdapter stopsVersion is nil")
	}
}

func BenchmarkHandleV2StopsCacheHit(b *testing.B) {
	const numStops = 9000
	now := monday1020
	stops := make([]gtfs.Stop, numStops)
	stopLines := make(map[int32][]string, numStops)
	modes := map[string]string{
		"040": model.Bus,
		"140": model.Bus,
		"2":   model.Trolley,
	}
	for i := range numStops {
		id := fmt.Sprintf("%06d", i+1)
		stops[i] = gtfs.Stop{
			ID:   id,
			Name: fmt.Sprintf("STOP %d", i+1),
			Code: id,
			Lat:  37.95 + float64(i%100)*0.0005,
			Lon:  23.70 + float64(i/100)*0.0005,
		}
		stopLines[int32(i)] = []string{"040", "140", "2"}
	}
	w := &world{
		feed:      &gtfs.Feed{Stops: stops},
		stopLines: stopLines,
		modes:     modes,
	}
	w.modesOnce.Do(func() {})

	a := &App{
		now:         func() time.Time { return now },
		sched:       sched.New(sched.DefaultConfig(), nil, nil, nil),
		pacer:       telematics.NewPacer(1),
		w:           w,
		lastOK:      now,
		lastPublish: now,
	}
	a.adapters = []Adapter{&oasaAdapter{a: a}}

	// Prime the cache and capture the strong ETag.
	reqWarm := httptest.NewRequest(http.MethodGet, "/v2/stops", nil)
	recWarm := httptest.NewRecorder()
	a.handleV2Stops(recWarm, reqWarm)
	if recWarm.Code != http.StatusOK {
		b.Fatalf("warmup status %d", recWarm.Code)
	}
	etag := recWarm.Header().Get("ETag")
	if etag == "" {
		b.Fatal("warmup response missing ETag")
	}

	b.Run("200", func(b *testing.B) {
		req := httptest.NewRequest(http.MethodGet, "/v2/stops", nil)
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			rec := httptest.NewRecorder()
			a.handleV2Stops(rec, req)
			if rec.Code != http.StatusOK {
				b.Fatalf("status %d", rec.Code)
			}
		}
	})

	b.Run("304", func(b *testing.B) {
		req := httptest.NewRequest(http.MethodGet, "/v2/stops", nil)
		req.Header.Set("If-None-Match", etag)
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			rec := httptest.NewRecorder()
			a.handleV2Stops(rec, req)
			if rec.Code != http.StatusNotModified {
				b.Fatalf("status %d", rec.Code)
			}
		}
	})
}

// /v2/lines is built once: the same strong ETag across requests while the lines and the
// Source states stay the same (an ok Source's updated_at moving does not count), 304 on a
// match, the gzipped bytes decoding to the plain ones, and a new body when metadata or state changes.
func TestV2LinesPrebuilt(t *testing.T) {
	now := monday1020
	a := oasaOnly(newAppWith(t, sched.DefaultConfig(), func() time.Time { return now }))
	poll(a, now)

	plain, body := do(a, "GET", "/v2/lines", nil)
	gz, zbody := do(a, "GET", "/v2/lines", map[string]string{"Accept-Encoding": "gzip"})
	etag := plain.Header.Get("ETag")
	if etag == "" || strings.HasPrefix(etag, "W/") || maxAge(t, plain) != v2ListMaxAge {
		t.Fatalf("ETag %q max-age %d", etag, maxAge(t, plain))
	}
	if gz.Header.Get("Content-Encoding") != "gzip" || gz.Header.Get("ETag") == etag {
		t.Fatalf("gzip: %q %q", gz.Header.Get("Content-Encoding"), gz.Header.Get("ETag"))
	}
	zr, err := gzip.NewReader(bytes.NewReader(zbody))
	if err != nil {
		t.Fatal(err)
	}
	if unz, _ := io.ReadAll(zr); !bytes.Equal(unz, body) {
		t.Fatal("gzipped body differs from the plain one")
	}
	if !strings.Contains(string(body), `"oasa:L"`) {
		t.Fatalf("lines without oasa:L: %.200s", body)
	}

	now = now.Add(30 * time.Second)
	poll(a, now) // oasa's updated_at moves; the line catalog does not
	if r, _ := do(a, "GET", "/v2/lines", nil); r.Header.Get("ETag") != etag {
		t.Fatalf("ETag changed with updated_at: %q", r.Header.Get("ETag"))
	}
	if r, _ := do(a, "GET", "/v2/lines", map[string]string{"If-None-Match": etag}); r.StatusCode != 304 {
		t.Fatalf("If-None-Match: %d", r.StatusCode)
	}

	// Metadata update invalidates /v2/lines and surfaces the English name.
	api := &stubMetaAPI{lines: []telematics.Line{
		{LineCode: "1", LineID: "L", LineDescr: "WEST - EAST", LineDescrEng: "WEST - EAST EN"},
	}}
	var q []func(context.Context) error
	a.meta = meta.Open("", api, func(fn func(context.Context) error) { q = append(q, fn) }, nil)
	a.meta.Refresh()
	for len(q) > 0 {
		fn := q[0]
		q = q[1:]
		_ = fn(context.Background())
	}
	rMeta, bMeta := do(a, "GET", "/v2/lines", nil)
	if rMeta.Header.Get("ETag") == etag || !strings.Contains(string(bMeta), `"WEST - EAST EN"`) {
		t.Fatalf("meta update kept old body: ETag %q %.300s", rMeta.Header.Get("ETag"), bMeta)
	}
	etagMeta := rMeta.Header.Get("ETag")

	now = now.Add(10 * time.Minute) // no poll for 10 min: oasa stale
	r, b := do(a, "GET", "/v2/lines", nil)
	if r.Header.Get("ETag") == etagMeta || !strings.Contains(string(b), `"stale"`) {
		t.Fatalf("state change kept the old body: %q %.300s", r.Header.Get("ETag"), b)
	}
}

// With an expired GTFS (oasa indicative), oasa's updated_at moves on every poll; the line
// catalog does not, so /v2/lines keeps its ETag across polls and answers 304.
func TestV2LinesPrebuiltOnExpiredGTFS(t *testing.T) {
	now := time.Date(2026, 10, 12, 10, 20, 0, 0, gtfs.Athens) // a Monday; the feed ends 2026-10-06
	a := oasaOnly(newAppWith(t, sched.DefaultConfig(), func() time.Time { return now }))
	poll(a, now)
	r1, _ := do(a, "GET", "/v2/lines", nil)
	etag := r1.Header.Get("ETag")
	now = now.Add(30 * time.Second)
	poll(a, now)
	r2, _ := do(a, "GET", "/v2/lines", map[string]string{"If-None-Match": etag})
	if etag == "" || r2.StatusCode != 304 || r2.Header.Get("ETag") != etag {
		t.Fatalf("ETag %q then %d %q", etag, r2.StatusCode, r2.Header.Get("ETag"))
	}
}

type stubLinesAdapter struct {
	stubStopsAdapter
	lines      []model.Line
	linesErr   error
	linesCalls atomic.Int64
}

func (s *stubLinesAdapter) Lines() ([]model.Line, error) {
	s.linesCalls.Add(1)
	if s.linesErr != nil {
		return nil, s.linesErr
	}
	return s.lines, nil
}

type stubVersionedLinesAdapter struct {
	stubLinesAdapter
	version any
}

func (s *stubVersionedLinesAdapter) linesVersion() any { return s.version }

func TestV2LinesVersionedCache(t *testing.T) {
	ad := &stubVersionedLinesAdapter{
		stubLinesAdapter: stubLinesAdapter{
			stubStopsAdapter: stubStopsAdapter{
				ns:    "stub",
				state: model.SourceState{ID: "stub", State: model.WarmingUp},
			},
			linesErr: errWarming,
		},
		version: (*world)(nil),
	}
	a := &App{
		now:      func() time.Time { return monday1020 },
		adapters: []Adapter{ad},
	}

	// 1. Initial warming-up request builds once with incomplete cache headers.
	res, body := do(a, "GET", "/v2/lines", nil)
	if res.StatusCode != 200 || maxAge(t, res) != v2IncompleteAge || res.Header.Get("ETag") != "" {
		t.Fatalf("warming: status %d max-age %d ETag %q", res.StatusCode, maxAge(t, res), res.Header.Get("ETag"))
	}
	if ad.linesCalls.Load() != 1 || strings.Contains(string(body), `"stub:L1"`) {
		t.Fatalf("warming calls=%d body=%s", ad.linesCalls.Load(), body)
	}

	// 2. Repeated warming-up request hits cache.
	do(a, "GET", "/v2/lines", nil)
	if ad.linesCalls.Load() != 1 {
		t.Fatalf("second warming calls = %d, want 1", ad.linesCalls.Load())
	}

	// 3. Feed loads (nil -> version 1) and state becomes ok: cache invalidates.
	ad.version = 1
	ad.linesErr = nil
	ad.lines = []model.Line{{ID: "stub:L1", Mode: model.Bus, Name: "One", Color: "#111111", TextColor: "#ffffff", Source: "stub"}}
	ad.state = model.SourceState{ID: "stub", State: model.OK, UpdatedAt: model.Ptr(int64(1000))}

	res, body = do(a, "GET", "/v2/lines", nil)
	etag := res.Header.Get("ETag")
	if res.StatusCode != 200 || etag == "" || !strings.Contains(string(body), `"stub:L1"`) {
		t.Fatalf("loaded: status %d ETag %q body %.200s", res.StatusCode, etag, body)
	}
	if ad.linesCalls.Load() != 2 {
		t.Fatalf("after load calls = %d, want 2", ad.linesCalls.Load())
	}

	// 4. Warm 200 and 304 hits skip Lines() even as ok UpdatedAt moves.
	ad.state.UpdatedAt = model.Ptr(int64(1030))
	if r, _ := do(a, "GET", "/v2/lines", nil); r.StatusCode != 200 || r.Header.Get("ETag") != etag {
		t.Fatalf("warm 200: status %d ETag %q want %q", r.StatusCode, r.Header.Get("ETag"), etag)
	}
	if r, _ := do(a, "GET", "/v2/lines", map[string]string{"If-None-Match": etag}); r.StatusCode != 304 {
		t.Fatalf("warm 304: status %d", r.StatusCode)
	}
	if ad.linesCalls.Load() != 2 {
		t.Fatalf("warm hits calls = %d, want 2", ad.linesCalls.Load())
	}

	// 5. Version change invalidates cache.
	ad.version = 2
	ad.lines = append(ad.lines, model.Line{ID: "stub:L2", Mode: model.Bus, Name: "Two", Color: "#222222", TextColor: "#ffffff", Source: "stub"})
	res, body = do(a, "GET", "/v2/lines", nil)
	etag2 := res.Header.Get("ETag")
	if etag2 == etag || !strings.Contains(string(body), `"stub:L2"`) {
		t.Fatalf("version change: ETag %q (old %q) body %.200s", etag2, etag, body)
	}
	if ad.linesCalls.Load() != 3 {
		t.Fatalf("after version change calls = %d, want 3", ad.linesCalls.Load())
	}

	// 6. State change to stale and stale UpdatedAt changes invalidate cache.
	ad.state = model.SourceState{ID: "stub", State: model.Stale, UpdatedAt: model.Ptr(int64(2000))}
	res, body = do(a, "GET", "/v2/lines", nil)
	etagStale1 := res.Header.Get("ETag")
	if etagStale1 == etag2 || !strings.Contains(string(body), `"stale"`) {
		t.Fatalf("stale change: ETag %q body %.200s", etagStale1, body)
	}
	if ad.linesCalls.Load() != 4 {
		t.Fatalf("after stale calls = %d, want 4", ad.linesCalls.Load())
	}

	ad.state = model.SourceState{ID: "stub", State: model.Stale, UpdatedAt: model.Ptr(int64(2060))}
	res, _ = do(a, "GET", "/v2/lines", nil)
	if res.Header.Get("ETag") == etagStale1 {
		t.Fatalf("stale UpdatedAt change kept ETag %q", etagStale1)
	}
	if ad.linesCalls.Load() != 5 {
		t.Fatalf("after stale UpdatedAt change calls = %d, want 5", ad.linesCalls.Load())
	}
}

func TestV2LinesUnversionedFallback(t *testing.T) {
	ad := &stubLinesAdapter{
		stubStopsAdapter: stubStopsAdapter{
			ns:    "dyn",
			state: model.SourceState{ID: "dyn", State: model.OK, UpdatedAt: model.Ptr(int64(1000))},
		},
		lines: []model.Line{{ID: "dyn:L1", Mode: model.Bus, Name: "One", Color: "#111111", TextColor: "#ffffff", Source: "dyn"}},
	}
	a := &App{
		now:      func() time.Time { return monday1020 },
		adapters: []Adapter{ad},
	}

	r1, b1 := do(a, "GET", "/v2/lines", nil)
	if !strings.Contains(string(b1), `"dyn:L1"`) {
		t.Fatalf("initial body: %s", b1)
	}
	ad.lines = append(ad.lines, model.Line{ID: "dyn:L2", Mode: model.Bus, Name: "Two", Color: "#222222", TextColor: "#ffffff", Source: "dyn"})
	r2, b2 := do(a, "GET", "/v2/lines", nil)
	if r2.Header.Get("ETag") == r1.Header.Get("ETag") || !strings.Contains(string(b2), `"dyn:L2"`) {
		t.Fatalf("unversioned adapter served stale body: ETag %q vs %q, body %.200s", r2.Header.Get("ETag"), r1.Header.Get("ETag"), b2)
	}
}

func TestV2LinesAdaptersImplementVersioner(t *testing.T) {
	a := &App{stasy: &rail.STASYStore{}}
	oasa := &oasaAdapter{a: a}
	stasy := &stasyAdapter{a: a}
	pro := &proastiakosAdapter{a: a}

	for _, ad := range []Adapter{oasa, stasy, pro} {
		if _, ok := ad.(linesVersioner); !ok {
			t.Fatalf("%T does not implement linesVersioner", ad)
		}
	}

	// Safe when a.w and a.meta are nil.
	vNil := oasa.linesVersion()
	a.w = &world{}
	vLoaded := oasa.linesVersion()
	if vNil == vLoaded {
		t.Fatalf("oasaAdapter linesVersion did not change on feed load: %#v", vLoaded)
	}

	api := &stubMetaAPI{lines: []telematics.Line{{LineCode: "1", LineID: "L", LineDescr: "A", LineDescrEng: "A EN"}}}
	var q []func(context.Context) error
	a.meta = meta.Open("", api, func(fn func(context.Context) error) { q = append(q, fn) }, nil)
	vMeta0 := oasa.linesVersion()
	if vMeta0 == vLoaded {
		t.Fatalf("oasaAdapter linesVersion did not change when meta attached: %#v", vMeta0)
	}
	a.meta.Refresh()
	for len(q) > 0 {
		fn := q[0]
		q = q[1:]
		_ = fn(context.Background())
	}
	if vMeta1 := oasa.linesVersion(); vMeta1 == vMeta0 {
		t.Fatalf("oasaAdapter linesVersion did not change after meta refresh: %#v", vMeta1)
	}
	if pro.linesVersion() == nil {
		t.Fatal("proastiakosAdapter linesVersion is nil")
	}
}

func benchLinesApp(b *testing.B, numLines, tripsPerLine int) *App {
	b.Helper()
	var routes, trips, st strings.Builder
	routes.WriteString("route_id,route_short_name,route_long_name,route_type,route_color,route_text_color\n")
	trips.WriteString("route_id,service_id,trip_id,trip_headsign,direction_id,shape_id\n")
	st.WriteString("trip_id,arrival_time,departure_time,stop_id,stop_sequence\n")
	tel := make([]telematics.Line, 0, numLines)
	for i := range numLines {
		lid := fmt.Sprintf("L%03d", i)
		rid := fmt.Sprintf("R%03d", i)
		greek := fmt.Sprintf("ΓΡΑΜΜΗ %03d", i)
		fmt.Fprintf(&routes, "%s,%s,%s,3,153CE0,FFFFFF\n", rid, lid, greek)
		tel = append(tel, telematics.Line{
			LineCode:     fmt.Sprintf("%d", 1000+i),
			LineID:       lid,
			LineDescr:    greek,
			LineDescrEng: fmt.Sprintf("LINE %03d", i),
		})
		for k := range tripsPerLine {
			tid := fmt.Sprintf("T%03d_%03d", i, k)
			fmt.Fprintf(&trips, "%s,day_1,%s,HEAD,0,SH\n", rid, tid)
			fmt.Fprintf(&st, "%s,10:00:00,10:00:00,S0,1\n", tid)
		}
	}
	files := map[string]string{
		"stops.txt":      "stop_id,stop_code,stop_name,stop_lat,stop_lon\nS0,10000,STOP 0,37.98,23.70\n",
		"routes.txt":     routes.String(),
		"trips.txt":      trips.String(),
		"stop_times.txt": st.String(),
		"shapes.txt":     "shape_id,shape_pt_lat,shape_pt_lon,shape_pt_sequence\nSH,37.98,23.70,1\n",
		"calendar.txt":   "service_id,monday,tuesday,wednesday,thursday,friday,saturday,sunday,start_date,end_date\nday_1,1,0,0,0,0,0,0,20260706,20261006\n",
	}
	f, err := gtfs.LoadZip(gtfstest.Zip(b, files), gtfs.LoadOptions{})
	if err != nil {
		b.Fatal(err)
	}
	now := monday1020
	api := &stubMetaAPI{lines: tel}
	var q []func(context.Context) error
	ms := meta.Open("", api, func(fn func(context.Context) error) { q = append(q, fn) }, nil)
	ms.Refresh()
	for len(q) > 0 {
		fn := q[0]
		q = q[1:]
		_ = fn(context.Background())
	}
	a := &App{
		now:         func() time.Time { return now },
		sched:       sched.New(sched.DefaultConfig(), nil, nil, nil),
		pacer:       telematics.NewPacer(1),
		meta:        ms,
		w:           &world{feed: f},
		lastOK:      now,
		lastPublish: now,
	}
	a.adapters = []Adapter{&oasaAdapter{a: a}}
	return a
}

func BenchmarkHandleV2Lines(b *testing.B) {
	a := benchLinesApp(b, 300, 120) // 300 lines, 36,000 trips

	reqWarm := httptest.NewRequest(http.MethodGet, "/v2/lines", nil)
	recWarm := httptest.NewRecorder()
	a.handleV2Lines(recWarm, reqWarm)
	if recWarm.Code != http.StatusOK {
		b.Fatalf("warmup status %d", recWarm.Code)
	}
	etag := recWarm.Header().Get("ETag")
	if etag == "" {
		b.Fatal("warmup response missing ETag")
	}

	b.Run("Hit200", func(b *testing.B) {
		req := httptest.NewRequest(http.MethodGet, "/v2/lines", nil)
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			rec := httptest.NewRecorder()
			a.handleV2Lines(rec, req)
			if rec.Code != http.StatusOK {
				b.Fatalf("status %d", rec.Code)
			}
		}
	})

	b.Run("Hit304", func(b *testing.B) {
		req := httptest.NewRequest(http.MethodGet, "/v2/lines", nil)
		req.Header.Set("If-None-Match", etag)
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			rec := httptest.NewRecorder()
			a.handleV2Lines(rec, req)
			if rec.Code != http.StatusNotModified {
				b.Fatalf("status %d", rec.Code)
			}
		}
	})

	b.Run("ColdBuild", func(b *testing.B) {
		req := httptest.NewRequest(http.MethodGet, "/v2/lines", nil)
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			a.v2Lines = nil
			rec := httptest.NewRecorder()
			a.handleV2Lines(rec, req)
			if rec.Code != http.StatusOK {
				b.Fatalf("status %d", rec.Code)
			}
		}
	})
}

func BenchmarkHandleStaticLines(b *testing.B) {
	a := benchLinesApp(b, 300, 120) // 300 lines, 36,000 trips

	reqWarm := httptest.NewRequest(http.MethodGet, "/static/v1/lines.json", nil)
	recWarm := httptest.NewRecorder()
	a.handleStaticLines(recWarm, reqWarm)
	if recWarm.Code != http.StatusOK {
		b.Fatalf("warmup status %d", recWarm.Code)
	}

	b.Run("Hit", func(b *testing.B) {
		req := httptest.NewRequest(http.MethodGet, "/static/v1/lines.json", nil)
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			rec := httptest.NewRecorder()
			a.handleStaticLines(rec, req)
			if rec.Code != http.StatusOK {
				b.Fatalf("status %d", rec.Code)
			}
		}
	})

	b.Run("ColdBuild", func(b *testing.B) {
		req := httptest.NewRequest(http.MethodGet, "/static/v1/lines.json", nil)
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			a.staticLines = nil
			rec := httptest.NewRecorder()
			a.handleStaticLines(rec, req)
			if rec.Code != http.StatusOK {
				b.Fatalf("status %d", rec.Code)
			}
		}
	})
}
