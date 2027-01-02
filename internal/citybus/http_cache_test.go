package citybus

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func gunzipBody(t *testing.T, b []byte) []byte {
	t.Helper()
	gr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	defer gr.Close()
	out, err := io.ReadAll(gr)
	if err != nil {
		t.Fatalf("gunzip read: %v", err)
	}
	return out
}

func assertJSONEqual(t *testing.T, label string, a, b []byte) {
	t.Helper()
	var va, vb any
	if err := json.Unmarshal(a, &va); err != nil {
		t.Fatalf("%s: unmarshal raw JSON: %v", label, err)
	}
	if err := json.Unmarshal(b, &vb); err != nil {
		t.Fatalf("%s: unmarshal gunzipped JSON: %v", label, err)
	}
	if !reflect.DeepEqual(va, vb) {
		t.Fatalf("%s: gunzipped JSON differs from uncompressed JSON\nraw=%s\ngz=%s", label, string(a), string(b))
	}
}

func warmTestService(t *testing.T) (*Service, *City) {
	t.Helper()
	raw := lineRaw()
	a := answersOf(raw)
	a["/el/1/stops/live/D"] = liveAnswer{Vehicles: []LiveRow{{
		LineCode: "1", RouteCode: "10", Latitude: 35.3, Longitude: 25.11, DepartureMins: 2, VehicleCode: "v1",
	}}}
	c := testCity(t, &fake{answers: a}, t.TempDir())
	c.Conf.ID = "her"
	if err := c.loadStatic(context.Background(), true, priWatched); err != nil {
		t.Fatal(err)
	}
	if _, err := c.board(context.Background(), "D", priBackground); err != nil {
		t.Fatal(err)
	}
	s := serviceWith(t, c)
	return s, c
}

func TestGzipAndETag304OnCatalogsAndTiles(t *testing.T) {
	s, _ := warmTestService(t)
	tx13, ty13 := tileOf(35.3, 25.11, 13)
	tx9, ty9 := tileOf(35.3, 25.11, 9)

	preEncodedPaths := []string{
		"/her/v2/stops",
		"/her/v2/lines",
		"/her/v2/lines/her:1",
		"/her/static/v1/lines.json",
		"/her/static/v1/lines/1.json",
		fmt.Sprintf("/her/v1/vehicles/tiles/13/%d/%d", tx13, ty13),
		fmt.Sprintf("/her/v1/vehicles/tiles/9/%d/%d", tx9, ty9),
		fmt.Sprintf("/her/v1/vehicles/tiles/13/%d/%d", tx13+5, ty13+5), // empty tile
	}

	for _, path := range preEncodedPaths {
		t.Run(path, func(t *testing.T) {
			// Uncompressed GET.
			rawRec := httptest.NewRecorder()
			s.ServeHTTP(rawRec, httptest.NewRequest(http.MethodGet, path, nil))
			if rawRec.Code != http.StatusOK {
				t.Fatalf("raw status %d", rawRec.Code)
			}
			if got := rawRec.Header().Get("Content-Encoding"); got != "" {
				t.Fatalf("raw Content-Encoding = %q, want empty", got)
			}
			if got := rawRec.Header().Get("Vary"); !strings.Contains(got, "Accept-Encoding") {
				t.Fatalf("raw Vary = %q, want Accept-Encoding", got)
			}
			rawETag := rawRec.Header().Get("ETag")
			if rawETag == "" {
				t.Fatalf("raw ETag missing")
			}

			// Gzipped GET.
			gzRec := httptest.NewRecorder()
			gzReq := httptest.NewRequest(http.MethodGet, path, nil)
			gzReq.Header.Set("Accept-Encoding", "gzip")
			s.ServeHTTP(gzRec, gzReq)
			if gzRec.Code != http.StatusOK {
				t.Fatalf("gz status %d", gzRec.Code)
			}
			if got := gzRec.Header().Get("Content-Encoding"); got != "gzip" {
				t.Fatalf("gz Content-Encoding = %q, want gzip", got)
			}
			if got := gzRec.Header().Get("Vary"); !strings.Contains(got, "Accept-Encoding") {
				t.Fatalf("gz Vary = %q, want Accept-Encoding", got)
			}
			gzETag := gzRec.Header().Get("ETag")
			if gzETag == "" || gzETag == rawETag {
				t.Fatalf("gz ETag = %q (raw=%q), want distinct non-empty ETag", gzETag, rawETag)
			}
			plain := gunzipBody(t, gzRec.Body.Bytes())
			assertJSONEqual(t, path, rawRec.Body.Bytes(), plain)

			// Conditional If-None-Match (gzip ETag, raw ETag, weak prefix, wildcard) -> 304 empty body.
			for _, tc := range []struct {
				ae  string
				inm string
			}{
				{"gzip", gzETag},
				{"", rawETag},
				{"gzip", "W/" + gzETag},
				{"gzip", "*"},
			} {
				rec304 := httptest.NewRecorder()
				req304 := httptest.NewRequest(http.MethodGet, path, nil)
				if tc.ae != "" {
					req304.Header.Set("Accept-Encoding", tc.ae)
				}
				req304.Header.Set("If-None-Match", tc.inm)
				s.ServeHTTP(rec304, req304)
				if rec304.Code != http.StatusNotModified {
					t.Fatalf("If-None-Match=%q ae=%q: status %d, want 304", tc.inm, tc.ae, rec304.Code)
				}
				if rec304.Body.Len() != 0 {
					t.Fatalf("If-None-Match=%q ae=%q: 304 body len %d, want 0", tc.inm, tc.ae, rec304.Body.Len())
				}
			}

			// HEAD request must not write body bytes.
			headRec := httptest.NewRecorder()
			headReq := httptest.NewRequest(http.MethodHead, path, nil)
			headReq.Header.Set("Accept-Encoding", "gzip")
			s.ServeHTTP(headRec, headReq)
			if headRec.Code != http.StatusOK {
				t.Fatalf("HEAD status %d, want 200", headRec.Code)
			}
			if headRec.Body.Len() != 0 {
				t.Fatalf("HEAD body len %d, want 0", headRec.Body.Len())
			}
		})
	}
}

