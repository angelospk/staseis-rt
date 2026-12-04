package main

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/rail"
	"github.com/angelospk/athens-transit-rt/internal/railgeo"
)

// The boarding stops: the stops of the STASY GTFS that trains call at, per station and line.
// The GTFS pathways link each platform node to them, so a router can walk from an entrance to
// the stop a trip boards at. STASY splits a platform by direction (Σύνταγμα M2 has stop ids 233
// and 234), so a platform node links to every stop of its line.
//
// data/metro/boarding.json is built from the STASY timetable by -refresh-boarding, because the
// timetable is 62 MB and the stop ids change rarely. data/metro/stasy-stops.txt is the
// stops.txt of the STASY GTFS cut down to those stops: the test checks every pathway end against it.

type Boarding struct {
	Source   string         `json:"source"`
	Modified string         `json:"modified"` // metadata_modified of the catalogue the stops come from
	Stops    []BoardingStop `json:"stops"`
}

type BoardingStop struct {
	StasyID   string `json:"stasy_id"`  // the /v2 Stop id of the station
	Line      string `json:"line"`      // M1, M2, M3
	StopID    string `json:"stop_id"`   // stop_id in the STASY GTFS
	Name      string `json:"name"`      // stop_name in the STASY GTFS
	Direction string `json:"direction"` // the headsign most trips have at this stop
}

// stasyKeyOf is the /v2 Stop id of a STASY stop name on the metro: folded words joined by '-'
// (internal/server stasyKey), then the id the name table renamed it to.
func stasyKeyOf(name string) string {
	words := strings.FieldsFunc(rail.Fold(name), func(r rune) bool { return r == ' ' || r == '/' || r == '-' })
	key := "stasy:" + strings.Join(words, "-") + "-metro"
	if to, ok := railgeo.STASYAlias(key); ok {
		return to
	}
	return key
}

// isTram is the rule of the /v2 stasy adapter (internal/server stasyMode): route_type 0, or no
// route_type and a short name that starts with T. Every other route is metro.
func isTram(r rail.STASYRoute) bool {
	return r.Type == 0 || r.Type < 0 && strings.HasPrefix(r.Short, "T")
}

// buildBoarding lists the metro stops of the timetable by station and line, and the cut-down
// stops.txt of exactly those stops.
func buildBoarding(f *rail.STASY, modified string) (*Boarding, []byte) {
	type key struct {
		stop int32
		line string
	}
	// heads counts the headsigns of the calls that go on; ends the headsigns of the trips that
	// end at the stop (a terminus platform where trains arrive and none leave).
	heads, ends := map[key]map[string]int{}, map[key]map[string]int{}
	for ti := int32(0); ti < int32(f.NumTrips()); ti++ {
		_, route, headsign := f.TripInfo(ti)
		r := f.Routes[route]
		if isTram(r) {
			continue
		}
		ts := f.TripStops(ti)
		for i, st := range ts {
			k := key{st.Stop, r.Short}
			m := heads
			if i == len(ts)-1 {
				m = ends
			}
			if m[k] == nil {
				m[k] = map[string]int{}
			}
			m[k][headsign]++
		}
	}
	for k, hs := range ends {
		if heads[k] == nil {
			heads[k] = hs
		}
	}
	b := &Boarding{Source: rail.DefaultSTASYCatalog, Modified: modified}
	used := map[int32]bool{}
	for k, hs := range heads {
		dir, best := "", 0
		for h, n := range hs {
			if n > best || (n == best && h < dir) {
				dir, best = h, n
			}
		}
		s := f.Stops[k.stop]
		b.Stops = append(b.Stops, BoardingStop{StasyID: stasyKeyOf(s.Name), Line: k.line, StopID: s.ID, Name: s.Name, Direction: dir})
		used[k.stop] = true
	}
	sort.Slice(b.Stops, func(i, j int) bool {
		x, y := b.Stops[i], b.Stops[j]
		if x.StasyID != y.StasyID {
			return x.StasyID < y.StasyID
		}
		if x.Line != y.Line {
			return x.Line < y.Line
		}
		return x.StopID < y.StopID
	})
	var idx []int32
	for i := range used {
		idx = append(idx, i)
	}
	sort.Slice(idx, func(i, j int) bool { return f.Stops[idx[i]].ID < f.Stops[idx[j]].ID })
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	_ = w.Write([]string{"stop_id", "stop_name", "stop_lat", "stop_lon"})
	for _, i := range idx {
		s := f.Stops[i]
		_ = w.Write([]string{s.ID, s.Name, strconv.FormatFloat(s.Lat, 'f', -1, 64), strconv.FormatFloat(s.Lon, 'f', -1, 64)})
	}
	w.Flush()
	return b, buf.Bytes()
}

