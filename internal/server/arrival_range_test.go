package server

import (
	"strings"
	"testing"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/gtfs"
	"github.com/angelospk/athens-transit-rt/internal/gtfs/gtfstest"
)

func newRangeApp(t *testing.T, now time.Time) *App {
	t.Helper()
	a := newApp(t, now)
	a.cfg.ArrivalRange = true
	return a
}

func TestArrivalRangeFormula(t *testing.T) {
	tests := []struct {
		name           string
		eta, age, half int
	}{
		{"180 s eta", 180, 0, 60},
		{"300 s eta", 300, 0, 77},
		{"age under 90 s adds nothing", 300, 90, 77},
		{"age 120 adds 10.5 s each side", 300, 120, 88},
		{"age 180 adds 31.5 s each side", 300, 180, 109},
		{"due now fresh", 0, 0, 35},
		{"rounding", 5, 0, 36},
	}
	for _, tc := range tests {
		if got := arrivalRange(tc.eta, tc.age); got != tc.half {
			t.Errorf("%s: half %d, want %d", tc.name, got, tc.half)
		}
	}
	now := int64(1798322400)
	at := now + 180
	half := int64(arrivalRange(180, 0))
	if low, high := at-half, at+half; low != now+120 || high != now+240 {
		t.Errorf("180 s eta: range %d/%d, want %d/%d", low-now, high-now, 120, 240)
	}
	at, half = now+300, int64(arrivalRange(300, 0))
	if low, high := at-half, at+half; low != now+223 || high != now+377 {
		t.Errorf("300 s eta: range %d/%d, want %d/%d", low-now, high-now, 223, 377)
	}
	if low, high := max(now, at-half), at+half; low < now || high < at {
		t.Errorf("300 s eta, clamped low: %d/%d", low-now, high-now)
	}
}

func TestStopBoardArrivalRangeMovingBus(t *testing.T) {
	a := newRangeApp(t, monday1020)
	poll(a, monday1020)
	sr, _ := stopBody(t, a, "S3")
	if len(sr.Arrivals) != 3 {
		t.Fatalf("arrivals %s", asJSON(sr.Arrivals))
	}
	r := sr.Arrivals[0]
	now, fix := monday1020.Unix(), monday1020.Add(-10*time.Second).Unix()
	eta, age := int(r.At-now), int(now-fix)
	half := int64(arrivalRange(eta, age))
	wantLow, wantHigh := max(now, r.At-half), r.At+half
	if r.Source != "live" || r.TripID == nil || r.PositionAt != fix || r.At != 1791184940 || r.EtaS != 140 ||
		r.AtLow == nil || *r.AtLow != wantLow || r.AtHigh == nil || *r.AtHigh != wantHigh ||
		*r.AtLow > r.At || *r.AtHigh < r.At || r.Waiting {
		t.Fatalf("moving live row %s (want at_low %d at_high %d)", asJSON(r), wantLow, wantHigh)
	}
	for _, row := range sr.Arrivals[1:] {
		if row.Source != "schedule" || row.AtLow != nil || row.AtHigh != nil || row.Waiting {
			t.Fatalf("schedule row must have no range or waiting: %s", asJSON(row))
		}
	}
}

func TestStopBoardArrivalRangeClampsLowToNow(t *testing.T) {
	a := newRangeApp(t, monday1020)
	pollOne(a, monday1020, "at", 23.7201, monday1020.Add(-10*time.Second))
	sr, _ := stopBody(t, a, "S2")
	l := liveRows(sr)
	if len(l) != 1 || l[0].TripID == nil || l[0].EtaS != 0 || l[0].At != monday1020.Unix() {
		t.Fatalf("arrivals %s", asJSON(sr.Arrivals))
	}
	now := monday1020.Unix()
	if l[0].AtLow == nil || *l[0].AtLow != now || l[0].AtHigh == nil || *l[0].AtHigh != now+35 || l[0].Waiting {
		t.Fatalf("due-now row %s", asJSON(l[0]))
	}
}

