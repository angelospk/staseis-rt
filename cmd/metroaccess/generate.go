package main

import (
	"fmt"
	"slices"
	"sort"

	"github.com/angelospk/athens-transit-rt/internal/railgeo"
)

// ---- input: seed/stations.json of exodoi.staseis.gr (OpenStreetMap, ODbL) ----

type StationsFile struct {
	Generated string `json:"generated"`
	Source    string `json:"source"`
	Lines     map[string]struct {
		Stations []int64 `json:"stations"`
	} `json:"lines"`
	Stations []InStation `json:"stations"`
}

type InStation struct {
	ID        int64        `json:"id"`
	Name      string       `json:"name"`
	NameEn    string       `json:"name_en"`
	Lat       float64      `json:"lat"`
	Lon       float64      `json:"lon"`
	Lines     []string     `json:"lines"`
	Entrances []InEntrance `json:"entrances"`
}

type InEntrance struct {
	ID         int64   `json:"id"`
	Lat        float64 `json:"lat"`
	Lon        float64 `json:"lon"`
	Name       string  `json:"name"`
	Wheelchair string  `json:"wheelchair"`
	Elevator   bool    `json:"elevator"`
	Flag       *string `json:"flag"`
}

// ---- input: data/metro/depths.json, checked in ----

type DepthsFile struct {
	Note      string       `json:"note,omitempty"`
	Stations  []DepthEntry `json:"stations"`
	Transfers []TransferIn `json:"transfers"`
}

type DepthEntry struct {
	OSMID     int64                `json:"osm_id"`
	NameEl    string               `json:"name_el"`
	StasyID   string               `json:"stasy_id"`
	Platforms map[string]PlatDepth `json:"platforms"`
}

type PlatDepth struct {
	DepthM      float64 `json:"depth_m"`
	DepthSource string  `json:"depth_source"` // "sourced" or "estimate"
	Source      string  `json:"source,omitempty"`
	Note        string  `json:"note,omitempty"`
}

type TransferIn struct {
	StasyID    string   `json:"stasy_id"`
	Lines      []string `json:"lines"`
	ConcourseM float64  `json:"concourse_m"`
	CorridorM  float64  `json:"corridor_m"`
	Note       string   `json:"note,omitempty"`
}

// ---- output: data/metro/access.json ----

type Access struct {
	Generated   string     `json:"generated"` // the date of the input file
	Source      string     `json:"source"`
	InputSHA256 string     `json:"input_sha256"`
	Model       ModelInfo  `json:"model"`
	Stations    []Station  `json:"stations"`
	Transfers   []Transfer `json:"transfers"`
}

type ModelInfo struct {
	WalkSpeedMS     float64 `json:"walk_speed_m_s"`
	Detour          float64 `json:"detour"`
	BoxRadiusM      float64 `json:"box_radius_m"`
	VerticalSpeedMS float64 `json:"vertical_speed_m_s"`
	MinVerticalM    float64 `json:"min_vertical_m"`
	GateInS         int     `json:"gate_in_s"`
	GateOutS        int     `json:"gate_out_s"`
	PlatformS       int     `json:"platform_s"`
	FallbackDistM   float64 `json:"fallback_entrance_dist_m"` // for a station with no mapped entrance
}

type Station struct {
	OSMID        int64      `json:"osm_id"`
	StasyID      string     `json:"stasy_id"`
	NameEl       string     `json:"name_el"`
	NameEn       string     `json:"name_en"`
	Lat          float64    `json:"lat"`
	Lon          float64    `json:"lon"`
	Lines        []string   `json:"lines"`
	DepthM       float64    `json:"depth_m"`      // of the deepest platform
	DepthSource  string     `json:"depth_source"` // of that platform
	Platforms    []Platform `json:"platforms"`
	Entrances    []Entrance `json:"entrances"`
	EnterSMedian int        `json:"enter_s_median"` // deepest platform
	ExitSMedian  int        `json:"exit_s_median"`
}

