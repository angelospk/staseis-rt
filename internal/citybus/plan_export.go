package citybus

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/gtfsout"
	"github.com/angelospk/athens-transit-rt/internal/plan"
)

// planExportPath serves the planner's input of the city as a GTFS zip (staseis-rt#206).
const planExportPath = "/internal/plan-gtfs.zip"

func (c *City) planExportHandler(token string) http.Handler {
	return gtfsout.Handler(token, func(_ context.Context, w io.Writer) error {
		c.mu.Lock()
		m := c.model
		c.mu.Unlock()
		if m == nil {
			return errors.New("no static model yet")
		}
		days, err := planExportInputs(m, c.Conf.ID, c.now())
		if err != nil {
			c.log.Error("plan export: build failed", "err", err)
			return err
		}
		n, err := gtfsout.Write(w, planExportFeed(m, c.Conf), days...)
		if err != nil {
			c.log.Error("plan export: write failed", "err", err)
			return err
		}
		c.log.Info("plan export", "days", len(days), "stops", n.Stops, "routes", n.Routes, "trips", n.Trips,
			"stop_times", n.StopTimes, "shapes", n.Shapes, "skipped", n.Skipped, "duplicates", n.Duplicates)
		return nil
	})
}

// planExportInputs is the Input of the Athens service day of now (03:00 to 03:00) and of the next,
// both from the one model m, so a reload never mixes two timetables in one zip.
func planExportInputs(m *Model, city string, now time.Time) ([]*plan.Input, error) {
	d := now.In(athensLoc)
	if d.Hour() < planFrom {
		d = d.AddDate(0, 0, -1)
	}
	var days []*plan.Input
	for i := range 2 {
		in, _, err := planInput(m, city, d.AddDate(0, 0, i).Format(time.DateOnly))
		if err != nil {
			return nil, err
		}
		days = append(days, in)
	}
	return days, nil
}

// planExportFeed names stops and lines from the model; ids are "<city>:<code>".
func planExportFeed(m *Model, conf Conf) gtfsout.Feed {
	code := func(id string) string { return strings.TrimPrefix(id, conf.ID+":") }
	return gtfsout.Feed{
		AgencyID: conf.ID, AgencyName: conf.Name, AgencyURL: "https://staseis.gr",
		StopName: func(id string) string {
			if s := m.Stops[code(id)]; s != nil {
				return s.Name
			}
			return ""
		},
		Line: func(id string) gtfsout.LineInfo {
			if l := m.LineByCode[code(id)]; l != nil {
				return gtfsout.LineInfo{Short: l.Code, Long: l.Name, Color: l.Color, TextColor: l.TextColor}
			}
			return gtfsout.LineInfo{}
		},
	}
}
