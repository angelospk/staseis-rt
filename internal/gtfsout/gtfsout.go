// Package gtfsout writes the trip planner's input (internal/plan.Input, one per service day) as a
// GTFS zip, and serves it behind a bearer token (staseis-rt#206). The zip is for an outside
// planner that reads GTFS; it holds the trips the in-process planner would plan with.
package gtfsout

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/plan"
)

// Feed is what the planner's Input does not carry: the agency, names and colours, and walks.
// Nil functions give no name and no line data.
type Feed struct {
	AgencyID, AgencyName, AgencyURL string
	StopName                        func(id string) string // "" = the id is the name
	Line                            func(id string) LineInfo
	Transfers                       []Transfer
}

// LineInfo is the route data of a line id; colours are hex, with or without '#'.
type LineInfo struct{ Short, Long, Color, TextColor string }

// Transfer is a walk of Secs seconds between two stops (both ways need two rows).
type Transfer struct {
	From, To string
	Secs     int
}

// Counts are the sizes of one written feed. Skipped trips are invalid ones; Duplicates are trips
// whose Run id an earlier Input already wrote.
type Counts struct {
	Stops, Routes, Trips, StopTimes, Shapes, Skipped, Duplicates, Transfers int
}

// zipTime is the fixed modification time of every entry, so equal input gives equal bytes.
var zipTime = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)

type tripRef struct{ in, trip int }

func routeType(mode string) string {
	switch mode {
	case "trolley":
		return "11"
	case "metro":
		return "1"
	case "tram":
		return "0"
	case "suburban":
		return "2"
	}
	return "3"
}

func hms(s int32) string {
	return fmt.Sprintf("%02d:%02d:%02d", s/3600, s/60%60, s%60)
}

func trimHash(c string) string { return strings.TrimPrefix(c, "#") }

// valid tells whether a trip can be written: at least two calls, known stops, no negative time,
// no time that goes back.
func valid(in *plan.Input, t *plan.Trip) bool {
	if len(t.Times) < 2 {
		return false
	}
	prev := int32(0)
	for _, c := range t.Times {
		if c.Stop < 0 || int(c.Stop) >= len(in.Stops) || c.Arr < 0 || c.Dep < 0 || c.Dep < c.Arr || c.Arr < prev {
			return false
		}
		prev = c.Dep
	}
	return true
}