func TestStopBoardArrivalRangeWaitingBus(t *testing.T) {
	now := time.Date(2026, 10, 5, 10, 25, 0, 0, gtfs.Athens)
	a := newRangeApp(t, now)
	pollOne(a, now, "w", 23.7001, now.Add(-10*time.Second))
	sr, _ := stopBody(t, a, "S2")
	l := liveRows(sr)
	if len(l) != 1 || l[0].TripID == nil || *l[0].TripID != "T03" {
		t.Fatalf("arrivals %s", asJSON(sr.Arrivals))
	}
	if !l[0].Waiting || l[0].AtLow != nil || l[0].AtHigh != nil {
		t.Fatalf("waiting bus must send only waiting: %s", asJSON(l[0]))
	}
}

func TestStopBoardArrivalRangeGates(t *testing.T) {
	t.Run("schedule rows only", func(t *testing.T) {
		a := newRangeApp(t, monday1020)
		sr, _ := stopBody(t, a, "S0")
		if len(sr.Arrivals) == 0 {
			t.Fatal("expected schedule rows")
		}
		for _, r := range sr.Arrivals {
			if r.Source != "schedule" || r.AtLow != nil || r.AtHigh != nil || r.Waiting {
				t.Fatalf("row %s", asJSON(r))
			}
		}
	})

	t.Run("unmatched live bus", func(t *testing.T) {
		now := time.Date(2026, 10, 5, 3, 0, 0, 0, gtfs.Athens)
		a := newRangeApp(t, now)
		pollOne(a, now, "u", 23.715, now.Add(-10*time.Second))
		sr, _ := stopBody(t, a, "S3")
		if len(sr.Arrivals) != 1 {
			t.Fatalf("arrivals %s", asJSON(sr.Arrivals))
		}
		r := sr.Arrivals[0]
		if r.Source != "live" || r.TripID != nil || r.AtLow != nil || r.AtHigh != nil || r.Waiting {
			t.Fatalf("unmatched row %s", asJSON(r))
		}
	})

	t.Run("over 20 minutes", func(t *testing.T) {
		a := newRangeApp(t, monday1020)
		a.SetFeed(gtfstest.StraightLine{Stops: 12, Trips: 6, First: 10 * 3600, Headway: 10, Leg: 5}.Feed(t), nil)
		pollOne(a, monday1020, "far", 23.7201, monday1020.Add(-10*time.Second))
		sr, _ := stopBody(t, a, "S8")
		l := liveRows(sr)
		if len(l) != 1 || l[0].TripID == nil || l[0].At-monday1020.Unix() <= rangeMaxEta || l[0].At-monday1020.Unix() > int64(boardHorizon.Seconds()) {
			t.Fatalf("far arrivals %s", asJSON(sr.Arrivals))
		}
		if l[0].AtLow != nil || l[0].AtHigh != nil || l[0].Waiting {
			t.Fatalf("over-20-min row %s", asJSON(l[0]))
		}
	})

	t.Run("age 120 s still gets a range", func(t *testing.T) {
		a := newRangeApp(t, monday1020)
		pollOne(a, monday1020, "44548", 23.725, monday1020.Add(-120*time.Second))
		sr, _ := stopBody(t, a, "S3")
		l := liveRows(sr)
		if len(l) != 1 || l[0].TripID == nil || l[0].AtLow == nil || l[0].AtHigh == nil || l[0].Waiting {
			t.Fatalf("120 s old fix row %s", asJSON(sr.Arrivals))
		}
	})

	t.Run("stale fix over 120 s", func(t *testing.T) {
		a := newRangeApp(t, monday1020)
		pollOne(a, monday1020, "44548", 23.725, monday1020.Add(-121*time.Second))
		sr, _ := stopBody(t, a, "S3")
		l := liveRows(sr)
		if len(l) != 1 || l[0].TripID == nil || monday1020.Unix()-l[0].PositionAt != 121 || l[0].EtaS > rangeMaxEta {
			t.Fatalf("old-fix arrivals %s", asJSON(sr.Arrivals))
		}
		if l[0].AtLow != nil || l[0].AtHigh != nil || l[0].Waiting {
			t.Fatalf("old-fix row %s", asJSON(l[0]))
		}
	})

	t.Run("Thessaloniki", func(t *testing.T) {
		th, err := CityByID("thessaloniki")
		if err != nil {
			t.Fatal(err)
		}
		a := newRangeApp(t, monday1020)
		a.city = th
		poll(a, monday1020)
		sr, _ := stopBody(t, a, "S3")
		l := liveRows(sr)
		if len(l) != 1 || l[0].TripID == nil || l[0].AtLow != nil || l[0].AtHigh != nil || l[0].Waiting {
			t.Fatalf("Thessaloniki moving row %s", asJSON(sr.Arrivals))
		}
		b := newRangeApp(t, time.Date(2026, 10, 5, 10, 25, 0, 0, gtfs.Athens))
		b.city = th
		now := time.Date(2026, 10, 5, 10, 25, 0, 0, gtfs.Athens)
		pollOne(b, now, "w", 23.7001, now.Add(-10*time.Second))
		sw, _ := stopBody(t, b, "S2")
		lw := liveRows(sw)
		if len(lw) != 1 || lw[0].AtLow != nil || lw[0].AtHigh != nil || lw[0].Waiting {
			t.Fatalf("Thessaloniki waiting row %s", asJSON(sw.Arrivals))
		}
	})

	t.Run("flag off is byte-identical", func(t *testing.T) {
		a := newApp(t, monday1020)
		poll(a, monday1020)
		_, body := get(t, a, "/v1/stops/S3")
		if string(body) != baselineStopS3JSON {
			t.Fatalf("flag-off body changed:\n got %s\nwant %s", body, baselineStopS3JSON)
		}
		if strings.Contains(string(body), "at_low") || strings.Contains(string(body), "at_high") || strings.Contains(string(body), "waiting") {
			t.Fatalf("flag off leaked range fields: %s", body)
		}
	})
}

