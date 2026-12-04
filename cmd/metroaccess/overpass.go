package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// The default source of the entrances: the Overpass API of OpenStreetMap, the same two queries
// and the same steps as seed/build.py of the exodoi.staseis.gr project (github.com/angelospk/
// metro-exits, private). Its entrances come from OSM, so the generator needs no token.

const (
	overpassBBox = "37.85,23.55,38.20,24.00"

	// Entrances and stations in the box, and the ways the entrances are on.
	overpassFullQuery = `[out:json][timeout:120];
(node["railway"~"^(subway_entrance|train_station_entrance)$"](` + overpassBBox + `);
 node["railway"~"^(station|halt)$"](` + overpassBBox + `);
 way["railway"~"^(station|halt)$"](` + overpassBBox + `);)->.a;
.a out center meta;
node.a["railway"~"entrance"]->.e;
way(bn.e);
out body;`

	// The three metro route relations (M1, M2, M3) with their members.
	overpassRoutesQuery = `[out:json][timeout:120];
(relation(445858);relation(3095900);relation(445945););
(._;>;);
out body;`

	overpassUA = "athens-transit-rt-metroaccess/1.0 (github.com/angelospk/staseis-rt)"
)

var (
	overpassEndpoints = []string{"https://overpass-api.de/api/interpreter", "https://overpass.kumi.systems/api/interpreter"}
	overpassBackoff   = []time.Duration{10 * time.Second, 30 * time.Second, 60 * time.Second} // between the 4 tries per endpoint
)

// httpStatusError is an HTTP answer that is not 200.
type httpStatusError struct{ Code int }

func (e *httpStatusError) Error() string { return fmt.Sprintf("HTTP %d", e.Code) }

