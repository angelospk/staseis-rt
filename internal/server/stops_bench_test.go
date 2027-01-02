package server

import (
	"compress/gzip"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/geo"
	"github.com/angelospk/athens-transit-rt/internal/gtfs"
	"github.com/angelospk/athens-transit-rt/internal/gtfs/gtfstest"
	"github.com/angelospk/athens-transit-rt/internal/history"
	"github.com/angelospk/athens-transit-rt/internal/livespeed"
	"github.com/angelospk/athens-transit-rt/internal/segspeed"
)

func benchRoute10km() (*geo.Polyline, []float64) {
	const nVerts = 501
	pts := make([][2]float64, nVerts)
	x, y := 0.0, 0.0
	for i := 0; i < nVerts; i++ {
		pts[i] = [2]float64{x, y}
		switch (i / 25) % 4 {
		case 0:
			x += 20
		case 1:
			y += 20
		case 2:
			x += 14.142135623730951
			y += 14.142135623730951
		case 3:
			x += 20
		}
	}
	line := geo.NewPolyline(pts)
	const nStops = 26
	stops := make([]float64, nStops)
	step := line.Length() / float64(nStops-1)
	for i := range stops {
		stops[i] = float64(i) * step
	}
	return line, stops
}

func benchSegspeedTable10km(b *testing.B, at time.Time, shape string) *segspeed.Table {
	b.Helper()
	dir := b.TempDir()
	start := at.Add(-7 * 24 * time.Hour).Truncate(time.Hour)
	var sb strings.Builder
	sb.WriteString(history.Header)
	for _, v := range []string{"h1", "h2"} {
		for i := 0; i <= 105; i++ {
			fmt.Fprintf(&sb, "%d,L,%s,%s,37980000,23720000,bench,T,%s,%d,0,,\n",
				start.Unix()+int64(i*20), shape, v, shape, i*100)
		}
	}
	f, err := os.Create(filepath.Join(dir, start.UTC().Format("2006-01-02T15")+".csv.gz"))
	if err != nil {
		b.Fatal(err)
	}
	zw := gzip.NewWriter(f)
	if _, err := zw.Write([]byte(sb.String())); err != nil {
		b.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		b.Fatal(err)
	}
	if err := f.Close(); err != nil {
		b.Fatal(err)
	}
	tab, err := segspeed.Build(dir, gtfs.Athens, at.Add(-14*24*time.Hour), at, "bench")
	if err != nil || tab.Shapes() != 1 {
		b.Fatalf("segspeed.Build: err=%v shapes=%d", err, tab.Shapes())
	}
	return tab
}

func populateLiveGrid(line *geo.Polyline, from, to float64, now int64) *livespeed.Grid {
	g := livespeed.New()
	for _, veh := range []string{"v1", "v2", "v3"} {
		for s := from; s < to; s += 200 {
			end := min(to, s+200)
			if end-s < 25 {
				continue
			}
			g.Pass(veh, line, s, end, now-60, now-30)
		}
	}
	return g
}

var benchBoardTravelSink float64

func BenchmarkBoardTravel(b *testing.B) {
	f := gtfstest.StraightLine{Stops: 26, Trips: 6, First: 10 * 3600, Headway: 10, Leg: 2, Dwell: 20}.Feed(b)
	trip := f.Trip(0)
	shape := f.ShapeID(trip)
	line, stopAlong := benchRoute10km()
	g := &geo.Geometry{Line: line, StopAlong: stopAlong, FromShape: true}
	now := monday1020.Unix()
	slot := segspeed.Slot(monday1020, gtfs.Athens)
	from, to := stopAlong[0], stopAlong[len(stopAlong)-1]

	emptyRoads := livespeed.New()
	halfRoads := populateLiveGrid(line, from, (from+to)/2, now)
	allRoads := populateLiveGrid(line, from, to, now)
	tab := benchSegspeedTable10km(b, monday1020, shape)

	b.Run("NoSegspeed_NoLive", func(b *testing.B) {
		b.ReportAllocs()
		var sum float64
		for b.Loop() {
			sum += boardTravel(f, g, shape, nil, emptyRoads, now, slot, trip, from, to)
		}
		benchBoardTravelSink = sum
	})

	b.Run("NoSegspeed_HalfLive", func(b *testing.B) {
		b.ReportAllocs()
		var sum float64
		for b.Loop() {
			sum += boardTravel(f, g, shape, nil, halfRoads, now, slot, trip, from, to)
		}
		benchBoardTravelSink = sum
	})

	b.Run("NoSegspeed_AllLive", func(b *testing.B) {
		b.ReportAllocs()
		var sum float64
		for b.Loop() {
			sum += boardTravel(f, g, shape, nil, allRoads, now, slot, trip, from, to)
		}
		benchBoardTravelSink = sum
	})

	b.Run("WithSegspeed_AllLive", func(b *testing.B) {
		b.ReportAllocs()
		var sum float64
		for b.Loop() {
			sum += boardTravel(f, g, shape, tab, allRoads, now, slot, trip, from, to)
		}
		benchBoardTravelSink = sum
	})

	// 16 buses approaching a busy stop at staggered distances along the 10 km route.
	busFrom := make([]float64, 16)
	for i := range busFrom {
		busFrom[i] = float64(i) * (to / 20.0)
	}

	b.Run("BusyStop16Buses", func(b *testing.B) {
		b.ReportAllocs()
		var sum float64
		for b.Loop() {
			for _, bf := range busFrom {
				sum += boardTravel(f, g, shape, nil, halfRoads, now, slot, trip, bf, to)
			}
		}
		benchBoardTravelSink = sum
	})

	b.Run("BusyStop16Buses_Parallel", func(b *testing.B) {
		b.ReportAllocs()
		b.RunParallel(func(pb *testing.PB) {
			var sum float64
			for pb.Next() {
				for _, bf := range busFrom {
					sum += boardTravel(f, g, shape, nil, halfRoads, now, slot, trip, bf, to)
				}
			}
			if sum < 0 {
				b.Error("negative travel time")
			}
		})
	})
}
