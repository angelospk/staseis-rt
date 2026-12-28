// Package reliability computes a city's line reliability (scheduled trips not seen) from the
// backend's own day files. It is pure Go and is shared by the CLI and the MCP tool (rt#266,
// rt#267). The rules match web src/lib/stats.ts lineReliability() exactly.
package reliability

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/stats"
)

const (
	Version     = 1
	CityAthens  = "athens"
	Timezone    = stats.TZ
	MinMeasured = 20
	WindowDays  = 28
)

// File is the central reliability JSON (stats branch v1/reliability.json).
type File struct {
	Version     int    `json:"version"`
	City        string `json:"city"`
	GeneratedAt int64  `json:"generated_at"`
	Timezone    string `json:"timezone"`
	Window      Window `json:"window"`
	MinMeasured int    `json:"min_measured"`
	Days        []Day  `json:"days"`
	Lines       []Line `json:"lines"`
}

type Window struct {
	From       string `json:"from"`
	To         string `json:"to"`
	ListedDays int    `json:"listed_days"`
	UsedDays   int    `json:"used_days"`
}

type Day struct {
	Date    string   `json:"date"`
	DayType string   `json:"day_type"`
	Valid   bool     `json:"valid"`
	Reasons []string `json:"reasons"`
}

type Part struct {
	Days     int `json:"days"`
	Planned  int `json:"planned"`
	Measured int `json:"measured"`
	Missed   int `json:"missed"`
}

// BandParts is present only once a band has MinMeasured measured trips; bands under it are null.
type BandParts struct {
	Early   *Part `json:"early"`
	AMPeak  *Part `json:"am_peak"`
	Midday  *Part `json:"midday"`
	PMPeak  *Part `json:"pm_peak"`
	Evening *Part `json:"evening"`
}

type Line struct {
	Line    string     `json:"line"`
	Weekday *Part      `json:"weekday"`
	Weekend *Part      `json:"weekend"`
	Bands   *BandParts `json:"bands"`
}

type lineAgg struct {
	weekday, weekend Part
	bands            [5]Part
}

var bandNames = [5]string{stats.BandEarly, stats.BandAMPeak, stats.BandMidday, stats.BandPMPeak, stats.BandEvening}

func bandIndex(band string) int {
	for i, name := range bandNames {
		if name == band {
			return i
		}
	}
	return -1
}

// Compute builds the reliability file for the latest 28 listed day files in days. Only Athens is
// produced: its lines are planned from OASA's daily schedule.
func Compute(days []stats.Day, now time.Time) File {
	window := windowDays(days)
	f := File{
		Version: Version, City: CityAthens, GeneratedAt: now.Unix(), Timezone: Timezone,
		Window:      Window{ListedDays: len(window)},
		MinMeasured: MinMeasured, Days: make([]Day, 0, len(window)), Lines: []Line{},
	}
	if len(window) == 0 {
		return f
	}
	f.Window.From, f.Window.To = window[0].date, window[len(window)-1].date
	aggs := map[string]*lineAgg{}
	known := map[string]bool{}
	for i := range window {
		d := &window[i].day
		valid, reasons := stats.DayValidity(d, false)
		dayType := dayTypeOf(d.Date)
		if reasons == nil {
			reasons = []string{}
		}
		f.Days = append(f.Days, Day{Date: d.Date, DayType: dayType, Valid: valid, Reasons: reasons})
		if valid {
			f.Window.UsedDays++
		}
		if d.Trips == nil {
			continue
		}
		for _, row := range d.Trips.ByLine {
			if row.Line == "" {
				continue
			}
			known[row.Line] = true
			if !valid || row.ScheduleSource != stats.SourceDaily || row.Unmeasured != 0 || row.Run+row.Partial <= 0 {
				continue
			}
			measured := row.Planned - row.Unmeasured
			total := d.Trips.Planned - d.Trips.Unmeasured
			if measured <= 0 || row.Missed > measured || total <= 0 || float64(d.Trips.Missed)/float64(total) > 0.25 {
				continue
			}
			agg := aggs[row.Line]
			if agg == nil {
				agg = &lineAgg{}
				aggs[row.Line] = agg
			}
			part := &agg.weekday
			if dayType == "weekend" {
				part = &agg.weekend
			}
			part.Days++
			part.Planned += row.Planned
			part.Measured += measured
			part.Missed += row.Missed
			for _, b := range row.Bands {
				bi := bandIndex(b.Band)
				if bi < 0 || b.Planned <= 0 {
					continue
				}
				bm := b.Planned - b.Unmeasured
				if bm <= 0 || b.Missed > bm {
					continue
				}
				bp := &agg.bands[bi]
				bp.Days++
				bp.Planned += b.Planned
				bp.Measured += bm
				bp.Missed += b.Missed
			}
		}
	}
	ids := make([]string, 0, len(known))
	for id := range known {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		line := Line{Line: id}
		if agg := aggs[id]; agg != nil {
			if agg.weekday.Measured >= MinMeasured {
				p := agg.weekday
				line.Weekday = &p
			}
			if agg.weekend.Measured >= MinMeasured {
				p := agg.weekend
				line.Weekend = &p
			}
			line.Bands = bandParts(agg.bands)
		}
		f.Lines = append(f.Lines, line)
	}
	return f
}