// overpassPost sends one query to one endpoint.
func overpassPost(endpoint, q string) ([]byte, error) {
	req, err := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(url.Values{"data": {q}}.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", overpassUA)
	resp, err := (&http.Client{Timeout: 180 * time.Second}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, &httpStatusError{Code: resp.StatusCode}
	}
	return io.ReadAll(io.LimitReader(resp.Body, 64<<20))
}

// overpassFetch runs a query with retry and mirror fallback: 4 tries per endpoint with the
// backoff between them, then the next endpoint. Retried: HTTP 429 and 5xx, transport errors, a
// body that is not JSON, and an answer whose remark says "runtime error" (the server timed out
// and sent a part). Any other HTTP status is a bad query and stops at once.
func overpassFetch(q string, post func(endpoint, q string) ([]byte, error), sleep func(time.Duration), endpoints []string, backoff []time.Duration) ([]byte, error) {
	var last error
	for _, ep := range endpoints {
		for i := 0; i <= len(backoff); i++ {
			body, err := post(ep, q)
			if err == nil {
				err = checkOverpassBody(body)
			}
			if err == nil {
				return body, nil
			}
			var hs *httpStatusError
			if errors.As(err, &hs) && hs.Code != http.StatusTooManyRequests && hs.Code < 500 {
				return nil, fmt.Errorf("overpass %s: %w", ep, err)
			}
			last = err
			fmt.Printf("overpass %s try %d failed: %v\n", ep, i+1, err)
			if i < len(backoff) {
				sleep(backoff[i])
			}
		}
	}
	return nil, fmt.Errorf("all Overpass endpoints failed: %w", last)
}

func checkOverpassBody(b []byte) error {
	var r struct {
		Remark string `json:"remark"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return fmt.Errorf("answer is not JSON: %w", err)
	}
	if strings.Contains(r.Remark, "runtime error") {
		return errors.New("overpass: " + r.Remark)
	}
	return nil
}

// fetchOverpass is the default source of the entrances.
func fetchOverpass(today string) (*StationsFile, error) {
	full, err := overpassFetch(overpassFullQuery, overpassPost, time.Sleep, overpassEndpoints, overpassBackoff)
	if err != nil {
		return nil, err
	}
	routes, err := overpassFetch(overpassRoutesQuery, overpassPost, time.Sleep, overpassEndpoints, overpassBackoff)
	if err != nil {
		return nil, err
	}
	return stationsFromOverpass(full, routes, today)
}

// ---- Overpass answer -> StationsFile (a port of seed/build.py) ----

type osmElement struct {
	Type   string  `json:"type"`
	ID     int64   `json:"id"`
	Lat    float64 `json:"lat"`
	Lon    float64 `json:"lon"`
	Nodes  []int64 `json:"nodes"`
	Center *struct {
		Lat float64 `json:"lat"`
		Lon float64 `json:"lon"`
	} `json:"center"`
	Tags    map[string]string `json:"tags"`
	Members []struct {
		Type string `json:"type"`
		Ref  int64  `json:"ref"`
		Role string `json:"role"`
	} `json:"members"`
}

// osmPoint is a station or an entrance as the build uses it.
type osmPoint struct {
	id       int64
	lat, lon float64
	tags     map[string]string
}

var metroRelations = []struct {
	Ref string
	ID  int64
}{{"M1", 445858}, {"M2", 3095900}, {"M3", 445945}}

// dOSM is the distance of build.py: the flat earth at 38°N, in metres.
func dOSM(aLat, aLon, bLat, bLon float64) float64 {
	return math.Hypot((aLat-bLat)*111320, (aLon-bLon)*111320*math.Cos(38*math.Pi/180))
}

func nearest(lat, lon float64, pool []osmPoint) osmPoint {
	best, bd := pool[0], math.MaxFloat64
	for _, p := range pool {
		if d := dOSM(lat, lon, p.lat, p.lon); d < bd || (d == bd && p.id < best.id) { // equal distance: the lower OSM id
			best, bd = p, d
		}
	}
	return best
}

func stationsFromOverpass(fullJSON, routesJSON []byte, today string) (*StationsFile, error) {
	var full, routes struct {
		Elements []osmElement `json:"elements"`
	}
	if err := json.Unmarshal(fullJSON, &full); err != nil {
		return nil, fmt.Errorf("overpass entrances: %w", err)
	}
	if err := json.Unmarshal(routesJSON, &routes); err != nil {
		return nil, fmt.Errorf("overpass routes: %w", err)
	}
	rnodes := map[int64]osmElement{}
	for _, e := range routes.Elements {
		if e.Type == "node" {
			rnodes[e.ID] = e
		}
	}
	var ents, stas []osmPoint
	for _, e := range full.Elements {
		if e.Type != "node" {
			continue
		}
		switch e.Tags["railway"] {
		case "subway_entrance", "train_station_entrance":
			ents = append(ents, osmPoint{e.ID, e.Lat, e.Lon, e.Tags})
		case "station", "halt":
			stas = append(stas, osmPoint{e.ID, e.Lat, e.Lon, e.Tags})
		}
	}
	// Some stations are mapped only as an area. Use the area's centre, but only when no station
	// node with the same name is near, so the ids of the stations that have a node stay stable.
	// Areas are taken in OSM id order, so the answer's order never picks which of two survives.
	var areas []osmElement
	for _, w := range full.Elements {
		if w.Type != "way" || w.Center == nil {
			continue
		}
		if r := w.Tags["railway"]; r != "station" && r != "halt" {
			continue
		}
		areas = append(areas, w)
	}
	sort.Slice(areas, func(i, j int) bool { return areas[i].ID < areas[j].ID })
	for _, w := range areas {
		dup := false
		for _, s := range stas {
			if s.tags["name"] == w.Tags["name"] && math.Hypot((s.lat-w.Center.Lat)*111320, (s.lon-w.Center.Lon)*87700) < 300 {
				dup = true
				break
			}
		}
		if !dup {
			stas = append(stas, osmPoint{w.ID, w.Center.Lat, w.Center.Lon, w.Tags})
		}
	}
	if len(stas) == 0 {
		return nil, errors.New("overpass: the answer has no station")
	}
	// Overpass does not promise an order. Match in OSM id order so the same OSM data always gives
	// the same file.
	sort.Slice(stas, func(i, j int) bool { return stas[i].id < stas[j].id })
	sort.Slice(ents, func(i, j int) bool { return ents[i].id < ents[j].id })
	ids := map[int64]bool{}
	for _, s := range stas {
		if ids[s.id] {
			return nil, fmt.Errorf("overpass: station id %d is both an OSM node and an OSM way", s.id)
		}
		ids[s.id] = true
	}
	wayCount := map[int64]int{} // node -> the ways it is on (a way counts once per occurrence)
	for _, w := range full.Elements {
		if w.Type == "way" && w.Nodes != nil && w.Center == nil {
			for _, n := range w.Nodes {
				wayCount[n]++
			}
		}
	}

	out := &StationsFile{Generated: today, Source: "OpenStreetMap contributors, ODbL (Overpass API)",
		Lines: map[string]struct {
			Stations []int64 `json:"stations"`
		}{}}
	used := map[int64][]string{}
	for _, m := range metroRelations {
		var rel *osmElement
		for i := range routes.Elements {
			if routes.Elements[i].Type == "relation" && routes.Elements[i].ID == m.ID {
				rel = &routes.Elements[i]
			}
		}
		if rel == nil {
			return nil, fmt.Errorf("overpass: no route relation %d (%s)", m.ID, m.Ref)
		}
		seq := []int64{}
		for _, mem := range rel.Members {
			rn, ok := rnodes[mem.Ref]
			if mem.Type != "node" || !strings.HasPrefix(mem.Role, "stop") || !ok {
				continue
			}
			s := nearest(rn.Lat, rn.Lon, stas)
			if dOSM(s.lat, s.lon, rn.Lat, rn.Lon) < 600 && !contains64(seq, s.id) {
				seq = append(seq, s.id)
			}
		}
		out.Lines[m.Ref] = struct {
			Stations []int64 `json:"stations"`
		}{seq}
		for _, id := range seq {
			used[id] = append(used[id], m.Ref)
		}
	}
	var st []osmPoint // the stations on a line, in the order of the answer
	for _, s := range stas {
		if len(used[s.id]) > 0 {
			st = append(st, s)
		}
	}
	assign := map[int64][]osmPoint{}
	if len(st) > 0 {
		for _, e := range ents {
			s := nearest(e.lat, e.lon, st)
			if dOSM(s.lat, s.lon, e.lat, e.lon) < 450 {
				assign[s.id] = append(assign[s.id], e)
			}
		}
	}
	for _, s := range st {
		is := InStation{ID: s.id, Name: s.tags["name"], NameEn: s.tags["name:en"], Lat: s.lat, Lon: s.lon, Lines: used[s.id]}
		type ent struct {
			InEntrance
			ways int
			dist int
		}
		var es []ent
		for _, e := range assign[s.id] {
			es = append(es, ent{InEntrance: InEntrance{ID: e.id, Lat: e.lat, Lon: e.lon, Name: e.tags["name"], Wheelchair: e.tags["wheelchair"],
				Elevator: e.tags["highway"] == "elevator" || e.tags["elevator"] == "yes"},
				ways: wayCount[e.id], dist: int(math.RoundToEven(dOSM(e.lat, e.lon, s.lat, s.lon)))})
		}
		for i := range es {
			x := &es[i]
			// The nearest other entrance, by distance in whole metres; the first of equals.
			nbD := 0
			var nb *ent
			for j := range es {
				if j == i {
					continue
				}
				d := int(math.RoundToEven(dOSM(x.Lat, x.Lon, es[j].Lat, es[j].Lon)))
				if nb == nil || d < nbD {
					nb, nbD = &es[j], d
				}
			}
			var flag string
			if nb != nil && nbD <= 12 {
				sameWC := orQ(x.Wheelchair) == orQ(nb.Wheelchair)
				if x.Name == "" && (nb.Name != "" || x.ID > nb.ID) && (sameWC || x.ways == 0) && !x.Elevator {
					flag = "likely_duplicate"
				} else {
					flag = "check"
				}
			}
			if x.ways == 0 && flag == "" {
				flag = "check"
			}
			if x.dist > 250 && flag == "" {
				flag = "check"
			}
			if flag != "" {
				f := flag
				x.Flag = &f
			}
			is.Entrances = append(is.Entrances, x.InEntrance)
		}
		out.Stations = append(out.Stations, is)
	}
	return out, nil
}

func orQ(s string) string {
	if s == "" {
		return "?"
	}
	return s
}

func contains64(s []int64, v int64) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}