func TestGzipMiddlewareOnDynamicRoutesAndBypassOnHeadOptions(t *testing.T) {
	s, _ := warmTestService(t)

	for _, path := range []string{"/v1/cities", "/her/v1/status", "/her/v2/alerts"} {
		rawRec := httptest.NewRecorder()
		s.ServeHTTP(rawRec, httptest.NewRequest(http.MethodGet, path, nil))
		if rawRec.Code != http.StatusOK {
			t.Fatalf("%s raw status %d", path, rawRec.Code)
		}

		gzRec := httptest.NewRecorder()
		gzReq := httptest.NewRequest(http.MethodGet, path, nil)
		gzReq.Header.Set("Accept-Encoding", "gzip, deflate")
		s.ServeHTTP(gzRec, gzReq)
		if gzRec.Code != http.StatusOK {
			t.Fatalf("%s gz status %d", path, gzRec.Code)
		}
		if got := gzRec.Header().Get("Content-Encoding"); got != "gzip" {
			t.Fatalf("%s Content-Encoding = %q, want gzip", path, got)
		}
		if got := gzRec.Header().Get("Vary"); !strings.Contains(got, "Accept-Encoding") {
			t.Fatalf("%s Vary = %q, want Accept-Encoding", path, got)
		}
		assertJSONEqual(t, path, rawRec.Body.Bytes(), gunzipBody(t, gzRec.Body.Bytes()))
	}

	// OPTIONS bypasses gzip middleware.
	optRec := httptest.NewRecorder()
	optReq := httptest.NewRequest(http.MethodOptions, "/her/v2/alerts", nil)
	optReq.Header.Set("Accept-Encoding", "gzip")
	s.ServeHTTP(optRec, optReq)
	if optRec.Code != http.StatusNoContent || optRec.Header().Get("Content-Encoding") != "" || optRec.Body.Len() != 0 {
		t.Fatalf("OPTIONS: code=%d ce=%q body=%d", optRec.Code, optRec.Header().Get("Content-Encoding"), optRec.Body.Len())
	}

	// HEAD on dynamic route bypasses gzip middleware (no Content-Encoding: gzip).
	headRec := httptest.NewRecorder()
	headReq := httptest.NewRequest(http.MethodHead, "/her/v2/alerts", nil)
	headReq.Header.Set("Accept-Encoding", "gzip")
	s.ServeHTTP(headRec, headReq)
	if headRec.Code != http.StatusOK || headRec.Header().Get("Content-Encoding") != "" {
		t.Fatalf("HEAD dynamic: code=%d ce=%q", headRec.Code, headRec.Header().Get("Content-Encoding"))
	}
}