func bandParts(bands [5]Part) *BandParts {
	var out BandParts
	hasAny := false
	for i := range bands {
		if bands[i].Measured < MinMeasured {
			continue
		}
		p := new(Part)
		*p = bands[i]
		hasAny = true
		switch i {
		case 0:
			out.Early = p
		case 1:
			out.AMPeak = p
		case 2:
			out.Midday = p
		case 3:
			out.PMPeak = p
		case 4:
			out.Evening = p
		}
	}
	if !hasAny {
		return nil
	}
	return &out
}

type datedDay struct {
	date string
	day  stats.Day
}

// windowDays sorts the days by date, deduplicates dates (last wins) and keeps the latest 28.
func windowDays(days []stats.Day) []datedDay {
	byDate := map[string]stats.Day{}
	for _, d := range days {
		if !validDate(d.Date) {
			continue
		}
		byDate[d.Date] = d
	}
	dates := make([]string, 0, len(byDate))
	for date := range byDate {
		dates = append(dates, date)
	}
	sort.Strings(dates)
	if len(dates) > WindowDays {
		dates = dates[len(dates)-WindowDays:]
	}
	out := make([]datedDay, 0, len(dates))
	for _, date := range dates {
		out = append(out, datedDay{date: date, day: byDate[date]})
	}
	return out
}

func validDate(date string) bool {
	t, err := time.Parse("2006-01-02", date)
	return err == nil && t.Format("2006-01-02") == date
}

func dayTypeOf(date string) string {
	t, err := time.Parse("2006-01-02", date)
	if err != nil {
		return "weekday"
	}
	if wd := t.Weekday(); wd == time.Saturday || wd == time.Sunday {
		return "weekend"
	}
	return "weekday"
}

// LoadDays reads the YYYY-MM-DD.json day files of dir, sorted by date. Other JSON files are
// ignored; a malformed or mismatched day file is an error so a publish keeps the previous file
// instead of silently shrinking the window.
func LoadDays(dir string) ([]stats.Day, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	days := []stats.Day{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		date := strings.TrimSuffix(e.Name(), ".json")
		if !validDate(date) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		var d stats.Day
		if err := json.Unmarshal(b, &d); err != nil {
			return nil, fmt.Errorf("%s: %w", e.Name(), err)
		}
		if d.Date != date || d.Version != stats.Version {
			return nil, fmt.Errorf("%s: date %q or version %d does not match", e.Name(), d.Date, d.Version)
		}
		days = append(days, d)
	}
	sort.Slice(days, func(i, j int) bool { return days[i].Date < days[j].Date })
	return days, nil
}
