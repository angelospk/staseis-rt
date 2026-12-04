package server

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"runtime/debug"
	"sort"
	"strings"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/gtfsout"
	"github.com/angelospk/athens-transit-rt/internal/metroaccess"
	"github.com/angelospk/athens-transit-rt/internal/plan"
)

// planExportPath serves the planner's input as a GTFS zip (staseis-rt#206) to a request with the
// export token; with no token configured it is a 404.
const planExportPath = "/internal/plan-gtfs.zip"

func (a *App) planExportHandler() http.Handler {
	return gtfsout.Handler(a.cfg.ExportToken, func(ctx context.Context, w io.Writer) error {
		if a.world() == nil {
			return errWarming
		}
		days, err := a.planExportInputs(ctx, a.now())
		if err != nil {
			a.log.Error("plan export: build failed", "err", err)
			return err
		}
		c, err := gtfsout.Write(w, a.planExportFeed(), days...)
		if err != nil {
			a.log.Error("plan export: write failed", "err", err)
			return err
		}
		a.log.Info("plan export", "days", len(days), "stops", c.Stops, "routes", c.Routes, "trips", c.Trips,
			"stop_times", c.StopTimes, "shapes", c.Shapes, "skipped", c.Skipped, "duplicates", c.Duplicates)
		return nil
	})
}

// planBoardFetch bounds the fetch of both suburban boards before an export: room for two cold
// fetches (8 s each, rail), so the budget never cuts one short (that would start the board's
// backoff), and with the build (~5 s in Athens) inside the server's 30 s write deadline.
const planBoardFetch = 20 * time.Second

// planExportInputs is the Input of the service day of now and of the next one. It first fetches
// the suburban boards of both days (the plan build only reads cached ones, staseis-rt#210); with
// a board missing it fails, so the refresh keeps the last good feed instead of one without
// trains. Then it holds the planner's build lock so it never runs next to a plan build.
func (a *App) planExportInputs(ctx context.Context, now time.Time) (days []*plan.Input, err error) {
	noon := planNoon(now)
	if s := a.subAdapter(); s != nil {
		fctx, cancel := context.WithTimeout(ctx, planBoardFetch)
		defer cancel()
		for i := range 2 {
			if _, _, ok := s.board.Board(fctx, noon.AddDate(0, 0, i)); !ok {
				return nil, fmt.Errorf("plan export: no suburban board of %s", noon.AddDate(0, 0, i).Format(time.DateOnly))
			}
		}
	}
	if err := ctx.Err(); err != nil { // the client left: no build for nobody
		return nil, err
	}
	a.planner.buildMu.Lock()
	defer a.planner.buildMu.Unlock()
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("plan export: %v\n%s", r, debug.Stack())
		}
	}()
	for i := range 2 {
		in, _ := a.planInput(noon.AddDate(0, 0, i))
		days = append(days, in)
	}
	return days, nil
}

func (a *App) planExportFeed() gtfsout.Feed {
	f := gtfsout.Feed{
		AgencyID: a.city.ID, AgencyName: a.city.ID, AgencyURL: "https://staseis.gr",
		StopName: func(id string) string {
			if ad := a.adapter(id); ad != nil {
				if st, err := ad.Stop(id); err == nil {
					return st.Name
				}
			}
			return ""
		},
		Line: func(id string) gtfsout.LineInfo {
			if ad := a.adapter(id); ad != nil {
				if l, err := ad.LineInfo(id); err == nil {
					li := gtfsout.LineInfo{Long: l.Name, Color: strings.TrimPrefix(l.Color, "#"),
						TextColor: strings.TrimPrefix(l.TextColor, "#")}
					if l.Label != nil {
						li.Short = *l.Label
					}
					return li
				}
			}
			return gtfsout.LineInfo{}
		},
	}
	if a.city.ID == "athens" {
		f.Transfers = metroInterchanges()
	}
	return f
}

// metroAccessOf is the metro enter/exit times of a city for MOTIS plans (nil: none known).
func metroAccessOf(city string) func(string) (int, int, bool) {
	if city != "athens" {
		return nil
	}
	if d := metroaccess.Default(); d != nil {
		return d.Access
	}
	return nil
}

// metroInterchanges: the change time of each Athens metro interchange (staseis-rt#204), as a
// transfer of the station to itself, sorted by station.
func metroInterchanges() []gtfsout.Transfer {
	d := metroaccess.Default()
	if d == nil {
		return nil
	}
	var out []gtfsout.Transfer
	for id, s := range d.Interchanges() {
		// Rounded up to a whole minute: MOTIS keeps minutes and would cut 200 s to 3 min.
		out = append(out, gtfsout.Transfer{From: id, To: id, Secs: (s + 59) / 60 * 60})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].From < out[j].From })
	return out
}