func TestWarmingUpToBoardedAndInstallInvalidation(t *testing.T) {
	raw := lineRaw()
	a := answersOf(raw)
	a["/el/1/stops/live/D"] = liveAnswer{Vehicles: []LiveRow{{
		LineCode: "1", RouteCode: "10", Latitude: 35.3, Longitude: 25.11, DepartureMins: 2, VehicleCode: "v1",
	}}}
	c := testCity(t, &fake{answers: a}, t.TempDir())
	c.Conf.ID = "her"
	s := serviceWith(t, c)

	// Install model without any board yet: ready() is true, warm()/boarded is false.
	c.install(raw)

	for _, path := range []string{"/her/v2/stops", "/her/v2/lines", "/her/v2/lines/her:1"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Accept-Encoding", "gzip")
		s.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("warming_up %s: status %d", path, rec.Code)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "public, max-age=5" {
			t.Fatalf("warming_up %s: Cache-Control = %q, want public, max-age=5", path, cc)
		}
		if etag := rec.Header().Get("ETag"); etag != "" {
			t.Fatalf("warming_up %s: ETag = %q, want empty while warming_up", path, etag)
		}
		var body map[string]any
		if err := json.Unmarshal(gunzipBody(t, rec.Body.Bytes()), &body); err != nil {
			t.Fatalf("warming_up %s: %v", path, err)
		}
		src := body["sources"].([]any)[0].(map[string]any)
		if src["state"] != "warming_up" {
			t.Fatalf("warming_up %s: source state = %v, want warming_up", path, src["state"])
		}
	}

	// First board flips c.boarded false -> true and invalidates the catalog cache.
	if _, err := c.board(context.Background(), "D", priBackground); err != nil {
		t.Fatal(err)
	}

	etags := map[string]string{}
	for _, path := range []string{"/her/v2/stops", "/her/v2/lines", "/her/v2/lines/her:1"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Accept-Encoding", "gzip")
		s.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("boarded %s: status %d", path, rec.Code)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "public, max-age=3600" {
			t.Fatalf("boarded %s: Cache-Control = %q, want public, max-age=3600", path, cc)
		}
		etag := rec.Header().Get("ETag")
		if etag == "" {
			t.Fatalf("boarded %s: missing ETag", path)
		}
		etags[path] = etag
		var body map[string]any
		if err := json.Unmarshal(gunzipBody(t, rec.Body.Bytes()), &body); err != nil {
			t.Fatalf("boarded %s: %v", path, err)
		}
		src := body["sources"].([]any)[0].(map[string]any)
		if src["state"] != "ok" {
			t.Fatalf("boarded %s: source state = %v, want ok", path, src["state"])
		}
	}

	// Build a tile snapshot before City.install.
	tx, ty := tileOf(35.3, 25.11, 13)
	tilePath := fmt.Sprintf("/her/v1/vehicles/tiles/13/%d/%d", tx, ty)
	tileRec1 := httptest.NewRecorder()
	s.ServeHTTP(tileRec1, httptest.NewRequest(http.MethodGet, tilePath, nil))
	if tileRec1.Code != http.StatusOK {
		t.Fatalf("tile before install: %d", tileRec1.Code)
	}
	c.tileMu.Lock()
	snapBefore := c.tileSnap
	c.tileMu.Unlock()
	if snapBefore == nil {
		t.Fatal("expected tileSnap to be populated")
	}

	// City.install with updated stop/line names must invalidate both catalog cache and tile snapshot.
	updated := lineRaw()
	updated.Lines[0].Name = "Updated Line Name"
	updated.Stops[0].Name = "Updated Stop A"
	c.install(updated)

	c.tileMu.Lock()
	snapAfterInstall := c.tileSnap
	c.tileMu.Unlock()
	if snapAfterInstall != nil {
		t.Fatal("City.install must invalidate tileSnap")
	}

	for _, path := range []string{"/her/v2/stops", "/her/v2/lines", "/her/v2/lines/her:1"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Accept-Encoding", "gzip")
		s.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("after install %s: status %d", path, rec.Code)
		}
		if got := rec.Header().Get("ETag"); got == etags[path] {
			t.Fatalf("after install %s: ETag unchanged (%q)", path, got)
		}
		plain := string(gunzipBody(t, rec.Body.Bytes()))
		if path == "/her/v2/stops" && !strings.Contains(plain, "Updated Stop A") {
			t.Fatalf("after install /v2/stops missing updated stop name")
		}
		if path != "/her/v2/stops" && !strings.Contains(plain, "Updated Line Name") {
			t.Fatalf("after install %s missing updated line name", path)
		}
	}
}