func TestArrivalRangeSkipsOverdueRow(t *testing.T) {
	a := newRangeApp(t, monday1020)
	now := monday1020.Unix()
	row := StopArrival{Line: "L", Vehicle: "v", At: now - 1, EtaS: 0, PositionAt: now - 10, Source: "live", TripID: ptr("T")}
	a.setArrivalRange(&row, now)
	if row.AtLow != nil || row.AtHigh != nil || row.Waiting {
		t.Fatalf("overdue row got range/waiting: %+v", row)
	}
}

// /v2 does not carry the range fields even with the flag on.
func TestV2StopsHasNoArrivalRange(t *testing.T) {
	a := oasaOnly(newRangeApp(t, monday1020))
	poll(a, monday1020)
	code, _ := v2get(t, a, "/v2/stops/"+esc("oasa:S3"), nil)
	_, body := get(t, a, "/v2/stops/"+esc("oasa:S3"))
	if code != 200 || strings.Contains(string(body), "at_low") || strings.Contains(string(body), "at_high") || strings.Contains(string(body), "waiting") {
		t.Fatalf("/v2 stops: %d %s", code, body)
	}
}

const baselineStopS3JSON = `{"stop":{"id":"S3","name":"STOP 3","lat":37.98,"lon":23.73,"code":"10003"},"lines":["L"],"arrivals":[{"line":"L","headsign":"EAST","variant":"SH","vehicle":"44548","eta_s":140,"at":1791184940,"delay_s":440,"position_at":1791184790,"source":"live","trip_id":"T00","scheduled":1791184500,"stops_away":1,"distance_m":438},{"line":"L","headsign":"EAST","variant":"SH","vehicle":"","eta_s":900,"at":1791185700,"delay_s":0,"position_at":0,"source":"schedule","trip_id":"T02","scheduled":1791185700,"stops_away":null,"distance_m":null},{"line":"L","headsign":"EAST","variant":"SH","vehicle":"","eta_s":1500,"at":1791186300,"delay_s":0,"position_at":0,"source":"schedule","trip_id":"T03","scheduled":1791186300,"stops_away":null,"distance_m":null}],"usual":[],"warming":false,"updated_at":1791184800}`
