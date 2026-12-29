package usual

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func buildBenchStore(b *testing.B, numDays, numStops int) (*Store, string, time.Time) {
	b.Helper()
	dir := b.TempDir()
	// Query on Wednesday 2026-11-04 08:30; write numDays preceding calendar days.
	qDate := date(2026, 11, 4)
	qNow := at(qDate, 8, 30)
	for offset := numDays; offset >= 1; offset-- {
		d := qDate.AddDate(0, 0, -offset)
		day := NewDay(d)
		for si := 0; si < numStops; si++ {
			stopID := fmt.Sprintf("S%05d", si)
			// 3 lines per stop, every 12 minutes from 06:00 to 23:00.
			for li := 0; li < 3; li++ {
				line := fmt.Sprintf("L%02d", li)
				headsign := fmt.Sprintf("DIR%d", li)
				for m := 6 * 60; m < 23*60; m += 12 {
					t := wallClock(d, m*60+li*120).Unix()
					day.Add(stopID, line, headsign, t)
				}
			}
		}
		if err := WriteDay(dir, day); err != nil {
			b.Fatal(err)
		}
	}
	s, err := OpenStore(dir)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(s.Close)
	return s, "S00042", qNow
}

func BenchmarkUsualStoreQuery(b *testing.B) {
	for _, days := range []int{7, 14, 28} {
		b.Run(fmt.Sprintf("%ddays", days), func(b *testing.B) {
			s, stop, now := buildBenchStore(b, days, 100)
			// Warm up once before timing.
			_ = s.Query(stop, now)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				rows := s.Query(stop, now)
				if len(rows) == 0 {
					b.Fatal("expected rows")
				}
			}
		})
	}
}

func BenchmarkUsualStoreLoad(b *testing.B) {
	dir := b.TempDir()
	d := date(2026, 11, 3)
	day := NewDay(d)
	for si := 0; si < 9000; si++ {
		stopID := fmt.Sprintf("S%05d", si)
		line := fmt.Sprintf("L%03d", si%200)
		headsign := fmt.Sprintf("HEADSIGN_%03d", si%200)
		day.Add(stopID, line, headsign, wallClock(d, 8*3600+si%60).Unix())
		day.Add(stopID, line, headsign, wallClock(d, 8*3600+600+si%60).Unix())
	}
	if err := WriteDay(dir, day); err != nil {
		b.Fatal(err)
	}
	s, err := OpenStore(dir)
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()

	b.Run("total", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if err := s.Load(d); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("lock_hold", func(b *testing.B) {
		// Pre-parse off-lock and measure only the s.mu.Lock() critical section (installDay).
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			b.StopTimer()
			f, err := os.Open(filepath.Join(dir, d.Format(dateLayout)+fileExt))
			if err != nil {
				b.Fatal(err)
			}
			parsed, err := readIndex(f, d)
			if err != nil {
				f.Close()
				b.Fatal(err)
			}
			b.StartTimer()
			old, _ := s.installDay(d, parsed)
			b.StopTimer()
			if old != nil {
				old.release()
			}
		}
	})
}