func TestTile9ViewportBurstInvokesPlacedOncePerWindow(t *testing.T) {
	s, c, tiles := heraklionBenchService(t, 60)
	now := time.Unix(1_800_000_000, 0)
	c.now = func() time.Time { return now }

	// Reset placedCalls counter before the 9-tile concurrent burst.
	c.live.placedCalls.Store(0)

	var wg sync.WaitGroup
	errs := make(chan error, len(tiles))
	for _, xy := range tiles {
		xy := xy
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/her/v1/vehicles/tiles/13/%d/%d", xy[0], xy[1]), nil)
			req.Header.Set("Accept-Encoding", "gzip")
			s.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				errs <- fmt.Errorf("tile (%d,%d): status %d", xy[0], xy[1], rec.Code)
				return
			}
			if rec.Header().Get("Content-Encoding") != "gzip" {
				errs <- fmt.Errorf("tile (%d,%d): missing gzip", xy[0], xy[1])
				return
			}
			var body map[string]any
			if err := json.Unmarshal(gunzipBody(t, rec.Body.Bytes()), &body); err != nil {
				errs <- fmt.Errorf("tile (%d,%d): invalid json: %w", xy[0], xy[1], err)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	if got := c.live.placedCalls.Load(); got != 1 {
		t.Fatalf("9-tile concurrent burst invoked placed %d times, want 1", got)
	}

	// Within the 5s TTL, another request reuses the snapshot without calling placed again.
	now = now.Add(4 * time.Second)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/her/v1/vehicles/tiles/13/%d/%d", tiles[4][0], tiles[4][1]), nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("within TTL status %d", rec.Code)
	}
	if got := c.live.placedCalls.Load(); got != 1 {
		t.Fatalf("within TTL placedCalls = %d, want 1", got)
	}

	// After the 5s TTL expires, the next tile request rebuilds the snapshot once.
	now = now.Add(2 * time.Second)
	rec2 := httptest.NewRecorder()
	s.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/her/v1/vehicles/tiles/13/%d/%d", tiles[4][0], tiles[4][1]), nil))
	if rec2.Code != http.StatusOK {
		t.Fatalf("after TTL status %d", rec2.Code)
	}
	if got := c.live.placedCalls.Load(); got != 2 {
		t.Fatalf("after TTL placedCalls = %d, want 2", got)
	}
}

