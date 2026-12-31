// Package notices contains official service cutoffs used to qualify timetable plans.
package notices

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"time"
)

//go:embed notices.json
var raw []byte
var records []record

type record struct {
	ID     string   `json:"id"`
	Title  string   `json:"title"`
	URL    string   `json:"url"`
	From   string   `json:"from"`
	Until  string   `json:"until"`
	After  string   `json:"after"`
	Modes  []string `json:"modes"`
	hour   int
	minute int
}

// Notice is a client-facing service cutoff. CutoffAt is an Athens instant.
type Notice struct {
	ID       string   `json:"id"`
	Title    string   `json:"title"`
	URL      string   `json:"url"`
	From     string   `json:"from"`
	Until    string   `json:"until"`
	CutoffAt int64    `json:"cutoff_at"`
	Modes    []string `json:"modes"`
}

func init() {
	if err := json.Unmarshal(raw, &records); err != nil {
		panic(err)
	}
	for i := range records {
		t, err := time.ParseInLocation("15:04", records[i].After, athens)
		if err != nil {
			panic(fmt.Errorf("notices: invalid cutoff %q: %w", records[i].After, err))
		}
		records[i].hour, records[i].minute = t.Hour(), t.Minute()
	}
}

var athens = func() *time.Location {
	l, err := time.LoadLocation("Europe/Athens")
	if err != nil {
		return time.FixedZone("EET", 2*60*60)
	}
	return l
}()

// For returns notices active on the requested Athens calendar day.
func For(day time.Time) []Notice {
	local := day.In(athens)
	date := local.Format(time.DateOnly)
	out := make([]Notice, 0, len(records))
	for _, r := range records {
		if r.ID == "" || r.Title == "" || r.URL == "" || r.From == "" || r.Until == "" || r.After == "" ||
			date < r.From || date > r.Until || len(r.Modes) == 0 {
			continue
		}
		cutoff := time.Date(local.Year(), local.Month(), local.Day(), r.hour, r.minute, 0, 0, athens)
		out = append(out, Notice{ID: r.ID, Title: r.Title, URL: r.URL, From: r.From, Until: r.Until,
			CutoffAt: cutoff.Unix(), Modes: append([]string(nil), r.Modes...)})
	}
	return out
}