type Platform struct {
	Line         string  `json:"line"`
	DepthM       float64 `json:"depth_m"`
	DepthSource  string  `json:"depth_source"`
	Source       string  `json:"source,omitempty"`
	Note         string  `json:"note,omitempty"`
	EnterSMedian int     `json:"enter_s_median"`
	ExitSMedian  int     `json:"exit_s_median"`
}

type Entrance struct {
	OSMID      int64   `json:"osm_id"`
	Lat        float64 `json:"lat"`
	Lon        float64 `json:"lon"`
	Name       string  `json:"name"`
	Wheelchair string  `json:"wheelchair,omitempty"`
	Elevator   bool    `json:"elevator,omitempty"`
	DistM      int     `json:"dist_station_m"`
	EnterS     int     `json:"enter_s"` // to the deepest platform
	ExitS      int     `json:"exit_s"`
	// ByLine is set at a station of two lines: the times to each platform.
	ByLine map[string]LineTimes `json:"by_line,omitempty"`
}

type LineTimes struct {
	EnterS int `json:"enter_s"`
	ExitS  int `json:"exit_s"`
}

type Transfer struct {
	Station   string  `json:"station"` // stasy Stop id
	NameEl    string  `json:"name_el"`
	FromLine  string  `json:"from_line"`
	ToLine    string  `json:"to_line"`
	TransferS int     `json:"transfer_s"`
	CorridorM float64 `json:"corridor_m"`
	VerticalM float64 `json:"vertical_m"`
	Source    string  `json:"source"` // "estimate": no timed figure is published
	Note      string  `json:"note,omitempty"`
}

// generate builds the access data. It refuses an input that the checked-in depths do not cover:
// a new station, a new line at a station, a new interchange or an unknown stasy id needs a
// person to add its depth first.
func generate(in *StationsFile, d *DepthsFile, sha string) (*Access, error) {
	cp := *in // the stations in OSM id order, so the input order never changes the output
	cp.Stations = sortedStations(in.Stations)
	in = &cp
	depth := map[int64]DepthEntry{}
	for _, e := range d.Stations {
		depth[e.OSMID] = e
	}
	byOSM := map[int64]InStation{}
	for _, s := range in.Stations {
		byOSM[s.ID] = s
	}

	// Station order: line by line as OSM lists them, an interchange once.
	var order []int64
	seen := map[int64]bool{}
	for _, l := range sortedKeys(in.Lines) {
		for _, id := range in.Lines[l].Stations {
			if !seen[id] {
				seen[id] = true
				order = append(order, id)
			}
		}
	}
	for _, s := range in.Stations { // a station on no line list still counts
		if !seen[s.ID] {
			seen[s.ID] = true
			order = append(order, s.ID)
		}
	}

	// The fallback walk of a station with no mapped entrance: the median over all the others.
	var dists []float64
	for _, s := range in.Stations {
		for _, e := range s.Entrances {
			if !dropped(e) {
				dists = append(dists, distM(s.Lat, s.Lon, e.Lat, e.Lon))
			}
		}
	}
	fallback := float64(int(medianF(dists)))

	out := &Access{
		Generated: in.Generated, Source: in.Source, InputSHA256: sha,
		Model: ModelInfo{WalkSpeedMS: walkSpeed, Detour: detour, BoxRadiusM: boxRadiusM, VerticalSpeedMS: vertSpeed,
			MinVerticalM: minVerticalM, GateInS: gateInS, GateOutS: gateOutS, PlatformS: platformS, FallbackDistM: fallback},
	}
	for _, id := range order {
		s := byOSM[id]
		de, ok := depth[id]
		if !ok {
			return nil, fmt.Errorf("no depth for OSM station %d %q (lines %v): add it to depths.json", id, s.Name, s.Lines)
		}
		st, err := buildStation(s, de, fallback)
		if err != nil {
			return nil, err
		}
		out.Stations = append(out.Stations, st)
	}

	for _, e := range d.Stations {
		if byOSM[e.OSMID].ID == 0 {
			return nil, fmt.Errorf("depths.json has OSM station %d (%s) that stations.json lacks: remove it", e.OSMID, e.NameEl)
		}
	}

	tr, err := buildTransfers(out.Stations, d)
	if err != nil {
		return nil, err
	}
	out.Transfers = tr
	return out, nil
}