func TestPlanExportNotDoubleCompressed(t *testing.T) {
	c := testCity(t, &fake{answers: answersOf(lineRaw())}, t.TempDir())
	c.Conf.ID = "her"
	c.install(lineRaw())
	s := &Service{
		cities:  map[string]*City{"her": c},
		order:   []*City{c},
		exports: map[string]http.Handler{"her": c.planExportHandler("secret")},
		log:     quiet,
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/her"+planExportPath, nil)
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Accept-Encoding", "gzip")
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("plan export status %d: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("plan export Content-Encoding = %q, want empty (no double-compression)", got)
	}
	body := rec.Body.Bytes()
	if _, err := zip.NewReader(bytes.NewReader(body), int64(len(body))); err != nil {
		t.Fatalf("plan export body is not a valid zip: %v", err)
	}
}

func TestHeraklionCatalogGzipSavingsOver80Percent(t *testing.T) {
	s, _, _ := heraklionBenchService(t, 60)
	for _, path := range []string{"/her/v2/stops", "/her/v2/lines", "/her/v2/lines/her:L01"} {
		rawRec := httptest.NewRecorder()
		s.ServeHTTP(rawRec, httptest.NewRequest(http.MethodGet, path, nil))
		gzRec := httptest.NewRecorder()
		gzReq := httptest.NewRequest(http.MethodGet, path, nil)
		gzReq.Header.Set("Accept-Encoding", "gzip")
		s.ServeHTTP(gzRec, gzReq)

		rawLen := rawRec.Body.Len()
		gzLen := gzRec.Body.Len()
		saving := 100.0 * float64(rawLen-gzLen) / float64(rawLen)
		t.Logf("%s: raw=%d B, gz=%d B (%.1f%% smaller)", path, rawLen, gzLen, saving)
		if saving < 80.0 {
			t.Fatalf("%s: gzip saving %.1f%% < 80%% (raw=%d, gz=%d)", path, saving, rawLen, gzLen)
		}
		if gzRec.Header().Get("Content-Encoding") != "gzip" || gzRec.Header().Get("ETag") == "" {
			t.Fatalf("%s: missing gzip/ETag headers", path)
		}
	}
}

func TestFollowerCachedCatalogAcrossHelloReplay(t *testing.T) {
	v2Paths := []string{"/her/v2/lines", "/her/v2/stops", "/her/v2/lines/her:1"}

	assertWarmingUp := func(t *testing.T, s *Service) {
		t.Helper()
		// Also populate /static/v1/lines.json so c.cat is allocated before boarded flips.
		staticRec := httptest.NewRecorder()
		s.ServeHTTP(staticRec, httptest.NewRequest(http.MethodGet, "/her/static/v1/lines.json", nil))
		if staticRec.Code != http.StatusOK {
			t.Fatalf("static lines while warming_up: status %d", staticRec.Code)
		}
		for _, path := range v2Paths {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Header.Set("Accept-Encoding", "gzip")
			s.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("warming_up %s: status %d", path, rec.Code)
			}
			if cc := rec.Header().Get("Cache-Control"); cc != "public, max-age=5" {
				t.Fatalf("warming_up %s: Cache-Control = %q, want public, max-age=5", path, cc)
			}
			if etag := rec.Header().Get("ETag"); etag != "" {
				t.Fatalf("warming_up %s: ETag = %q, want empty", path, etag)
			}
			var body map[string]any
			if err := json.Unmarshal(gunzipBody(t, rec.Body.Bytes()), &body); err != nil {
				t.Fatalf("warming_up %s: %v", path, err)
			}
			src := body["sources"].([]any)[0].(map[string]any)
			if src["state"] != "warming_up" {
				t.Fatalf("warming_up %s: state = %v, want warming_up", path, src["state"])
			}
		}
	}

	assertBoardedCached := func(t *testing.T, s *Service) {
		t.Helper()
		for _, path := range v2Paths {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Header.Set("Accept-Encoding", "gzip")
			s.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("boarded %s: status %d", path, rec.Code)
			}
			if cc := rec.Header().Get("Cache-Control"); cc != "public, max-age=3600" {
				t.Fatalf("boarded %s: Cache-Control = %q, want public, max-age=3600", path, cc)
			}
			etag := rec.Header().Get("ETag")
			if etag == "" {
				t.Fatalf("boarded %s: missing ETag", path)
			}
			var body map[string]any
			if err := json.Unmarshal(gunzipBody(t, rec.Body.Bytes()), &body); err != nil {
				t.Fatalf("boarded %s: %v", path, err)
			}
			src := body["sources"].([]any)[0].(map[string]any)
			if src["state"] != "ok" {
				t.Fatalf("boarded %s: state = %v, want ok", path, src["state"])
			}

			// Second request with matching ETag serves 304 from the cached warm entry.
			rec304 := httptest.NewRecorder()
			req304 := httptest.NewRequest(http.MethodGet, path, nil)
			req304.Header.Set("Accept-Encoding", "gzip")
			req304.Header.Set("If-None-Match", etag)
			s.ServeHTTP(rec304, req304)
			if rec304.Code != http.StatusNotModified || rec304.Body.Len() != 0 {
				t.Fatalf("boarded %s 304: code=%d body=%d", path, rec304.Code, rec304.Body.Len())
			}
		}
	}

	t.Run("hello_replay_via_readStream", func(t *testing.T) {
		raw := lineRaw()
		now := time.Unix(50_000, 0)

		collectorCity := testCity(t, &fake{answers: answersOf(raw)}, t.TempDir())
		collectorCity.Conf.ID = "her"
		collectorCity.now = func() time.Time { return now }
		collectorCity.boardsLog = newBoardLog(collectorCity.now)
		collectorCity.install(raw)
		collectorCity.mu.Lock()
		collectorCity.applyBoardLocked(Board{
			Stop: "D",
			At:   now.Unix(),
			Rows: []LiveRow{row("10", "35.3", "25.11", 2, "v1")},
		}, true)
		collectorCity.mu.Unlock()
		collector := serviceWith(t, collectorCity)

		followerCity := testCity(t, &fake{answers: answersOf(raw)}, t.TempDir())
		followerCity.Conf.ID = "her"
		followerCity.now = func() time.Time { return now }
		followerCity.install(raw)
		follower := serviceWith(t, followerCity)

		// Serve catalogs before hello replay while boarded == false.
		assertWarmingUp(t, follower)

		// Deliver collector hello snapshot over a stream connection.
		serverConn, clientConn := net.Pipe()
		hello := collector.streamSnapshot()
		go func() {
			_ = json.NewEncoder(serverConn).Encode(hello)
			_ = serverConn.Close()
		}()
		_ = follower.readStream(clientConn)
		_ = clientConn.Close()

		assertBoardedCached(t, follower)
	})

	t.Run("direct_boarded_without_catalogGen_bump", func(t *testing.T) {
		raw := lineRaw()
		now := time.Unix(50_000, 0)

		followerCity := testCity(t, &fake{answers: answersOf(raw)}, t.TempDir())
		followerCity.Conf.ID = "her"
		followerCity.now = func() time.Time { return now }
		followerCity.install(raw)
		follower := serviceWith(t, followerCity)

		// Serve catalogs while warming_up (allocating c.cat via /static/v1/lines.json too).
		assertWarmingUp(t, follower)

		// Simulate off-lock snapshot replay setting c.boarded = true directly without bumping catalogGen.
		followerCity.mu.Lock()
		followerCity.live.add(Board{
			Stop: "D",
			At:   now.Unix(),
			Rows: []LiveRow{row("10", "35.3", "25.11", 2, "v1")},
		})
		followerCity.boarded = true
		followerCity.mu.Unlock()

		assertBoardedCached(t, follower)

		// v2Lines() wrapper matches the pre-encoded /v2/lines catalog payload.
		wantBytes, err := json.Marshal(followerCity.v2Lines())
		if err != nil {
			t.Fatalf("marshal v2Lines: %v", err)
		}
		enc, warm, err := followerCity.v2LinesEncoded()
		if err != nil || !warm {
			t.Fatalf("v2LinesEncoded: warm=%v err=%v", warm, err)
		}
		assertJSONEqual(t, "v2Lines vs v2LinesEncoded", wantBytes, enc.raw)
	})
}