// Write writes the Inputs, in order, as one GTFS zip. An earlier Input wins for a Run id, a stop
// id or a shape that appears in several. The output depends on the input only.
func Write(w io.Writer, f Feed, days ...*plan.Input) (Counts, error) {
	var n Counts
	if len(days) == 0 {
		return n, errors.New("gtfsout: no service day")
	}
	for _, in := range days {
		if in == nil {
			return n, errors.New("gtfsout: nil service day")
		}
	}

	// Pass 1: pick the trips, and number routes, stops and shapes by first use.
	var trips []tripRef
	runs := map[string]bool{}
	routeIdx := map[string]int{}
	var routes []string // line ids
	var routeMode []string
	stopIdx := map[string]int{}
	var stops []plan.Stop
	shapeIdx := map[*[2]float64]int{}
	var shapes [][][2]float64
	shapeOf := map[tripRef]int{}
	for di, in := range days {
		for ti := range in.Trips {
			t := &in.Trips[ti]
			if !valid(in, t) {
				n.Skipped++
				continue
			}
			if runs[t.Run] {
				n.Duplicates++
				continue
			}
			runs[t.Run] = true
			ref := tripRef{di, ti}
			trips = append(trips, ref)
			if _, ok := routeIdx[t.Line]; !ok {
				routeIdx[t.Line] = len(routes)
				routes = append(routes, t.Line)
				routeMode = append(routeMode, t.Mode)
			}
			for _, c := range t.Times {
				s := in.Stops[c.Stop]
				if _, ok := stopIdx[s.ID]; !ok {
					stopIdx[s.ID] = len(stops)
					stops = append(stops, s)
				}
			}
			n.StopTimes += len(t.Times)
			if t.Shape >= 0 && int(t.Shape) < len(in.Shapes) && len(in.Shapes[t.Shape]) >= 2 {
				pts := in.Shapes[t.Shape]
				i, ok := shapeIdx[&pts[0]]
				if !ok {
					i = len(shapes)
					shapeIdx[&pts[0]] = i
					shapes = append(shapes, pts)
				}
				shapeOf[ref] = i
			}
		}
	}
	n.Trips, n.Routes, n.Stops, n.Shapes = len(trips), len(routes), len(stops), len(shapes)
	if n.Trips == 0 {
		return n, errors.New("gtfsout: no valid trip")
	}

	// Pass 2: stream the files.
	zw := zip.NewWriter(w)
	var werr error
	file := func(name string, fill func(cw *csv.Writer)) {
		if werr != nil {
			return
		}
		fw, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Modified: zipTime})
		if err != nil {
			werr = err
			return
		}
		cw := csv.NewWriter(fw)
		fill(cw)
		cw.Flush()
		if err := cw.Error(); err != nil {
			werr = err
		}
	}

	file("agency.txt", func(cw *csv.Writer) {
		cw.Write([]string{"agency_id", "agency_name", "agency_url", "agency_timezone"})
		cw.Write([]string{f.AgencyID, f.AgencyName, f.AgencyURL, "Europe/Athens"})
	})
	file("stops.txt", func(cw *csv.Writer) {
		cw.Write([]string{"stop_id", "stop_name", "stop_lat", "stop_lon"})
		for _, s := range stops {
			name := ""
			if f.StopName != nil {
				name = f.StopName(s.ID)
			}
			if name == "" {
				name = s.ID
			}
			cw.Write([]string{s.ID, name, strconv.FormatFloat(s.Lat, 'f', -1, 64), strconv.FormatFloat(s.Lon, 'f', -1, 64)})
		}
	})
	file("routes.txt", func(cw *csv.Writer) {
		cw.Write([]string{"route_id", "agency_id", "route_short_name", "route_long_name", "route_type", "route_color", "route_text_color"})
		for i, id := range routes {
			var li LineInfo
			if f.Line != nil {
				li = f.Line(id)
			}
			short := li.Short
			if short == "" {
				_, short, _ = strings.Cut(id, ":")
			}
			cw.Write([]string{id, f.AgencyID, short, li.Long, routeType(routeMode[i]), trimHash(li.Color), trimHash(li.TextColor)})
		}
	})
	file("trips.txt", func(cw *csv.Writer) {
		cw.Write([]string{"route_id", "service_id", "trip_id", "trip_headsign", "shape_id"})
		for _, r := range trips {
			t := &days[r.in].Trips[r.trip]
			shape := ""
			if i, ok := shapeOf[r]; ok {
				shape = "s" + strconv.Itoa(i+1)
			}
			cw.Write([]string{t.Line, service(days[r.in]), t.Run, t.Headsign, shape})
		}
	})
	file("stop_times.txt", func(cw *csv.Writer) {
		cw.Write([]string{"trip_id", "arrival_time", "departure_time", "stop_id", "stop_sequence"})
		for _, r := range trips {
			in := days[r.in]
			t := &in.Trips[r.trip]
			for k, c := range t.Times {
				cw.Write([]string{t.Run, hms(c.Arr), hms(c.Dep), in.Stops[c.Stop].ID, strconv.Itoa(k + 1)})
			}
		}
	})
	file("calendar.txt", func(cw *csv.Writer) {
		cw.Write([]string{"service_id", "monday", "tuesday", "wednesday", "thursday", "friday", "saturday", "sunday", "start_date", "end_date"})
	})
	file("calendar_dates.txt", func(cw *csv.Writer) {
		cw.Write([]string{"service_id", "date", "exception_type"})
		for _, in := range days {
			cw.Write([]string{service(in), service(in), "1"})
		}
	})
	file("shapes.txt", func(cw *csv.Writer) {
		cw.Write([]string{"shape_id", "shape_pt_lat", "shape_pt_lon", "shape_pt_sequence"})
		for i, pts := range shapes {
			id := "s" + strconv.Itoa(i+1)
			for k, p := range pts {
				cw.Write([]string{id, strconv.FormatFloat(p[0], 'f', -1, 64), strconv.FormatFloat(p[1], 'f', -1, 64), strconv.Itoa(k + 1)})
			}
		}
	})
	file("transfers.txt", func(cw *csv.Writer) {
		cw.Write([]string{"from_stop_id", "to_stop_id", "transfer_type", "min_transfer_time"})
		for _, t := range f.Transfers {
			_, a := stopIdx[t.From]
			_, b := stopIdx[t.To]
			if a && b {
				cw.Write([]string{t.From, t.To, "2", strconv.Itoa(t.Secs)})
				n.Transfers++
			}
		}
	})
	if werr != nil {
		return n, werr
	}
	return n, zw.Close()
}

// service is the service id of an Input: its day as YYYYMMDD.
func service(in *plan.Input) string { return strings.ReplaceAll(in.Day, "-", "") }

// Handler serves build's zip to a GET with "Authorization: Bearer <token>". Every other
// request, and every request when token is empty, gets an empty 404, so the path does not show.
// No answer may be cached: a cached 404 would hide the zip from the next, authorized request.
// One export runs at a time, through the write of its answer; another gets 503 at once. build
// gets the request's context.
func Handler(token string, build func(context.Context, io.Writer) error) http.Handler {
	var busy sync.Mutex
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if r.Method != http.MethodGet || token == "" || !ok || subtle.ConstantTimeCompare([]byte(got), []byte(token)) != 1 {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if !busy.TryLock() {
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		defer busy.Unlock()
		var buf bytes.Buffer
		if err := build(r.Context(), &buf); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/zip")
		w.Write(buf.Bytes())
	})
}