func dropped(e InEntrance) bool { return e.Flag != nil && *e.Flag == "likely_duplicate" }

func buildStation(s InStation, de DepthEntry, fallback float64) (Station, error) {
	if _, ok := railgeo.STASYStopName(de.StasyID); !ok {
		return Station{}, fmt.Errorf("%s: stasy id %q is not in internal/railgeo/stasy_stops.json", s.Name, de.StasyID)
	}
	st := Station{OSMID: s.ID, StasyID: de.StasyID, NameEl: s.Name, NameEn: s.NameEn, Lat: s.Lat, Lon: s.Lon, Lines: slices.Clone(s.Lines), Entrances: []Entrance{}}
	if st.NameEn == "" {
		if n, ok := railgeo.STASYStopName(de.StasyID); ok && n.NameEn != nil {
			st.NameEn = *n.NameEn
		}
	}
	if len(s.Lines) == 0 {
		return st, fmt.Errorf("%s: the station has no line", s.Name)
	}
	if len(de.Platforms) != len(s.Lines) {
		return st, fmt.Errorf("%s: depths.json has %d platforms, the station has lines %v", s.Name, len(de.Platforms), s.Lines)
	}
	deepest := ""
	for _, l := range s.Lines {
		p, ok := de.Platforms[l]
		if !ok {
			return st, fmt.Errorf("%s: no platform depth for line %s", s.Name, l)
		}
		if p.DepthSource != "sourced" && p.DepthSource != "estimate" {
			return st, fmt.Errorf("%s %s: depth_source %q, want sourced or estimate", s.Name, l, p.DepthSource)
		}
		if p.DepthSource == "sourced" && p.Source == "" {
			return st, fmt.Errorf("%s %s: a sourced depth needs its source URL", s.Name, l)
		}
		if p.DepthM < 0 || p.DepthM > 60 {
			return st, fmt.Errorf("%s %s: depth %v m", s.Name, l, p.DepthM)
		}
		if deepest == "" || p.DepthM > de.Platforms[deepest].DepthM {
			deepest = l
		}
	}
	st.DepthM, st.DepthSource = de.Platforms[deepest].DepthM, de.Platforms[deepest].DepthSource

	enters := map[string][]float64{} // raw seconds: the median rounds once, at the end
	exits := map[string][]float64{}
	for _, e := range s.Entrances {
		if dropped(e) {
			continue
		}
		dist := distM(s.Lat, s.Lon, e.Lat, e.Lon)
		en := Entrance{OSMID: e.ID, Lat: e.Lat, Lon: e.Lon, Name: e.Name, Wheelchair: e.Wheelchair, Elevator: e.Elevator,
			DistM: int(dist + 0.5), EnterS: enterS(dist, st.DepthM), ExitS: exitS(dist, st.DepthM)}
		if len(s.Lines) > 1 {
			en.ByLine = map[string]LineTimes{}
		}
		for _, l := range s.Lines {
			rawIn, rawOut := rawEnterS(dist, de.Platforms[l].DepthM), rawExitS(dist, de.Platforms[l].DepthM)
			if en.ByLine != nil {
				en.ByLine[l] = LineTimes{EnterS: round5(rawIn), ExitS: round5(rawOut)}
			}
			enters[l] = append(enters[l], rawIn)
			exits[l] = append(exits[l], rawOut)
		}
		if err := checkS(s.Name+" entrance enter_s", en.EnterS); err != nil {
			return st, err
		}
		if err := checkS(s.Name+" entrance exit_s", en.ExitS); err != nil {
			return st, err
		}
		st.Entrances = append(st.Entrances, en)
	}
	sort.Slice(st.Entrances, func(i, j int) bool { return st.Entrances[i].OSMID < st.Entrances[j].OSMID })

	for _, l := range s.Lines {
		p := de.Platforms[l]
		pl := Platform{Line: l, DepthM: p.DepthM, DepthSource: p.DepthSource, Source: p.Source, Note: p.Note}
		if len(s.Entrances) == 0 || len(enters[l]) == 0 {
			pl.EnterSMedian, pl.ExitSMedian = enterS(fallback, p.DepthM), exitS(fallback, p.DepthM)
		} else {
			pl.EnterSMedian, pl.ExitSMedian = round5(medianF(enters[l])), round5(medianF(exits[l]))
		}
		if err := checkS(s.Name+" "+l+" enter_s_median", pl.EnterSMedian); err != nil {
			return st, err
		}
		st.Platforms = append(st.Platforms, pl)
		if l == deepest {
			st.EnterSMedian, st.ExitSMedian = pl.EnterSMedian, pl.ExitSMedian
		}
	}
	return st, nil
}

