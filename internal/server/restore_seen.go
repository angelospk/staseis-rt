package server

import (
	"compress/gzip"
	"encoding/csv"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/gtfs"
	"github.com/angelospk/athens-transit-rt/internal/history"
	"github.com/angelospk/athens-transit-rt/internal/stats"
)

const (
	historyHourLayout = "2006-01-02T15"
	restoreSeenBefore = int64(30 * time.Minute / time.Second)
	restoreSeenAfter  = int64(2 * time.Hour / time.Second)
)

type startFix struct {
	t     int64
	veh   string
	line  string
	shape int32
	sm    float64
}

// restoreToday replays today's fix history files (gzipped and plain) into a.seen (GTFS
// schedule seen flags) and a.starts (daily schedule run starts) so a restart or deploy does
// not wipe the trips already measured today. Only rows compatible with the active feed count.
func (a *App) restoreToday(histDir string) (seenCount, startCount int, err error) {
	w := a.world()
	if w == nil || w.feed == nil {
		return 0, 0, nil
	}
	entries, err := os.ReadDir(histDir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, 0, nil
		}
		return 0, 0, err
	}
	now := a.now()
	todayMidnight := gtfs.Midnight(now)
	todayDate := todayMidnight.Format(time.DateOnly)
	todayService := gtfs.ServiceDay(now)
	ver := w.versions

	fromHour := todayMidnight.Add(-stats.TripSlack).UTC().Truncate(time.Hour)
	toHour := now.UTC().Truncate(time.Hour)
	var files []string
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".csv.gz") && !strings.HasSuffix(name, ".csv") && !strings.HasSuffix(name, ".csv.part") {
			continue
		}
		hour, _, _ := strings.Cut(name, ".")
		t, err := time.Parse(historyHourLayout, hour)
		if err != nil || t.Before(fromHour) || t.After(toHour) {
			continue
		}
		files = append(files, filepath.Join(histDir, name))
	}
	if len(files) == 0 {
		return 0, 0, nil
	}
	sort.Strings(files)

	// Index active GTFS trips of today's service day with their valid time window, so an
	// overnight fix from yesterday's 24:10 run cannot mark today's 24:10 run seen.
	f := w.feed
	svcBase := todayService.Unix()
	tripWin := make(map[string][2]int64, len(f.Trips)/4)
	for i := range f.Trips {
		t := &f.Trips[i]
		if f.NumStops(t) == 0 || !f.ServiceActive(t.Service, todayService) {
			continue
		}
		start := svcBase + int64(f.Start(t)) - restoreSeenBefore
		end := svcBase + int64(f.End(t)) + restoreSeenAfter
		tripWin[t.ID] = [2]int64{start, end}
	}

	var shapeByID map[string]int32
	if a.starts != nil {
		shapeByID = make(map[string]int32, len(f.Shapes))
		for i := range f.Shapes {
			shapeByID[f.Shapes[i].ID] = int32(i)
		}
	}

	seenTrips := map[string]bool{}
	var startFixes []startFix
	nowUnix := now.Unix()
	dayStartUnix := todayMidnight.Unix()

	for _, p := range files {
		if rerr := readTodayHistoryFile(p, ver, nowUnix, dayStartUnix, tripWin, shapeByID, seenTrips, &startFixes); rerr != nil {
			a.log.Warn("seen/starts: skip history file", "file", filepath.Base(p), "err", rerr)
		}
	}

	if len(seenTrips) > 0 {
		a.seenMu.Lock()
		if a.seenDay != todayDate || a.seen == nil {
			a.seen, a.seenDay = map[string]bool{}, todayDate
		}
		for tid := range seenTrips {
			a.seen[tid] = true
		}
		seenCount = len(seenTrips)
		a.seenMu.Unlock()
	}

	if a.starts != nil && len(startFixes) > 0 {
		sort.SliceStable(startFixes, func(i, j int) bool {
			if startFixes[i].t != startFixes[j].t {
				return startFixes[i].t < startFixes[j].t
			}
			return startFixes[i].veh < startFixes[j].veh
		})
		shapeLen := map[int32]float64{}
		for _, fx := range startFixes {
			l, ok := shapeLen[fx.shape]
			if !ok {
				l = w.matcher.ShapeLine(fx.shape).Length()
				shapeLen[fx.shape] = l
			}
			if l <= 0 {
				continue
			}
			a.starts.observe(f, fx.veh, fx.line, fx.shape, fx.sm, l, time.Unix(fx.t, 0))
		}
		a.starts.mu.Lock()
		for _, ts := range a.starts.got {
			startCount += len(ts)
		}
		a.starts.mu.Unlock()
	}

	return seenCount, startCount, nil
}

func readTodayHistoryFile(
	path string, ver history.Versions,
	nowUnix, dayStartUnix int64,
	tripWin map[string][2]int64,
	shapeByID map[string]int32,
	seenTrips map[string]bool,
	startFixes *[]startFix,
) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()

	var rd io.Reader = file
	if strings.HasSuffix(path, ".gz") {
		zr, err := gzip.NewReader(file)
		if err != nil {
			return err
		}
		defer zr.Close()
		rd = zr
	}

	cr := csv.NewReader(rd)
	cr.FieldsPerRecord = -1
	cr.ReuseRecord = true

	hdr, err := cr.Read()
	if err != nil {
		if err == io.EOF {
			return nil
		}
		return err
	}
	idx := map[string]int{}
	for i, col := range hdr {
		idx[col] = i
	}
	iFixT, okFixT := idx["fix_t"]
	iLine, okLine := idx["line"]
	iVeh, okVeh := idx["veh"]
	iGTFS, okGTFS := idx["gtfs"]
	iTrip, okTrip := idx["trip_id"]
	iShape, okShape := idx["shape_id"]
	iSM, okSM := idx["s_m"]
	if !okFixT || !okGTFS || !okTrip {
		return nil
	}

	for {
		rec, err := cr.Read()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if iGTFS >= len(rec) || !ver.Matches(rec[iGTFS]) {
			continue
		}
		if iFixT >= len(rec) {
			continue
		}
		fixT, err := strconv.ParseInt(rec[iFixT], 10, 64)
		if err != nil || fixT > nowUnix {
			continue
		}
		if iTrip < len(rec) && rec[iTrip] != "" {
			tid := rec[iTrip]
			if win, ok := tripWin[tid]; ok && fixT >= win[0] && fixT <= win[1] {
				seenTrips[tid] = true
			}
		}
		if shapeByID != nil && okLine && okVeh && okShape && okSM && fixT >= dayStartUnix &&
			iLine < len(rec) && iVeh < len(rec) && iShape < len(rec) && iSM < len(rec) {
			shapeID := rec[iShape]
			smStr := rec[iSM]
			if shapeID == "" || smStr == "" || smStr == "-1" {
				continue
			}
			sIdx, ok := shapeByID[shapeID]
			if !ok {
				continue
			}
			sm, err := strconv.ParseFloat(smStr, 64)
			if err != nil || sm < 0 {
				continue
			}
			*startFixes = append(*startFixes, startFix{
				t:     fixT,
				veh:   rec[iVeh],
				line:  rec[iLine],
				shape: sIdx,
				sm:    sm,
			})
		}
	}
}
