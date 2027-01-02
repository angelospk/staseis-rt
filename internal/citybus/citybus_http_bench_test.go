package citybus

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// heraklionBenchModel builds a Heraklion-scale synthetic citybus model:
// 50 lines, 800 stops, 2 directional routes per line with 80-point shapes,
// and active buses distributed across a 3x3 z13 viewport grid.
func heraklionBenchService(tb testing.TB, numBuses int) (*Service, *City, [][2]int) {
	tb.Helper()
	const (
		numLines  = 50
		numStops  = 800
		shapePts  = 80
		stopsPerR = 16
		baseLat   = 35.30
		baseLon   = 25.08
	)

	raw := &RawCity{
		Sequences: make(map[string][]RawSeq, numLines*2),
		Points:    make(map[string][]RawPoints, numLines),
		Trips:     make(map[string][]RawTripRow, numLines*2),
		BuiltAt:   1_800_000_000,
		Version:   "2026-11-07",
	}
	raw.StopsVersion = "2026-11-07"

	// 800 stops spread across a ~10km x 10km Heraklion grid (spanning a 3x3 z13 tile viewport).
	stopLines := make(map[string][]string, numStops)
	raw.Stops = make([]RawStop, numStops)
	for i := range numStops {
		code := fmt.Sprintf("S%04d", i+1)
		row := i / 28
		col := i % 28
		lat := baseLat + float64(row)*0.003
		lon := baseLon + float64(col)*0.004
		raw.Stops[i] = RawStop{
			Code:      code,
			Name:      fmt.Sprintf("Heraklion Stop %04d", i+1),
			Latitude:  Num(lat),
			Longitude: Num(lon),
		}
	}

	raw.Lines = make([]RawLine, numLines)
	for l := range numLines {
		lCode := fmt.Sprintf("L%02d", l+1)
		r1Code := fmt.Sprintf("R%02dA", l+1)
		r2Code := fmt.Sprintf("R%02dB", l+1)
		raw.Lines[l] = RawLine{
			Code:      lCode,
			Name:      fmt.Sprintf("Line %02d Center - Suburb %02d", l+1, l+1),
			Color:     "#1a73e8",
			TextColor: "#ffffff",
			Routes: []RawRouteRef{
				{Code: r1Code, Name: fmt.Sprintf("Suburb %02d", l+1), Direction: 1},
				{Code: r2Code, Name: "Center", Direction: 2},
			},
		}

		var pts []RawPoints
		for dir, rc := range []string{r1Code, r2Code} {
			lat0 := baseLat + float64(l%10)*0.008
			lon0 := baseLon + float64(l/10)*0.018
			dLat := 0.0005
			dLon := 0.0006
			if dir == 1 {
				lat0 += float64(shapePts-1) * dLat
				lon0 += float64(shapePts-1) * dLon
				dLat = -dLat
				dLon = -dLon
			}
			rp := make([]RawPoint, shapePts)
			for p := range shapePts {
				rp[p] = RawPoint{
					Sequence:  p + 1,
					Latitude:  Num(lat0 + float64(p)*dLat),
					Longitude: Num(lon0 + float64(p)*dLon),
				}
			}
			pts = append(pts, RawPoints{RouteCode: rc, RoutePoints: rp})

			seq := make([]RawSeq, stopsPerR)
			for k := range stopsPerR {
				sIdx := (l*stopsPerR + k) % numStops
				if dir == 1 {
					sIdx = (l*stopsPerR + (stopsPerR - 1 - k)) % numStops
				}
				sc := raw.Stops[sIdx].Code
				seq[k] = RawSeq{Sequence: k + 1, Code: sc}
				stopLines[sc] = append(stopLines[sc], lCode)
			}
			raw.Sequences[rc] = seq
		}
		raw.Points[lCode] = pts
	}
	for i := range raw.Stops {
		raw.Stops[i].LineCodes = stopLines[raw.Stops[i].Code]
	}

	now := time.Unix(1_800_000_000, 0)
	c, err := newCity(
		Conf{ID: "her", Slug: "heraklion", Sub: "irakleio", Agency: 110, Name: "Ηράκλειο"},
		&fake{p: newPacer(time.Second)},
		tb.TempDir(),
		quiet,
	)
	if err != nil {
		tb.Fatal(err)
	}
	c.now = func() time.Time { return now }
	c.install(raw)

	// Populate active buses directly in c.live.Buses so placed() runs full geometry placement.
	c.mu.Lock()
	c.boarded = true
	speed := 8.5
	for i := range numBuses {
		rc := fmt.Sprintf("R%02dA", (i%numLines)+1)
		r := c.model.Routes[rc]
		if r == nil || len(r.Cum) == 0 || len(r.Stops) < 2 {
			continue
		}
		totalM := r.Cum[len(r.Cum)-1]
		frac := 0.15 + 0.65*float64(i%10)/10.0
		m := totalM * frac
		pt := pointAt(r.Shape, r.Cum, m)
		toStop := r.Stops[len(r.Stops)-1]
		toM := r.StopM[len(r.StopM)-1]
		sp := speed
		c.live.Buses[fmt.Sprintf("v%03d", i+1)] = Sighting{
			ID:     fmt.Sprintf("v%03d", i+1),
			Route:  rc,
			Lat:    pt[0],
			Lon:    pt[1],
			Seen:   now.Unix() - 5,
			M:      m,
			ToStop: toStop,
			ToM:    toM,
			ETA:    now.Unix() + 180,
			Speed:  &sp,
		}
	}
	c.mu.Unlock()

	cx, cy := tileOf(baseLat+0.04, baseLon+0.05, 13)
	tiles := make([][2]int, 0, 9)
	for dx := -1; dx <= 1; dx++ {
		for dy := -1; dy <= 1; dy++ {
			tiles = append(tiles, [2]int{cx + dx, cy + dy})
		}
	}

	s := &Service{cities: map[string]*City{c.Conf.ID: c}, order: []*City{c}, log: quiet}
	return s, c, tiles
}