// buildTransfers makes both directions of each change in depths.json, and refuses an
// interchange (a station of 2 lines, or 2 OSM stations with one stasy id) it does not list.
func buildTransfers(stations []Station, d *DepthsFile) ([]Transfer, error) {
	type key struct{ stasy, line string }
	plat := map[key]Platform{}
	name := map[string]string{}
	lines := map[string]map[string]bool{}
	for _, s := range stations {
		name[s.StasyID] = s.NameEl
		if lines[s.StasyID] == nil {
			lines[s.StasyID] = map[string]bool{}
		}
		for _, p := range s.Platforms {
			plat[key{s.StasyID, p.Line}] = p
			lines[s.StasyID][p.Line] = true
		}
	}
	have := map[string]bool{}
	var out []Transfer
	for _, t := range d.Transfers {
		if len(t.Lines) != 2 || t.Lines[0] >= t.Lines[1] {
			return nil, fmt.Errorf("transfer at %s: lines %v, want two sorted lines", t.StasyID, t.Lines)
		}
		a, okA := plat[key{t.StasyID, t.Lines[0]}]
		b, okB := plat[key{t.StasyID, t.Lines[1]}]
		if !okA || !okB {
			return nil, fmt.Errorf("transfer at %s %v: no such platforms in the stations", t.StasyID, t.Lines)
		}
		vert := transferVerticalM(t.ConcourseM, a.DepthM, b.DepthM)
		secs := transferS(t.CorridorM, t.ConcourseM, a.DepthM, b.DepthM)
		if err := checkS("transfer at "+t.StasyID, secs); err != nil {
			return nil, err
		}
		have[t.StasyID] = true
		for _, dir := range [][2]string{{t.Lines[0], t.Lines[1]}, {t.Lines[1], t.Lines[0]}} {
			out = append(out, Transfer{Station: t.StasyID, NameEl: name[t.StasyID], FromLine: dir[0], ToLine: dir[1],
				TransferS: secs, CorridorM: t.CorridorM, VerticalM: vert, Source: "estimate", Note: t.Note})
		}
	}
	for id, ls := range lines {
		if len(ls) > 1 && !have[id] {
			return nil, fmt.Errorf("%s (%s) serves %d lines but depths.json has no transfer for it", id, name[id], len(ls))
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Station != out[j].Station {
			return out[i].Station < out[j].Station
		}
		return out[i].FromLine < out[j].FromLine
	})
	return out, nil
}

func sortedKeys[V any](m map[string]V) []string {
	k := make([]string, 0, len(m))
	for s := range m {
		k = append(k, s)
	}
	sort.Strings(k)
	return k
}
