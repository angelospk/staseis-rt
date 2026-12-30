package server

import (
	"math"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/gtfs"
	"github.com/angelospk/athens-transit-rt/internal/match"
	"github.com/angelospk/athens-transit-rt/internal/model"
	"github.com/angelospk/athens-transit-rt/internal/sched"
	"github.com/angelospk/athens-transit-rt/internal/telematics"
	"github.com/angelospk/athens-transit-rt/internal/usual"
)

// usualEvery10: on three weekdays before monday1020, line L (EAST) passed S2 and S3 every 10
// min from 09:00 to 12:00: a usual headway of 10 min.
func usualEvery10(t *testing.T) *usual.Store {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "usual")
	for _, d := range []time.Time{date(2026, 9, 28), date(2026, 9, 29), date(2026, 9, 30)} {
		day := usual.NewDay(d)
		for m := 9 * 60; m <= 12*60; m += 10 {
			at := time.Date(d.Year(), d.Month(), d.Day(), m/60, m%60, 0, 0, gtfs.Athens).Unix()
			day.Add("S2", "L", "EAST", at)
			day.Add("S3", "L", "EAST", at+300)
		}
		if err := usual.WriteDay(dir, day); err != nil {
			t.Fatal(err)
		}
	}
	st, err := usual.OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	return st
}

func date(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }

// onSchedule is the longitude of a bus of the test line that left S0 at start, on time at time
// at (one stop of 0.01° every 5 min), held at the line's two ends.
func onSchedule(start, at time.Time) float64 {
	p := at.Sub(start).Seconds() / 300
	return 23.70 + 0.01*math.Min(math.Max(p, 0), 4)
}

// TestLiveQuality (contract rev 23): two buses 10 min apart on a line whose usual headway is
// 10 min. The second one gets a headway level from its gap at the stops it passed; the segment
// they both crossed at 2.9 m/s, usually 5 m/s, is a little worse (ratio 0.59).
func TestLiveQuality(t *testing.T) {
	now := monday1020.Add(-4 * time.Minute)
	a := newAppWith(t, sched.DefaultConfig(), func() time.Time { return now })
	a.segs.Store(typicalTable(t, monday1020, a.gtfsVersion()))
	a.usual.Store(usualEvery10(t))
	t01 := monday1020.Add(-10 * time.Minute) // T01 leaves S0 at 10:10, T02 at 10:20
	for ; !now.After(monday1020.Add(16 * time.Minute)); now = now.Add(30 * time.Second) {
		fix := now.Add(-5 * time.Second)
		a.onLine(sched.LinePoll{Line: "L", Started: now, Done: now, Routes: 1, Obs: []match.Obs{
			{Vehicle: telematics.Vehicle{VehNo: "a", RouteCode: "SH", Lat: 37.98, Lon: onSchedule(t01, fix), Heading: 90, Time: fix}, LineCode: "R1"},
			{Vehicle: telematics.Vehicle{VehNo: "b", RouteCode: "SH", Lat: 37.98, Lon: onSchedule(monday1020, fix), Heading: 90, Time: fix}, LineCode: "R1"},
		}})
	}
	now = now.Add(-30 * time.Second)
	var body struct {
		Vehicles []model.Vehicle `json:"vehicles"`
		Segments []model.Segment `json:"segments"`
	}
	v2get(t, a, "/v2/lines/"+esc("oasa:L")+"/vehicles", &body)
	var b *model.Vehicle
	for i := range body.Vehicles {
		if body.Vehicles[i].ID == "oasa:b" {
			b = &body.Vehicles[i]
		}
	}
	if b == nil || b.Quality == nil {
		t.Fatalf("no quality for b: %s", asJSON(body))
	}
	q := b.Quality
	if q.Level != "normal" || q.Basis == nil || *q.Basis != "headway" || q.UsualHeadwayS == nil || *q.UsualHeadwayS != 600 ||
		q.GapS == nil || math.Abs(float64(*q.GapS-600)) > 30 || q.Stop == nil || q.Bunched || q.Early {
		t.Errorf("b quality %s", asJSON(q))
	}
	t.Logf("b %s", asJSON(q))
	var seg *model.Segment
	for i := range body.Segments {
		if s := &body.Segments[i]; s.From == "oasa:S2" && s.To == "oasa:S3" {
			seg = s
		}
	}
	if seg == nil {
		t.Fatalf("no S2-S3 segment: %s", asJSON(body.Segments))
	}
	if seg.Pattern != "oasa:SH" || seg.N != 2 || seg.Level != "worse" || seg.Ratio == nil || math.Abs(*seg.Ratio-0.59) > 0.02 ||
		seg.UsualSpeed == nil || *seg.UsualSpeed != 5 || math.Abs(seg.Speed-2.9) > 0.1 {
		t.Errorf("S2-S3 %s", asJSON(seg))
	}
	t.Logf("segments %s", asJSON(body.Segments))
	// Without a usual store nothing is rated; segments still list their speed, unknown with no table.
	a.usual.Store(nil)
	a.segs.Store(nil)
	a.usualRows = usualCache{}
	now = now.Add(30 * time.Second)
	fix := now.Add(-5 * time.Second)
	a.onLine(sched.LinePoll{Line: "L", Started: now, Done: now, Routes: 1, Obs: []match.Obs{
		{Vehicle: telematics.Vehicle{VehNo: "b", RouteCode: "SH", Lat: 37.98, Lon: onSchedule(monday1020, fix), Heading: 90, Time: fix}, LineCode: "R1"},
	}})
	v2get(t, a, "/v2/lines/"+esc("oasa:L")+"/vehicles", &body)
	if len(body.Vehicles) != 1 || body.Vehicles[0].Quality == nil || body.Vehicles[0].Quality.Level != "unknown" {
		t.Errorf("no store: %s", asJSON(body.Vehicles))
	}
	for _, s := range body.Segments {
		if s.Level != "unknown" || s.Ratio != nil || s.UsualSpeed != nil {
			t.Errorf("no table: %s", asJSON(s))
		}
	}
}