func benchHTTPGet(b *testing.B, s http.Handler, path string) {
	b.Helper()
	// Warm up once before timing.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("Accept-Encoding", "gzip")
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		b.Fatalf("%s: status %d", path, rec.Code)
	}
	b.ReportMetric(float64(rec.Body.Len()), "resp_bytes")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("Accept-Encoding", "gzip")
		s.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			b.Fatalf("%s: status %d", path, w.Code)
		}
	}
}

func BenchmarkCitybusV2StopsHTTP(b *testing.B) {
	s, _, _ := heraklionBenchService(b, 60)
	benchHTTPGet(b, s, "/her/v2/stops")
}

func BenchmarkCitybusV2LinesHTTP(b *testing.B) {
	s, _, _ := heraklionBenchService(b, 60)
	benchHTTPGet(b, s, "/her/v2/lines")
}

func BenchmarkCitybusV2LineDetailHTTP(b *testing.B) {
	s, _, _ := heraklionBenchService(b, 60)
	benchHTTPGet(b, s, "/her/v2/lines/her:L01")
}

func BenchmarkCitybusTileSingleHTTP_60Buses(b *testing.B) {
	s, _, tiles := heraklionBenchService(b, 60)
	path := fmt.Sprintf("/her/v1/vehicles/tiles/13/%d/%d", tiles[4][0], tiles[4][1])
	benchHTTPGet(b, s, path)
}

func BenchmarkCitybusTile9ViewportBurstHTTP_60Buses(b *testing.B) {
	benchTile9ViewportBurst(b, 60)
}

func BenchmarkCitybusTile9ViewportBurstHTTP_120Buses(b *testing.B) {
	benchTile9ViewportBurst(b, 120)
}

func benchTile9ViewportBurst(b *testing.B, numBuses int) {
	s, c, tiles := heraklionBenchService(b, numBuses)
	paths := make([]string, len(tiles))
	for i, xy := range tiles {
		paths[i] = fmt.Sprintf("/her/v1/vehicles/tiles/13/%d/%d", xy[0], xy[1])
	}
	// Toggle clock between t0 and t0+10s each iteration so every 9-tile viewport burst builds one
	// fresh snapshot window (and reuses it for the remaining 8 tiles) while buses stay fresh.
	t0 := time.Unix(1_800_000_000, 0)
	t := t0
	c.now = func() time.Time { return t }
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if i%2 == 0 {
			t = t0
		} else {
			t = t0.Add(10 * time.Second)
		}
		for _, p := range paths {
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodGet, p, nil)
			r.Header.Set("Accept-Encoding", "gzip")
			s.ServeHTTP(w, r)
			if w.Code != http.StatusOK {
				b.Fatalf("%s: status %d", p, w.Code)
			}
		}
	}
}