// refreshBoarding rebuilds data/metro/boarding.json and stasy-stops.txt from the STASY GTFS in
// stasyDir; with no directory it downloads the files from the catalogue first.
func refreshBoarding(stasyDir, dataDir string) error {
	modified := ""
	if stasyDir == "" {
		tmp, err := os.MkdirTemp("", "stasy-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmp)
		if modified, err = downloadSTASY(tmp); err != nil {
			return err
		}
		stasyDir = tmp
	}
	f, err := rail.ParseSTASY(stasyDir)
	if err != nil {
		return err
	}
	b, snap := buildBoarding(f, modified)
	j, err := json.MarshalIndent(b, "", " ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dataDir, "boarding.json"), append(j, '\n'), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dataDir, "stasy-stops.txt"), snap, 0o644); err != nil {
		return err
	}
	fmt.Printf("%d boarding stops -> %s\n", len(b.Stops), filepath.Join(dataDir, "boarding.json"))
	return nil
}

// downloadSTASY fetches the GTFS text files of the catalogue (as internal/rail does) into dir
// and returns the catalogue's metadata_modified.
func downloadSTASY(dir string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	c := &http.Client{Timeout: 4 * time.Minute}
	get := func(u string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", rail.UserAgent)
		resp, err := c.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			return nil, fmt.Errorf("GET %s: HTTP %d", u, resp.StatusCode)
		}
		return resp, nil
	}
	resp, err := get(rail.DefaultSTASYCatalog)
	if err != nil {
		return "", err
	}
	var p struct {
		Result struct {
			MetadataModified string `json:"metadata_modified"`
			Resources        []struct {
				URL string `json:"url"`
			} `json:"resources"`
		} `json:"result"`
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&p)
	resp.Body.Close()
	if err != nil {
		return "", err
	}
	wanted := map[string]bool{"stops.txt": true, "routes.txt": true, "trips.txt": true, "stop_times.txt": true, "calendar.txt": true, "calendar_dates.txt": true}
	got := 0
	for _, r := range p.Result.Resources {
		u, err := url.Parse(strings.TrimSpace(r.URL))
		if err != nil || !wanted[path.Base(u.Path)] {
			continue
		}
		resp, err := get(r.URL)
		if err != nil {
			return "", err
		}
		out, err := os.Create(filepath.Join(dir, path.Base(u.Path)))
		if err != nil {
			resp.Body.Close()
			return "", err
		}
		_, err = io.Copy(out, io.LimitReader(resp.Body, 256<<20))
		resp.Body.Close()
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return "", err
		}
		got++
	}
	if got < 4 {
		return "", fmt.Errorf("catalogue lists %d of the GTFS files, want at least 4", got)
	}
	return p.Result.MetadataModified, nil
}

// checkBoarding refuses a boarding table that does not match the platforms: a platform with no
// stop to board at, or stops for a station or line the access data does not have.
func checkBoarding(a *Access, b *Boarding) error {
	have := map[string]bool{}
	for _, s := range b.Stops {
		have[s.StasyID+"|"+s.Line] = true
	}
	want := map[string]bool{}
	for _, s := range a.Stations {
		for _, p := range s.Platforms {
			k := s.StasyID + "|" + p.Line
			want[k] = true
			if !have[k] {
				return fmt.Errorf("%s %s: no STASY boarding stop in boarding.json (run -refresh-boarding)", s.NameEl, p.Line)
			}
		}
	}
	for k := range have {
		if !want[k] {
			return fmt.Errorf("boarding.json has stops for %s, which has no platform in the access data (run -refresh-boarding, then add the station to depths.json)", k)
		}
	}
	return nil
}