// TestOnLineDoesNotHoldLocksDuringUsualQuery verifies that App.onLine releases a.matchMu
// before calling a.usualHeadway and that usualCache never holds c.mu across st.Query.
func TestOnLineDoesNotHoldLocksDuringUsualQuery(t *testing.T) {
	now := monday1020.Add(-4 * time.Minute)
	a := newAppWith(t, sched.DefaultConfig(), func() time.Time { return now })
	a.usual.Store(usualEvery10(t))

	var queryCalls atomic.Int32
	a.usualQuery = func(st *usual.Store, stop string, qNow time.Time) []usual.Row {
		queryCalls.Add(1)
		if !a.matchMu.TryLock() {
			t.Errorf("a.matchMu is held while usualHeadway queries usual.Store")
		} else {
			a.matchMu.Unlock()
		}
		if !a.usualRows.mu.TryLock() {
			t.Errorf("usualCache.mu is held while usualHeadway queries usual.Store")
		} else {
			a.usualRows.mu.Unlock()
		}
		return st.Query(stop, qNow)
	}

	t01 := monday1020.Add(-10 * time.Minute)
	for ; !now.After(monday1020.Add(12 * time.Minute)); now = now.Add(30 * time.Second) {
		fix := now.Add(-5 * time.Second)
		a.onLine(sched.LinePoll{Line: "L", Started: now, Done: now, Routes: 1, Obs: []match.Obs{
			{Vehicle: telematics.Vehicle{VehNo: "a", RouteCode: "SH", Lat: 37.98, Lon: onSchedule(t01, fix), Heading: 90, Time: fix}, LineCode: "R1"},
			{Vehicle: telematics.Vehicle{VehNo: "b", RouteCode: "SH", Lat: 37.98, Lon: onSchedule(monday1020, fix), Heading: 90, Time: fix}, LineCode: "R1"},
		}})
	}
	if queryCalls.Load() == 0 {
		t.Fatal("expected usualQuery hook to be invoked during onLine")
	}
}

// TestConcurrentOnLineStopBoardsAndUsualReload exercises concurrent onLine polls,
// /v1/stops and /v2/stops requests, and usual.Store reloads under -race.
func TestConcurrentOnLineStopBoardsAndUsualReload(t *testing.T) {
	now := monday1020
	a := newAppWith(t, sched.DefaultConfig(), func() time.Time { return now })
	st := usualEvery10(t)
	a.usual.Store(st)

	var wg sync.WaitGroup
	stop := make(chan struct{})

	// Concurrent onLine polls.
	wg.Add(1)
	go func() {
		defer wg.Done()
		t01 := monday1020.Add(-10 * time.Minute)
		for i := 0; i < 30; i++ {
			cur := monday1020.Add(time.Duration(i*15) * time.Second)
			fix := cur.Add(-5 * time.Second)
			a.onLine(sched.LinePoll{Line: "L", Started: cur, Done: cur, Routes: 1, Obs: []match.Obs{
				{Vehicle: telematics.Vehicle{VehNo: "a", RouteCode: "SH", Lat: 37.98, Lon: onSchedule(t01, fix), Heading: 90, Time: fix}, LineCode: "R1"},
				{Vehicle: telematics.Vehicle{VehNo: "b", RouteCode: "SH", Lat: 37.98, Lon: onSchedule(monday1020, fix), Heading: 90, Time: fix}, LineCode: "R1"},
			}})
		}
		close(stop)
	}()

	// Concurrent HTTP stop-board readers.
	for r := 0; r < 2; r++ {
		wg.Add(1)
		go func(v2 bool) {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				if v2 {
					var s v2StopUsual
					v2get(t, a, "/v2/stops/"+esc("oasa:S3"), &s)
				} else {
					res, _ := get(t, a, "/v1/stops/S3")
					if res.StatusCode != 200 {
						t.Errorf("v1 status %d", res.StatusCode)
					}
				}
			}
		}(r == 0)
	}

	// Concurrent usual.Store reload.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			_ = st.Load(date(2026, 9, 28))
		}
	}()

	wg.Wait()
}

