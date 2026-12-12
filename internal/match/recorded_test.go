package match

import (
	"encoding/csv"
	"encoding/json"
	"math"
	"os"
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/geo"
	"github.com/angelospk/athens-transit-rt/internal/gtfs"
	"github.com/angelospk/athens-transit-rt/internal/telematics"
)

// rt#116: recorded Thessaloniki 87P runs that lost their trip on the approach to ΣΤΑΥΡΟΣ (stop
// 38028) because the bus ran 10-13 min early. testdata/rt116 holds the fixes as the service
// recorded them, and each day's GTFS cut down to the 87P trip of that window
// (cut_fixture.py). Fixes the service matched must replay unchanged; the fixes it left
// unmatched must now keep the bus on the trip it already held, with their real delay.
func TestRecorded87PKeepsItsTrip(t *testing.T) {
	geo.SetOriginLat(40.63) // Thessaloniki
	t.Cleanup(func() { geo.SetOriginLat(37.98) })
	b, err := os.ReadFile("testdata/rt116/stops-543.json")
	if err != nil {
		t.Fatal(err)
	}
	var routeStops map[string][]string
	if err := json.Unmarshal(b, &routeStops); err != nil {
		t.Fatal(err)
	}
	fixes := readRecorded(t, "testdata/rt116/fixes-87P.csv")
	for _, day := range []string{"2026-11-07", "2026-12-05", "2026-12-07", "2026-12-11"} {
		t.Run(day, func(t *testing.T) {
			f, err := gtfs.LoadZip("testdata/rt116/gtfs-"+day+".zip", gtfs.LoadOptions{})
			if err != nil {
				t.Fatal(err)
			}
			mapper := NewRouteMapper(f, func(code string) ([]string, bool) { s, ok := routeStops[code]; return s, ok })
			mapper.ShapeIDsAreRouteCodes = false
			m := New(f, mapper, Memory)
			held, heldAt, kept := "", time.Time{}, 0
			for _, fx := range fixes {
				if fx.obs.Time.Format("2006-01-02") != day {
					continue
				}
				r := m.MatchLine("87P", []Obs{fx.obs})[0]
				got := tripID(m, r)
				if fx.trip != "" {
					if got != fx.trip || strconv.Itoa(r.Delay) != fx.delay || strconv.Itoa(int(math.Round(r.Along))) != fx.along {
						t.Errorf("%s: got %q/%d/%.0f, recorded %s/%s/%s", fx.obs.Time.Format("15:04:05"),
							got, r.Delay, r.Along, fx.trip, fx.delay, fx.along)
					}
					held, heldAt = fx.trip, fx.obs.Time
					continue
				}
				if held == "" {
					continue // before the run: nothing held, nothing to keep
				}
				if fx.obs.Time.Sub(heldAt) > RunGapS*time.Second {
					// 2026-12-07 12:57:59 came 10 min 1 s after the last fix: a new run, which
					// acquires its trip with the MinDelay floor.
					if r.Matched() || r.Why != WhyTooEarly {
						t.Errorf("%s after a gap: got %q why %q, want unmatched too_early", fx.obs.Time.Format("15:04:05"), got, r.Why)
					}
					continue
				}
				if got != held || r.Delay >= MinDelay || r.Delay < -CandidateBefore {
					t.Errorf("%s: got %q delay %d why %q, want %s kept between -900 and -601 s",
						fx.obs.Time.Format("15:04:05"), got, r.Delay, r.Why, held)
				}
				t.Logf("%s kept on %s, delay %d, along %.0f", fx.obs.Time.Format("15:04:05"), got, r.Delay, r.Along)
				kept++
			}
			if kept == 0 {
				t.Fatal("no formerly unmatched fix replayed")
			}
		})
	}
}

type recordedFix struct {
	obs                Obs
	trip, along, delay string
}

func readRecorded(t *testing.T, path string) []recordedFix {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	rows, err := csv.NewReader(file).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	var out []recordedFix
	for _, rec := range rows[1:] { // fix_t,line,route_code,veh,lat,lon,gtfs,trip_id,shape_id,s_m,delay_s,...
		epoch, err1 := strconv.ParseInt(rec[0], 10, 64)
		lat, err2 := strconv.ParseFloat(rec[4], 64)
		lon, err3 := strconv.ParseFloat(rec[5], 64)
		if err1 != nil || err2 != nil || err3 != nil {
			t.Fatalf("bad row %v", rec)
		}
		v := telematics.Vehicle{VehNo: rec[3], RouteCode: rec[2], Lat: lat / 1e6, Lon: lon / 1e6,
			Time: time.Unix(epoch, 0).In(gtfs.Athens)}
		out = append(out, recordedFix{Obs{Vehicle: v, LineCode: "279"}, rec[7], rec[9], rec[10]})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].obs.Time.Before(out[j].obs.Time) })
	return out
}
