// Command metroaccess builds the metro station access data of the planner: per station its
// street entrances, the typical time from each entrance to the platform and back, and the time
// to change line at an interchange. See docs/research/2026-12-04-metro-access.md.
//
// The entrances are OpenStreetMap data (ODbL), the ones exodoi.staseis.gr shows and people fix.
// They change over time, so the data is generated, never copied by hand:
//
//	go run ./cmd/metroaccess                      # the entrances from the Overpass API, no secret
//	go run ./cmd/metroaccess -stations ~/metro-exits/seed/stations.json
//	go run ./cmd/metroaccess -refresh-boarding    # STASY stop ids for the GTFS pathways
//
// It reads data/metro/depths.json (sourced platform depths) and data/metro/boarding.json (the
// STASY stop ids) and writes data/metro/access.json and the GTFS pathways overlay
// data/metro/gtfs-pathways/. Run it from the repository root.
package main

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

func main() {
	stations := flag.String("stations", "", "stations.json of exodoi.staseis.gr: a file path or an http(s) URL. Default: the Overpass API of OpenStreetMap, the same query as exodoi's seed/build.py")
	depths := flag.String("depths", "data/metro/depths.json", "sourced platform depths")
	out := flag.String("out", "data/metro/access.json", "access data to write")
	gtfs := flag.String("gtfs", "data/metro/gtfs-pathways", "GTFS pathways directory to write; empty skips it")
	boarding := flag.String("boarding", "data/metro/boarding.json", "STASY boarding stops (built by -refresh-boarding)")
	refresh := flag.Bool("refresh-boarding", false, "rebuild boarding.json and stasy-stops.txt from the STASY GTFS, then stop")
	stasyDir := flag.String("stasy", "", "with -refresh-boarding: a directory with the STASY GTFS files (default: download them)")
	flag.Parse()
	var err error
	if *refresh {
		err = refreshBoarding(*stasyDir, filepath.Dir(*boarding))
	} else {
		err = run(*stations, *depths, *boarding, *out, *gtfs)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "metroaccess:", err)
		os.Exit(1)
	}
}

func run(stationsSrc, depthsPath, boardingPath, outPath, gtfsDir string) error {
	var in *StationsFile
	if stationsSrc == "" {
		var err error
		if in, err = fetchOverpass(time.Now().Format("2006-01-02")); err != nil {
			return err
		}
	} else {
		raw, err := readSource(stationsSrc)
		if err != nil {
			return err
		}
		in = new(StationsFile)
		if err := json.Unmarshal(raw, in); err != nil {
			return fmt.Errorf("stations.json: %w", err)
		}
	}
	db, err := os.ReadFile(depthsPath)
	if err != nil {
		return err
	}
	var d DepthsFile
	if err := json.Unmarshal(db, &d); err != nil {
		return fmt.Errorf("%s: %w", depthsPath, err)
	}
	bb, err := os.ReadFile(boardingPath)
	if err != nil {
		return err
	}
	var bo Boarding
	if err := json.Unmarshal(bb, &bo); err != nil {
		return fmt.Errorf("%s: %w", boardingPath, err)
	}
	a, err := generate(in, &d, inputSHA(in))
	if err != nil {
		return err
	}
	if err := checkBoarding(a, &bo); err != nil {
		return err
	}
	// The same input gives the same file: keep the date of the run that first saw it, so a
	// weekly refresh with no change in OSM changes nothing.
	if prev, err := os.ReadFile(outPath); err == nil {
		var p Access
		if json.Unmarshal(prev, &p) == nil && p.InputSHA256 == a.InputSHA256 {
			a.Generated = p.Generated
		}
	}
	b, err := json.MarshalIndent(a, "", " ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(outPath, append(b, '\n'), 0o644); err != nil {
		return err
	}
	if gtfsDir != "" {
		if err := writeGTFS(a, &bo, gtfsDir); err != nil {
			return err
		}
	}
	entrances := 0
	for _, s := range a.Stations {
		entrances += len(s.Entrances)
	}
	fmt.Printf("%d stations, %d entrances, %d transfers -> %s\n", len(a.Stations), entrances, len(a.Transfers), outPath)
	return nil
}

// inputSHA is the SHA-256 of the stations and lines the generator reads, as JSON. It does not
// cover the date or the OSM metadata, so it changes when an entrance or a station changes.
//
// Stations and their entrances are hashed in OSM id order, so the order of an input does not
// change the hash. The station lists of the lines stay as given: they are the route order.
func inputSHA(in *StationsFile) string {
	b, _ := json.Marshal(struct {
		Lines    any         `json:"lines"`
		Stations []InStation `json:"stations"`
	}{in.Lines, sortedStations(in.Stations)})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// sortedStations is a copy of ss with the stations and each station's entrances in OSM id order.
func sortedStations(ss []InStation) []InStation {
	out := slices.Clone(ss)
	for i := range out {
		out[i].Entrances = slices.Clone(out[i].Entrances)
		slices.SortFunc(out[i].Entrances, func(a, b InEntrance) int { return cmp.Compare(a.ID, b.ID) })
	}
	slices.SortFunc(out, func(a, b InStation) int { return cmp.Compare(a.ID, b.ID) })
	return out
}

func readSource(src string) ([]byte, error) {
	if !strings.HasPrefix(src, "http://") && !strings.HasPrefix(src, "https://") {
		return os.ReadFile(src)
	}
	req, err := http.NewRequest(http.MethodGet, src, nil)
	if err != nil {
		return nil, err
	}
	// The metro-exits repository is private: raw.githubusercontent.com needs a token. The token
	// goes to that host only.
	if tok := firstNonEmpty(os.Getenv("GITHUB_TOKEN"), os.Getenv("GH_TOKEN")); tok != "" && req.URL.Scheme == "https" && req.URL.Host == "raw.githubusercontent.com" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s", src, resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 32<<20))
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
