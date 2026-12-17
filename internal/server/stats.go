package server

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/gtfs"
	"github.com/angelospk/athens-transit-rt/internal/stats"
)

const (
	statsIndexMaxAge = 600
	statsDayMaxAge   = 86400 // a day file never changes once written
)

func (a *App) statsDir() string { return filepath.Join(a.cfg.StateDir, "stats") }

// dailyStats sums finished days of the fix history (internal/stats), at start and then hourly.
func (a *App) dailyStats(ctx context.Context) {
	loc, err := time.LoadLocation(stats.TZ)
	if err != nil {
		a.log.Warn("stats: no time zone", "err", err)
		return
	}
	tick := time.NewTicker(time.Hour)
	defer tick.Stop()
	for {
		days, err := stats.Run(filepath.Join(a.cfg.StateDir, "history"), a.statsDir(), loc, a.now(), false, a.statsPlan)
		if len(days) > 0 {
			a.log.Info("stats: wrote days", "days", days)
		}
		if err != nil {
			a.log.Warn("stats", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// statsPlan is the schedule of a local day from the feed in use, or from the archived daily
// schedules when the feed has expired (DailyPlan); in Thessaloniki its GTFS trips also give the
// headways (stats.Plan.GTFSHeadways). It builds its own matcher: the world's is not
// safe for use from this goroutine.
func (a *App) statsPlan(date string) (*stats.Plan, error) {
	w := a.world()
	if w == nil {
		return nil, errors.New("no static feed yet")
	}
	loc, err := time.LoadLocation(stats.TZ)
	if err != nil {
		return nil, err
	}
	p, err := CityDailyPlan(a.city, w.feed, worldVersion(w), date, loc, a.dailyArchiveDir())
	if err == nil {
		p.Versions = w.versions
	}
	return p, err
}

// CityDailyPlan is DailyPlan plus the city's own stats switches. serve and `atrt stats` both
// build their plan with it, so a --force rerun writes the same days as the live run (#183).
func CityDailyPlan(city City, f *gtfs.Feed, version, date string, loc *time.Location, dir string) (*stats.Plan, error) {
	p, err := DailyPlan(f, version, date, loc, dir)
	if err == nil && city.ID == "thessaloniki" {
		p.GTFSHeadways = true // OASTH has no daily schedule: headways from the GTFS trips (#164)
	}
	return p, err
}

// GET /v1/stats: the list of days with statistics.
func (a *App) handleStatsIndex(w http.ResponseWriter, r *http.Request) {
	a.serveStatsFile(w, filepath.Join(a.statsDir(), "index.json"), statsIndexMaxAge)
}

// GET /v1/stats/days/{date}: one day (YYYY-MM-DD, Europe/Athens); not_found before stats.FirstDay.
func (a *App) handleStatsDay(w http.ResponseWriter, r *http.Request) {
	date := r.PathValue("date")
	if _, _, err := stats.Bounds(date, time.UTC); err != nil {
		writeJSON(w, http.StatusBadRequest, unknownMaxAge, map[string]string{"error": "bad_date"})
		return
	}
	if date < stats.FirstDay {
		writeJSON(w, http.StatusNotFound, unknownMaxAge, map[string]string{"error": "not_found"})
		return
	}
	a.serveStatsFile(w, filepath.Join(a.statsDir(), "days", date+".json"), statsDayMaxAge)
}

func (a *App) serveStatsFile(w http.ResponseWriter, path string, maxAge int) {
	b, err := os.ReadFile(path)
	if err != nil {
		writeJSON(w, http.StatusNotFound, unknownMaxAge, map[string]string{"error": "not_found"})
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age="+strconv.Itoa(maxAge))
	w.Write(b)
}