// usualLRUFixture opens an app with a usual store and a query hook counting lookups per stop.
func usualLRUFixture(t *testing.T, now *time.Time) (*App, map[string]int) {
	t.Helper()
	a := newAppWith(t, sched.DefaultConfig(), func() time.Time { return *now })
	a.usual.Store(usualEvery10(t))
	if a.usual.Load().Days() == 0 {
		t.Fatal("usual store has no days")
	}
	calls := map[string]int{}
	a.usualQuery = func(st *usual.Store, stop string, qNow time.Time) []usual.Row {
		calls[stop]++
		return []usual.Row{{Line: "L", Headsign: "EAST"}}
	}
	return a, calls
}

func TestUsualCacheLRUBoundsRows(t *testing.T) {
	now := monday1020
	a, calls := usualLRUFixture(t, &now)
	a.usualRows.maxEntries = 3

	for _, stop := range []string{"S1", "S2", "S3"} {
		a.usualHeadway(stop, "L", "EAST", now)
	}
	// Touch S1 so it is MRU and S2 becomes the LRU entry.
	a.usualHeadway("S1", "L", "EAST", now)
	if calls["S1"] != 1 {
		t.Fatalf("S1 queried %d times on refresh, want 1", calls["S1"])
	}
	a.usualHeadway("S4", "L", "EAST", now) // evicts S2

	a.usualRows.mu.Lock()
	n := len(a.usualRows.rows)
	_, hasS1 := a.usualRows.rows["S1"]
	_, hasS2 := a.usualRows.rows["S2"]
	_, hasS4 := a.usualRows.rows["S4"]
	a.usualRows.mu.Unlock()
	if n != 3 {
		t.Fatalf("cache has %d rows, want 3 (cap)", n)
	}
	if !hasS1 || !hasS4 || hasS2 {
		t.Fatalf("cache after S4: S1=%v S2=%v S4=%v; want S1 and S4 kept, S2 evicted", hasS1, hasS2, hasS4)
	}
	// S1 is MRU: re-querying it is a cache hit, no usualQuery call.
	a.usualHeadway("S1", "L", "EAST", now)
	if calls["S1"] != 1 {
		t.Errorf("S1 queried %d times, want 1 (cache hit)", calls["S1"])
	}
	// S2 was evicted: querying it calls usualQuery again and evicts the new LRU entry.
	a.usualHeadway("S2", "L", "EAST", now)
	if calls["S2"] != 2 {
		t.Errorf("S2 queried %d times, want 2 (re-query after eviction)", calls["S2"])
	}
	if got := len(a.usualRows.rows); got > 3 {
		t.Fatalf("cache has %d rows after re-query, want <= 3", got)
	}
}

func TestUsualCacheHourChangeResets(t *testing.T) {
	now := monday1020
	a, calls := usualLRUFixture(t, &now)
	a.usualRows.maxEntries = 3

	a.usualHeadway("S1", "L", "EAST", now)
	a.usualHeadway("S2", "L", "EAST", now)
	later := now.Add(time.Hour) // 11:20 local, a new local hour
	a.usualHeadway("S3", "L", "EAST", later)

	a.usualRows.mu.Lock()
	n := len(a.usualRows.rows)
	_, hasS1 := a.usualRows.rows["S1"]
	_, hasS2 := a.usualRows.rows["S2"]
	_, hasS3 := a.usualRows.rows["S3"]
	a.usualRows.mu.Unlock()
	if n != 1 || !hasS3 || hasS1 || hasS2 {
		t.Fatalf("cache after hour change: len=%d S1=%v S2=%v S3=%v; want only S3", n, hasS1, hasS2, hasS3)
	}
	// S1 was dropped on the hour change, so it must be queried again.
	a.usualHeadway("S1", "L", "EAST", later)
	if calls["S1"] != 2 {
		t.Errorf("S1 queried %d times after hour change, want 2", calls["S1"])
	}
}

func TestUsualCacheStoreChangeResets(t *testing.T) {
	now := monday1020
	a, calls := usualLRUFixture(t, &now)
	a.usualRows.maxEntries = 3

	a.usualHeadway("S1", "L", "EAST", now)
	a.usualHeadway("S2", "L", "EAST", now)
	a.usual.Store(usualEvery10(t)) // a different store pointer with the same training days
	a.usualHeadway("S3", "L", "EAST", now)

	a.usualRows.mu.Lock()
	n := len(a.usualRows.rows)
	_, hasS1 := a.usualRows.rows["S1"]
	_, hasS2 := a.usualRows.rows["S2"]
	_, hasS3 := a.usualRows.rows["S3"]
	a.usualRows.mu.Unlock()
	if n != 1 || !hasS3 || hasS1 || hasS2 {
		t.Fatalf("cache after store change: len=%d S1=%v S2=%v S3=%v; want only S3", n, hasS1, hasS2, hasS3)
	}
	// S1 was dropped on the store change, so it must be queried again.
	a.usualHeadway("S1", "L", "EAST", now)
	if calls["S1"] != 2 {
		t.Errorf("S1 queried %d times after store change, want 2", calls["S1"])
	}
}
